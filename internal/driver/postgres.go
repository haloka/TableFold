package driver

import (
	"context"
	"crypto/tls"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/haloka/TableFold/internal/i18n"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
)

type postgresDriver struct {
	profile    ConnectionProfile
	db         *sql.DB
	tunnel     *SSHTunnel
	ownsTunnel bool
}

// DefaultPostgresDatabase returns the configured PostgreSQL database or "postgres" when empty.
func DefaultPostgresDatabase(profile ConnectionProfile) string {
	dbName := strings.TrimSpace(profile.Database)
	if dbName == "" {
		return "postgres"
	}
	return dbName
}

// PostgresNamespace extracts the PostgreSQL schema (namespace) name from a scope string ("<db>/<schema>" or "<schema>").
func PostgresNamespace(rawScope string) string {
	s := strings.TrimSpace(rawScope)
	if _, nsp, ok := strings.Cut(s, "/"); ok {
		nsp = strings.TrimSpace(nsp)
		if nsp == "" {
			return "public"
		}
		return nsp
	}
	if s == "" {
		return "public"
	}
	return s
}

// ResolvePostgresScope splits a PG scope ("<db>/<schema>", bare db, or bare schema) into database, schema, and canonical "<db>/<schema>".
func ResolvePostgresScope(rawScope string, profile ConnectionProfile) (dbName, schemaName, canonicalScope string) {
	defaultDB := DefaultPostgresDatabase(profile)
	s := strings.TrimSpace(rawScope)
	if s == "" {
		return defaultDB, "public", defaultDB + "/public"
	}
	if dbPart, nspPart, ok := strings.Cut(s, "/"); ok {
		dbPart = strings.TrimSpace(dbPart)
		nspPart = strings.TrimSpace(nspPart)
		if dbPart == "" {
			dbPart = defaultDB
		}
		if nspPart == "" {
			nspPart = "public"
		}
		return dbPart, nspPart, dbPart + "/" + nspPart
	}
	if s != "public" {
		if s == defaultDB {
			return s, "public", s + "/public"
		}
		for _, known := range profile.Databases {
			if strings.TrimSpace(known) == s {
				return s, "public", s + "/public"
			}
		}
	}
	return defaultDB, s, defaultDB + "/" + s
}

func isPGInvalidCatalogErr(err error) bool {
	if err == nil {
		return false
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "3D000" {
		return true
	}
	return strings.Contains(err.Error(), "SQLSTATE 3D000")
}

// buildPostgresConfig builds an isolated pgx.ConnConfig that never inherits PG* env vars or localhost fallbacks.
func buildPostgresConfig(profile ConnectionProfile, secrets Secrets) (*pgx.ConnConfig, error) {
	port := profile.Port
	if port <= 0 {
		port = 5432
	}
	dbName := DefaultPostgresDatabase(profile)

	// Parse a neutral literal DSN with sslmode=disable so pgx does not probe host PG* env vars or .pgpass.
	pgCfg, err := pgx.ParseConfig("host=127.0.0.1 port=5432 user=tablefold dbname=postgres sslmode=disable")
	if err != nil {
		return nil, err
	}
	pgCfg.Fallbacks = nil
	pgCfg.Host = profile.Host
	pgCfg.Port = uint16(port)
	pgCfg.User = profile.User
	pgCfg.Password = secrets.Password
	pgCfg.Database = dbName
	pgCfg.ConnectTimeout = 15 * time.Second
	pgCfg.RuntimeParams = map[string]string{
		"application_name": "TableFold",
	}
	if profile.ReadOnly {
		pgCfg.RuntimeParams["default_transaction_read_only"] = "on"
	}

	switch strings.ToLower(profile.SSLMode) {
	case "disable", "false", "off":
		pgCfg.TLSConfig = nil
		pgCfg.Fallbacks = nil
	case "verify-full", "verify":
		pgCfg.TLSConfig = &tls.Config{ServerName: profile.Host, MinVersion: tls.VersionTLS12}
		pgCfg.Fallbacks = nil
	case "require", "true", "skip-verify":
		// Match libpq sslmode=require semantics (encrypt without CA verification) and NEVER fall back to plaintext/localhost.
		pgCfg.TLSConfig = &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}
		pgCfg.Fallbacks = nil
	default:
		// preferred: try TLS first, fall back ONLY to the exact configured host/port (never localhost).
		pgCfg.TLSConfig = &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}
		pgCfg.Fallbacks = []*pgconn.FallbackConfig{
			{Host: profile.Host, Port: uint16(port), TLSConfig: nil},
		}
	}
	return pgCfg, nil
}

// OpenPostgres opens a PostgreSQL connection pool using pgx/v5 with optional in-memory SSH tunneling.
func OpenPostgres(profile ConnectionProfile, secrets Secrets) (DBDriver, error) {
	return OpenPostgresWithOptions(profile, secrets, nil, false)
}

// OpenPostgresWithOptions opens a PostgreSQL pool optionally reusing a shared SSH tunnel and sub-pool sizing.
func OpenPostgresWithOptions(profile ConnectionProfile, secrets Secrets, sharedTunnel *SSHTunnel, subPool bool) (DBDriver, error) {
	tunnel := sharedTunnel
	ownsTunnel := false
	if tunnel == nil {
		var err error
		tunnel, err = OpenSSHTunnel(profile.SSH, secrets)
		if err != nil {
			return nil, err
		}
		ownsTunnel = tunnel != nil
	}

	pgCfg, err := buildPostgresConfig(profile, secrets)
	if err != nil {
		if ownsTunnel && tunnel != nil {
			_ = tunnel.Close()
		}
		return nil, err
	}

	if tunnel != nil {
		pgCfg.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
			return tunnel.DialContext(ctx, network, addr)
		}
	}

	db := stdlib.OpenDB(*pgCfg)
	if subPool {
		db.SetMaxOpenConns(8)
		db.SetMaxIdleConns(2)
		db.SetConnMaxIdleTime(3 * time.Minute)
		db.SetConnMaxLifetime(20 * time.Minute)
	} else {
		db.SetMaxOpenConns(16)
		db.SetMaxIdleConns(4)
		db.SetConnMaxIdleTime(5 * time.Minute)
		db.SetConnMaxLifetime(30 * time.Minute)
	}

	return &postgresDriver{profile: profile, db: db, tunnel: tunnel, ownsTunnel: ownsTunnel}, nil
}

func (d *postgresDriver) Dialect() Dialect           { return DialectPostgres }
func (d *postgresDriver) Profile() ConnectionProfile { return d.profile }
func (d *postgresDriver) RawDB() *sql.DB             { return d.db }

func (d *postgresDriver) Ping(ctx context.Context) (string, error) {
	var ver string
	if err := d.db.QueryRowContext(ctx, "SHOW server_version").Scan(&ver); err != nil {
		return "", err
	}
	parts := strings.Fields(ver)
	if len(parts) > 0 {
		ver = parts[0]
	}
	return "PostgreSQL " + ver, nil
}

func (d *postgresDriver) ServerInfo(ctx context.Context) (ServerInfo, error) {
	var ver string
	if err := d.db.QueryRowContext(ctx, "SHOW server_version").Scan(&ver); err != nil {
		return ServerInfo{}, err
	}
	parts := strings.Fields(ver)
	shortVer := ver
	if len(parts) > 0 {
		shortVer = parts[0]
	}
	topo := "primary"
	var inRec bool
	if err := d.db.QueryRowContext(ctx, "SELECT pg_catalog.pg_is_in_recovery()").Scan(&inRec); err == nil && inRec {
		topo = "replica"
	}
	return ServerInfo{
		Engine:     DialectPostgres,
		Version:    shortVer,
		RawVersion: "PostgreSQL " + ver,
		ReadOnly:   d.profile.ReadOnly,
		Topology:   topo,
		Extra:      map[string]string{"database": d.profile.Database},
	}, nil
}

func (d *postgresDriver) Capabilities(ctx context.Context) (CapabilityManifest, error) {
	info, err := d.ServerInfo(ctx)
	if err != nil {
		return CapabilityManifest{}, err
	}
	u := d.profile.User
	if u == "" {
		u = "postgres"
	}
	feats := map[FeatureKey]FeatureStatus{
		FeatQueryEditor:         fullCap(),
		FeatQueryCancel:         fullCap(),
		FeatQueryTxManual:       fullCap(),
		FeatQuerySharding:       fullCap(),
		FeatExplainEstimate:     fullCap(),
		FeatExplainAnalyze:      fullCap(),
		FeatInspectorDDL:        fullCap(),
		FeatInspectorRebuild:    noneCap(i18n.T(ctx, "driver.cap_sql_rebuild_reason"), i18n.T(ctx, "driver.cap_pg_rebuild_fix")),
		FeatInspectorAffinity:   noneCap(i18n.T(ctx, "driver.cap_pg_affinity_reason"), ""),
		FeatInspectorPartitions: fullCap(),
		FeatStorageOverview:     fullCap(),
		FeatStorageDbstat:       noneCap(i18n.T(ctx, "driver.cap_dbstat_sqlite_only"), ""),
		FeatStorageBloat:        fullCap(),
		FeatMonitorSessions:     fullCap(),
		FeatMonitorLocks:        fullCap(),
		FeatMonitorSlowQueries:  fullCap(),
		FeatInternalsSettings:   fullCap(),
		FeatInternalsRepl:       fullCap(),
		FeatInternalsSecurity:   fullCap(),
		FeatHealthChecks:        fullCap(),
		FeatBackupCLIGen:        fullCap(),
		FeatBackupOnlineCopy:    noneCap(i18n.T(ctx, "driver.cap_pg_online_copy_reason"), ""),
	}

	var pgssVer sql.NullString
	if err := d.db.QueryRowContext(ctx, "SELECT extversion FROM pg_catalog.pg_extension WHERE extname = 'pg_stat_statements'").Scan(&pgssVer); err != nil || !pgssVer.Valid {
		feats[FeatMonitorSlowQueries] = partialCap(
			i18n.T(ctx, "driver.cap_pg_pgss_reason"),
			fmt.Sprintf(`CREATE EXTENSION IF NOT EXISTS pg_stat_statements; GRANT pg_read_all_stats TO "%s";`, u),
		)
	}
	var walCount int64
	if err := d.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM pg_catalog.pg_ls_waldir()").Scan(&walCount); err != nil {
		feats[FeatStorageOverview] = partialCap(
			i18n.T(ctx, "driver.cap_pg_wal_reason"),
			fmt.Sprintf(`GRANT pg_monitor TO "%s";`, u),
		)
	}
	if _, err := d.db.ExecContext(ctx, "SELECT 1 FROM pg_catalog.pg_hba_file_rules LIMIT 1"); err != nil {
		feats[FeatInternalsSecurity] = partialCap(
			i18n.T(ctx, "driver.cap_pg_hba_reason"),
			fmt.Sprintf(`GRANT pg_read_all_settings TO "%s";`, u),
		)
	}
	return CapabilityManifest{
		ConnID:   d.profile.ID,
		Server:   info,
		Features: feats,
	}, nil
}

// ListChildren implements 3-level PG catalog navigation (Database -> Schema -> Objects + folded Partitions).
func (d *postgresDriver) ListChildren(ctx context.Context, path CatalogPath) ([]CatalogNode, error) {
	curDB := DefaultPostgresDatabase(d.profile)
	if path.Catalog == "" {
		dbs, err := d.ListDatabases(ctx)
		if err != nil {
			return nil, err
		}
		nodes := make([]CatalogNode, 0, len(dbs))
		for _, dbName := range dbs {
			var badges []string
			if dbName == curDB {
				badges = []string{i18n.T(ctx, "driver.pg_badge_default_db")}
			}
			nodes = append(nodes, CatalogNode{
				Path:        CatalogPath{Catalog: dbName, Kind: NodeDatabase, Name: dbName},
				DisplayName: dbName,
				Badges:      badges,
				HasChildren: true,
			})
		}
		return nodes, nil
	}
	targetDB := path.Catalog
	if targetDB == "" {
		targetDB = curDB
	}
	if path.Namespace == "" {
		schemas, err := d.ListSchemas(ctx)
		if err != nil {
			return nil, err
		}
		nodes := make([]CatalogNode, 0, len(schemas))
		for _, s := range schemas {
			nodes = append(nodes, CatalogNode{
				Path:        CatalogPath{Catalog: targetDB, Namespace: s, Kind: NodeSchema, Name: s},
				DisplayName: s,
				HasChildren: true,
			})
		}
		return nodes, nil
	}
	nsp := PostgresNamespace(path.Namespace)
	if path.Kind == NodeTable && path.Name != "" {
		// Expand declarative partition children under a partitioned parent table.
		rows, err := d.db.QueryContext(ctx, `
			SELECT c.relname, COALESCE(pg_catalog.pg_get_expr(c.relpartbound, c.oid), '')
			FROM pg_catalog.pg_inherits i
			JOIN pg_catalog.pg_class p ON p.oid = i.inhparent
			JOIN pg_catalog.pg_namespace pn ON pn.oid = p.relnamespace
			JOIN pg_catalog.pg_class c ON c.oid = i.inhrelid
			WHERE pn.nspname = $1 AND p.relname = $2 AND c.relispartition
			ORDER BY c.relname ASC
		`, nsp, path.Name)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var nodes []CatalogNode
		for rows.Next() {
			var child, bound string
			if err := rows.Scan(&child, &bound); err != nil {
				return nil, err
			}
			var badges []string
			if bound != "" {
				badges = append(badges, bound)
			}
			nodes = append(nodes, CatalogNode{
				Path:        CatalogPath{Catalog: targetDB, Namespace: nsp, Kind: NodePartition, Name: child},
				ParentName:  path.Name,
				DisplayName: child,
				Badges:      badges,
				Actions:     []string{"browse", "inspect", "ddl"},
				HasChildren: false,
			})
		}
		return nodes, rows.Err()
	}

	rows, err := d.db.QueryContext(ctx, `
		SELECT
			c.relname,
			c.relkind::text,
			(SELECT COUNT(*) FROM pg_catalog.pg_inherits i WHERE i.inhparent = c.oid) AS child_cnt
		FROM pg_catalog.pg_class c
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1
		  AND c.relkind IN ('r', 'p', 'v', 'm')
		  AND NOT c.relispartition
		ORDER BY c.relname ASC
	`, nsp)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var nodes []CatalogNode
	for rows.Next() {
		var name, relkind string
		var childCnt int
		if err := rows.Scan(&name, &relkind, &childCnt); err != nil {
			return nil, err
		}
		kind := NodeTable
		var badges []string
		switch relkind {
		case "p":
			badges = append(badges, i18n.T(ctx, "driver.pg_badge_partitions", childCnt))
		case "v":
			kind = NodeView
			badges = append(badges, "VIEW")
		case "m":
			kind = NodeMatView
			badges = append(badges, "MATVIEW")
		}
		nodes = append(nodes, CatalogNode{
			Path:          CatalogPath{Catalog: targetDB, Namespace: nsp, Kind: kind, Name: name},
			DisplayName:   name,
			Badges:        badges,
			Actions:       []string{"browse", "inspect", "ddl"},
			HasChildren:   relkind == "p" && childCnt > 0,
			ChildrenCount: childCnt,
		})
	}
	return nodes, rows.Err()
}

// ListDatabases lists connectable PostgreSQL databases on the instance.
func (d *postgresDriver) ListDatabases(ctx context.Context) ([]string, error) {
	rows, err := d.db.QueryContext(ctx, `
		SELECT datname
		FROM pg_catalog.pg_database
		WHERE datallowconn AND NOT datistemplate
		  AND pg_catalog.has_database_privilege(datname, 'CONNECT')
		ORDER BY CASE WHEN datname = current_database() THEN 0 ELSE 1 END, datname ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return []string{DefaultPostgresDatabase(d.profile)}, nil
	}
	return out, nil
}

// ListSchemas lists user schemas inside the connected PostgreSQL database.
func (d *postgresDriver) ListSchemas(ctx context.Context) ([]string, error) {
	rows, err := d.db.QueryContext(ctx, `
		SELECT nspname FROM pg_catalog.pg_namespace
		WHERE nspname NOT LIKE 'pg_%' AND nspname <> 'information_schema'
		ORDER BY CASE WHEN nspname = 'public' THEN 0 ELSE 1 END, nspname ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// ListTables lists lightweight relation names without computing relation sizes.
func (d *postgresDriver) ListTables(ctx context.Context, schema string) ([]TableMeta, error) {
	schema = PostgresNamespace(schema)
	rows, err := d.db.QueryContext(ctx, `
		SELECT c.relname
		FROM pg_catalog.pg_class c
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1 AND c.relkind IN ('r', 'p')
		ORDER BY c.relname ASC
	`, schema)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]TableMeta, 0, 256)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, TableMeta{Schema: schema, Name: name})
	}
	return out, rows.Err()
}

// CatalogFingerprint computes a 1-row pg_class digest without computing relation sizes.
func (d *postgresDriver) CatalogFingerprint(ctx context.Context, schema string) (CatalogFingerprint, error) {
	schema = PostgresNamespace(schema)
	var cnt int64
	var fp string
	err := d.db.QueryRowContext(ctx, `
		SELECT COUNT(*), COALESCE(SUM(hashtext(c.relname)::bigint), 0)::text
		FROM pg_catalog.pg_class c
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1 AND c.relkind IN ('r', 'p')
	`, schema).Scan(&cnt, &fp)
	if err != nil {
		return CatalogFingerprint{}, err
	}
	return CatalogFingerprint{TableCount: cnt, Fingerprint: fp}, nil
}

func (d *postgresDriver) DescribeTable(ctx context.Context, schema, table string) (*TableDetail, error) {
	schema = PostgresNamespace(schema)
	detail := &TableDetail{
		Schema:      schema,
		Table:       table,
		PrimaryKeys: []string{},
		UniqueKeys:  [][]string{},
		Columns:     []ColumnMeta{},
		Indexes:     []IndexMeta{},
	}

	var oid int64
	var reltuples float64
	err := d.db.QueryRowContext(ctx, `
		SELECT c.oid, GREATEST(c.reltuples, 0)
		FROM pg_catalog.pg_class c
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1 AND c.relname = $2
	`, schema, table).Scan(&oid, &reltuples)
	if err != nil {
		return nil, fmt.Errorf("lookup pg relation %s.%s: %w", schema, table, err)
	}
	detail.EstimatedRow = int64(reltuples)

	colRows, err := d.db.QueryContext(ctx, `
		SELECT
			a.attname,
			pg_catalog.format_type(a.atttypid, a.atttypmod),
			NOT a.attnotnull,
			(ad.adbin IS NOT NULL),
			COALESCE(pg_catalog.pg_get_expr(ad.adbin, ad.adrelid), ''),
			COALESCE(pg_catalog.col_description(a.attrelid, a.attnum), '')
		FROM pg_catalog.pg_attribute a
		LEFT JOIN pg_catalog.pg_attrdef ad ON ad.adrelid = a.attrelid AND ad.adnum = a.attnum
		WHERE a.attrelid = $1 AND a.attnum > 0 AND NOT a.attisdropped
		ORDER BY a.attnum ASC
	`, oid)
	if err != nil {
		return nil, err
	}
	defer colRows.Close()
	for colRows.Next() {
		var name, colType, defVal, comment string
		var nullable, hasDefault bool
		if err := colRows.Scan(&name, &colType, &nullable, &hasDefault, &defVal, &comment); err != nil {
			return nil, err
		}
		detail.Columns = append(detail.Columns, ColumnMeta{
			Name:       name,
			Type:       colType,
			Nullable:   nullable,
			HasDefault: hasDefault,
			DefaultVal: defVal,
			Comment:    comment,
		})
	}
	if err := colRows.Err(); err != nil {
		return nil, err
	}

	idxRows, err := d.db.QueryContext(ctx, `
		SELECT
			ic.relname AS index_name,
			ix.indisprimary,
			ix.indisunique,
			a.attname
		FROM pg_catalog.pg_index ix
		JOIN pg_catalog.pg_class ic ON ic.oid = ix.indexrelid
		JOIN LATERAL unnest(ix.indkey) WITH ORDINALITY AS k(attnum, ord) ON true
		JOIN pg_catalog.pg_attribute a ON a.attrelid = ix.indrelid AND a.attnum = k.attnum
		WHERE ix.indrelid = $1
		ORDER BY ix.indisprimary DESC, ic.relname ASC, k.ord ASC
	`, oid)
	if err != nil {
		return nil, err
	}
	defer idxRows.Close()

	type idxAcc struct {
		name    string
		primary bool
		unique  bool
		cols    []string
	}
	idxMap := map[string]*idxAcc{}
	var idxOrder []string
	for idxRows.Next() {
		var idxName, colName string
		var isPrimary, isUnique bool
		if err := idxRows.Scan(&idxName, &isPrimary, &isUnique, &colName); err != nil {
			return nil, err
		}
		acc, ok := idxMap[idxName]
		if !ok {
			acc = &idxAcc{name: idxName, primary: isPrimary, unique: isUnique}
			idxMap[idxName] = acc
			idxOrder = append(idxOrder, idxName)
		}
		acc.cols = append(acc.cols, colName)
	}
	if err := idxRows.Err(); err != nil {
		return nil, err
	}

	pkSet := map[string]bool{}
	ukSingle := map[string]bool{}
	for _, name := range idxOrder {
		acc := idxMap[name]
		detail.Indexes = append(detail.Indexes, IndexMeta{
			Name:    acc.name,
			Columns: acc.cols,
			Unique:  acc.unique,
		})
		if acc.primary {
			detail.PrimaryKeys = append(detail.PrimaryKeys, acc.cols...)
			for _, c := range acc.cols {
				pkSet[c] = true
			}
		} else if acc.unique {
			detail.UniqueKeys = append(detail.UniqueKeys, acc.cols)
			if len(acc.cols) == 1 {
				ukSingle[acc.cols[0]] = true
			}
		}
	}
	for i := range detail.Columns {
		if pkSet[detail.Columns[i].Name] {
			detail.Columns[i].PrimaryKey = true
		}
		if ukSingle[detail.Columns[i].Name] {
			detail.Columns[i].UniqueKey = true
		}
	}
	detail.NoPK = len(detail.PrimaryKeys) == 0
	return detail, nil
}

func (d *postgresDriver) AcquireConn(ctx context.Context, schema string) (*sql.Conn, int64, error) {
	conn, err := d.db.Conn(ctx)
	if err != nil {
		return nil, 0, err
	}
	nsp := PostgresNamespace(schema)
	quoted := `"` + strings.ReplaceAll(nsp, `"`, `""`) + `"`
	searchPathSQL := `SET search_path TO "public"`
	if nsp != "public" {
		searchPathSQL = fmt.Sprintf("SET search_path TO %s, public", quoted)
	}
	if _, err := conn.ExecContext(ctx, searchPathSQL); err != nil {
		_ = conn.Close()
		return nil, 0, fmt.Errorf("set search_path %q: %w", nsp, err)
	}
	if d.profile.ReadOnly {
		if _, err := conn.ExecContext(ctx, "SET SESSION CHARACTERISTICS AS TRANSACTION READ ONLY"); err != nil {
			_ = conn.Close()
			return nil, 0, fmt.Errorf("enforce postgres read-only session: %w", err)
		}
	}
	var pid int64
	if err := conn.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		_ = conn.Close()
		return nil, 0, err
	}
	return conn, pid, nil
}

func (d *postgresDriver) CancelQuery(ctx context.Context, backendID int64) error {
	if backendID <= 0 {
		return nil
	}
	var ok bool
	return d.db.QueryRowContext(ctx, "SELECT pg_cancel_backend($1)", backendID).Scan(&ok)
}

func (d *postgresDriver) KillConnection(ctx context.Context, backendID int64) error {
	if backendID <= 0 {
		return nil
	}
	var ok bool
	return d.db.QueryRowContext(ctx, "SELECT pg_terminate_backend($1)", backendID).Scan(&ok)
}

func (d *postgresDriver) Close() error {
	var firstErr error
	if d.db != nil {
		firstErr = d.db.Close()
	}
	if d.ownsTunnel && d.tunnel != nil {
		if err := d.tunnel.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
