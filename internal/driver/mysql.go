package driver

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/haloka/TableFold/internal/i18n"
)

var (
	mysqlDialMu  sync.Mutex
	mysqlDialSeq int
)

type mysqlDriver struct {
	profile ConnectionProfile
	db      *sql.DB
	tunnel  *SSHTunnel
}

// OpenMySQL opens a MySQL 5.7/8.x connection pool with optional in-memory SSH tunneling.
func OpenMySQL(profile ConnectionProfile, secrets Secrets) (DBDriver, error) {
	port := profile.Port
	if port <= 0 {
		port = 3306
	}
	tunnel, err := OpenSSHTunnel(profile.SSH, secrets)
	if err != nil {
		return nil, err
	}

	cfg := mysql.NewConfig()
	cfg.User = profile.User
	cfg.Passwd = secrets.Password
	cfg.Net = "tcp"
	cfg.Addr = net.JoinHostPort(profile.Host, fmt.Sprintf("%d", port))
	cfg.DBName = profile.Database
	cfg.Timeout = 15 * time.Second
	cfg.ReadTimeout = 10 * time.Minute
	cfg.WriteTimeout = 2 * time.Minute
	cfg.AllowNativePasswords = true
	cfg.MultiStatements = false
	cfg.ParseTime = false

	switch strings.ToLower(profile.SSLMode) {
	case "disable", "false", "off":
		cfg.TLSConfig = "false"
	case "require", "true":
		cfg.TLSConfig = "true"
	case "skip-verify":
		cfg.TLSConfig = "skip-verify"
	default:
		cfg.TLSConfig = "preferred"
	}

	if tunnel != nil {
		mysqlDialMu.Lock()
		mysqlDialSeq++
		netName := fmt.Sprintf("tfssh-%d", mysqlDialSeq)
		mysql.RegisterDialContext(netName, func(ctx context.Context, addr string) (net.Conn, error) {
			return tunnel.DialContext(ctx, "tcp", addr)
		})
		mysqlDialMu.Unlock()
		cfg.Net = netName
	}

	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		if tunnel != nil {
			_ = tunnel.Close()
		}
		return nil, fmt.Errorf("create mysql connector: %w", err)
	}

	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(24)
	db.SetMaxIdleConns(6)
	db.SetConnMaxIdleTime(5 * time.Minute)
	db.SetConnMaxLifetime(30 * time.Minute)

	return &mysqlDriver{profile: profile, db: db, tunnel: tunnel}, nil
}

func (d *mysqlDriver) Dialect() Dialect           { return DialectMySQL }
func (d *mysqlDriver) Profile() ConnectionProfile { return d.profile }
func (d *mysqlDriver) RawDB() *sql.DB             { return d.db }

func (d *mysqlDriver) Ping(ctx context.Context) (string, error) {
	var ver string
	if err := d.db.QueryRowContext(ctx, "SELECT VERSION()").Scan(&ver); err != nil {
		return "", err
	}
	return "MySQL " + ver, nil
}

func (d *mysqlDriver) ServerInfo(ctx context.Context) (ServerInfo, error) {
	var ver string
	if err := d.db.QueryRowContext(ctx, "SELECT VERSION()").Scan(&ver); err != nil {
		return ServerInfo{}, err
	}
	engine := d.Dialect()
	if strings.Contains(strings.ToLower(ver), "mariadb") {
		engine = DialectMariaDB
	}
	topo := "standalone"
	if rows, err := d.db.QueryContext(ctx, "SHOW REPLICA STATUS"); err == nil {
		if rows.Next() {
			topo = "replica"
		}
		rows.Close()
	} else if rows2, err2 := d.db.QueryContext(ctx, "SHOW SLAVE STATUS"); err2 == nil {
		if rows2.Next() {
			topo = "replica"
		}
		rows2.Close()
	}
	if topo == "standalone" {
		if rRows, rErr := d.db.QueryContext(ctx, "SHOW REPLICAS"); rErr == nil {
			if rRows.Next() {
				topo = "primary"
			}
			rRows.Close()
		}
	}
	return ServerInfo{
		Engine:     engine,
		Version:    ver,
		RawVersion: string(engine) + " " + ver,
		ReadOnly:   d.profile.ReadOnly,
		Topology:   topo,
	}, nil
}

func (d *mysqlDriver) Capabilities(ctx context.Context) (CapabilityManifest, error) {
	info, err := d.ServerInfo(ctx)
	if err != nil {
		return CapabilityManifest{}, err
	}
	u := d.profile.User
	if u == "" {
		u = "<user>"
	}
	feats := map[FeatureKey]FeatureStatus{
		FeatQueryEditor:         fullCap(),
		FeatQueryCancel:         fullCap(),
		FeatQueryTxManual:       fullCap(),
		FeatQuerySharding:       fullCap(),
		FeatExplainEstimate:     fullCap(),
		FeatExplainAnalyze:      fullCap(),
		FeatInspectorDDL:        fullCap(),
		FeatInspectorRebuild:    noneCap(i18n.T(ctx, "driver.cap_sql_rebuild_reason"), i18n.T(ctx, "driver.cap_sqlite_rebuild_fix_mysql")),
		FeatInspectorAffinity:   noneCap(i18n.T(ctx, "driver.cap_mysql_affinity_reason"), ""),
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
		FeatBackupOnlineCopy:    fullCap(),
	}
	if _, err := d.db.ExecContext(ctx, "SELECT 1 FROM performance_schema.data_lock_waits LIMIT 1"); err != nil {
		if _, err2 := d.db.ExecContext(ctx, "SELECT 1 FROM sys.innodb_lock_waits LIMIT 1"); err2 != nil {
			feats[FeatMonitorLocks] = partialCap(
				i18n.T(ctx, "driver.cap_mysql_locks_reason"),
				fmt.Sprintf("GRANT SELECT ON performance_schema.* TO '%s'@'%%'; GRANT SELECT ON sys.* TO '%s'@'%%';", u, u),
			)
		}
	}
	if _, err := d.db.ExecContext(ctx, "SELECT 1 FROM performance_schema.events_statements_summary_by_digest LIMIT 1"); err != nil {
		feats[FeatMonitorSlowQueries] = partialCap(
			i18n.T(ctx, "driver.cap_mysql_slow_reason"),
			fmt.Sprintf("GRANT SELECT ON performance_schema.* TO '%s'@'%%';", u),
		)
	}
	if rows, err := d.db.QueryContext(ctx, "SHOW ENGINE INNODB STATUS"); err != nil {
		feats[FeatStorageOverview] = partialCap(
			i18n.T(ctx, "driver.cap_mysql_process_reason"),
			fmt.Sprintf("GRANT PROCESS ON *.* TO '%s'@'%%';", u),
		)
	} else {
		rows.Close()
	}
	if rows, err := d.db.QueryContext(ctx, "SHOW REPLICA STATUS"); err != nil {
		if rows2, err2 := d.db.QueryContext(ctx, "SHOW SLAVE STATUS"); err2 != nil {
			feats[FeatInternalsRepl] = partialCap(
				i18n.T(ctx, "driver.cap_mysql_repl_reason"),
				fmt.Sprintf("GRANT REPLICATION CLIENT ON *.* TO '%s'@'%%';", u),
			)
		} else {
			rows2.Close()
		}
	} else {
		rows.Close()
	}
	if _, err := d.db.ExecContext(ctx, "SELECT 1 FROM mysql.user LIMIT 1"); err != nil {
		feats[FeatInternalsSecurity] = partialCap(
			i18n.T(ctx, "driver.cap_mysql_sec_reason"),
			fmt.Sprintf("GRANT SELECT ON mysql.* TO '%s'@'%%';", u),
		)
	}
	return CapabilityManifest{
		ConnID:   d.profile.ID,
		Server:   info,
		Features: feats,
	}, nil
}

func (d *mysqlDriver) ListChildren(ctx context.Context, path CatalogPath) ([]CatalogNode, error) {
	if path.Catalog == "" {
		dbs, err := d.ListDatabases(ctx)
		if err != nil {
			return nil, err
		}
		nodes := make([]CatalogNode, 0, len(dbs))
		for _, db := range dbs {
			nodes = append(nodes, CatalogNode{
				Path:        CatalogPath{Catalog: db, Kind: NodeDatabase, Name: db},
				DisplayName: db,
				HasChildren: true,
			})
		}
		return nodes, nil
	}
	tbls, err := d.ListTables(ctx, path.Catalog)
	if err != nil {
		return nil, err
	}
	nodes := make([]CatalogNode, 0, len(tbls))
	for _, t := range tbls {
		nodes = append(nodes, CatalogNode{
			Path:        CatalogPath{Catalog: path.Catalog, Namespace: path.Catalog, Kind: NodeTable, Name: t.Name},
			DisplayName: t.Name,
			Actions:     []string{"browse", "inspect", "ddl"},
			HasChildren: false,
		})
	}
	return nodes, nil
}

func (d *mysqlDriver) ListDatabases(ctx context.Context) ([]string, error) {
	rows, err := d.db.QueryContext(ctx, `
		SELECT SCHEMA_NAME FROM information_schema.SCHEMATA
		WHERE SCHEMA_NAME NOT IN ('information_schema', 'performance_schema', 'sys', 'mysql')
		ORDER BY SCHEMA_NAME ASC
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

// ListTables fetches only lightweight table names (never TABLE_ROWS or DATA_LENGTH).
func (d *mysqlDriver) ListTables(ctx context.Context, schema string) ([]TableMeta, error) {
	rows, err := d.db.QueryContext(ctx, `
		SELECT TABLE_NAME
		FROM information_schema.TABLES
		WHERE TABLE_SCHEMA = ? AND TABLE_TYPE = 'BASE TABLE'
		ORDER BY TABLE_NAME ASC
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

// CatalogFingerprint computes a 1-row data-dictionary digest (count + BIT_XOR(CRC32)) without reading InnoDB stats.
func (d *mysqlDriver) CatalogFingerprint(ctx context.Context, schema string) (CatalogFingerprint, error) {
	var cnt int64
	var fp string
	err := d.db.QueryRowContext(ctx, `
		SELECT COUNT(*), CAST(COALESCE(BIT_XOR(CRC32(TABLE_NAME)), 0) AS CHAR)
		FROM information_schema.TABLES
		WHERE TABLE_SCHEMA = ? AND TABLE_TYPE = 'BASE TABLE'
	`, schema).Scan(&cnt, &fp)
	if err != nil {
		return CatalogFingerprint{}, err
	}
	return CatalogFingerprint{TableCount: cnt, Fingerprint: fp}, nil
}

func (d *mysqlDriver) DescribeTable(ctx context.Context, schema, table string) (*TableDetail, error) {
	detail := &TableDetail{
		Schema:      schema,
		Table:       table,
		PrimaryKeys: []string{},
		UniqueKeys:  [][]string{},
		Columns:     []ColumnMeta{},
		Indexes:     []IndexMeta{},
	}

	// Single-table estimated row lookup (fast point query on one table only).
	var estRows sql.NullInt64
	_ = d.db.QueryRowContext(ctx, `
		SELECT TABLE_ROWS FROM information_schema.TABLES
		WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?
	`, schema, table).Scan(&estRows)
	if estRows.Valid {
		detail.EstimatedRow = estRows.Int64
	}

	colRows, err := d.db.QueryContext(ctx, `
		SELECT COLUMN_NAME, COLUMN_TYPE, IS_NULLABLE, COLUMN_KEY, COLUMN_DEFAULT, COLUMN_COMMENT,
		       COALESCE(EXTRA, ''), COALESCE(CHARACTER_SET_NAME, ''), COALESCE(COLLATION_NAME, ''), COALESCE(GENERATION_EXPRESSION, '')
		FROM information_schema.COLUMNS
		WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?
		ORDER BY ORDINAL_POSITION ASC
	`, schema, table)
	hasGenExpr := true
	if err != nil {
		// Pre-5.7 MySQL / MariaDB without GENERATION_EXPRESSION column in information_schema.COLUMNS.
		hasGenExpr = false
		colRows, err = d.db.QueryContext(ctx, `
			SELECT COLUMN_NAME, COLUMN_TYPE, IS_NULLABLE, COLUMN_KEY, COLUMN_DEFAULT, COLUMN_COMMENT,
			       COALESCE(EXTRA, ''), COALESCE(CHARACTER_SET_NAME, ''), COALESCE(COLLATION_NAME, '')
			FROM information_schema.COLUMNS
			WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?
			ORDER BY ORDINAL_POSITION ASC
		`, schema, table)
	}
	if err != nil {
		return nil, fmt.Errorf("describe columns %s.%s: %w", schema, table, err)
	}
	defer colRows.Close()

	for colRows.Next() {
		var name, colType, nullable, key, extra, charSet, collation, genExpr string
		var defVal, comment sql.NullString
		var scanErr error
		if hasGenExpr {
			scanErr = colRows.Scan(&name, &colType, &nullable, &key, &defVal, &comment, &extra, &charSet, &collation, &genExpr)
		} else {
			scanErr = colRows.Scan(&name, &colType, &nullable, &key, &defVal, &comment, &extra, &charSet, &collation)
		}
		if scanErr != nil {
			return nil, scanErr
		}
		detail.Columns = append(detail.Columns, ColumnMeta{
			Name:           name,
			Type:           colType,
			Nullable:       strings.EqualFold(nullable, "YES"),
			PrimaryKey:     key == "PRI",
			UniqueKey:      key == "UNI",
			Generated:      strings.TrimSpace(genExpr) != "" || strings.Contains(strings.ToUpper(extra), "GENERATED"),
			HasDefault:     defVal.Valid,
			DefaultVal:     defVal.String,
			AutoIncrement:  strings.Contains(strings.ToLower(extra), "auto_increment"),
			Extra:          extra,
			CharSet:        charSet,
			Collation:      collation,
			GenerationExpr: genExpr,
			Comment:        comment.String,
		})
	}
	if err := colRows.Err(); err != nil {
		return nil, err
	}

	idxRows, err := d.db.QueryContext(ctx, `
		SELECT INDEX_NAME, NON_UNIQUE, SEQ_IN_INDEX, COLUMN_NAME
		FROM information_schema.STATISTICS
		WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?
		ORDER BY INDEX_NAME, SEQ_IN_INDEX ASC
	`, schema, table)
	if err != nil {
		return nil, fmt.Errorf("describe indexes %s.%s: %w", schema, table, err)
	}
	defer idxRows.Close()

	type idxAcc struct {
		name          string
		unique        bool
		hasExpression bool
		cols          []string
	}
	idxMap := map[string]*idxAcc{}
	var idxOrder []string
	for idxRows.Next() {
		var idxName string
		var colName sql.NullString
		var nonUnique, seq int
		if err := idxRows.Scan(&idxName, &nonUnique, &seq, &colName); err != nil {
			return nil, err
		}
		acc, ok := idxMap[idxName]
		if !ok {
			acc = &idxAcc{name: idxName, unique: nonUnique == 0}
			idxMap[idxName] = acc
			idxOrder = append(idxOrder, idxName)
		}
		if !colName.Valid {
			acc.hasExpression = true
			acc.cols = append(acc.cols, "(expr)")
		} else {
			acc.cols = append(acc.cols, colName.String)
		}
	}
	if err := idxRows.Err(); err != nil {
		return nil, err
	}

	sort.Slice(idxOrder, func(i, j int) bool {
		if idxOrder[i] == "PRIMARY" {
			return true
		}
		if idxOrder[j] == "PRIMARY" {
			return false
		}
		return idxOrder[i] < idxOrder[j]
	})

	pkSet := map[string]bool{}
	for _, name := range idxOrder {
		acc := idxMap[name]
		detail.Indexes = append(detail.Indexes, IndexMeta{
			Name:    acc.name,
			Columns: acc.cols,
			Unique:  acc.unique,
		})
		if !acc.hasExpression {
			if acc.name == "PRIMARY" {
				detail.PrimaryKeys = append(detail.PrimaryKeys, acc.cols...)
				for _, c := range acc.cols {
					pkSet[c] = true
				}
			} else if acc.unique {
				detail.UniqueKeys = append(detail.UniqueKeys, acc.cols)
			}
		}
	}
	for i := range detail.Columns {
		if pkSet[detail.Columns[i].Name] {
			detail.Columns[i].PrimaryKey = true
		}
	}
	detail.NoPK = len(detail.PrimaryKeys) == 0
	return detail, nil
}

func (d *mysqlDriver) AcquireConn(ctx context.Context, schema string) (*sql.Conn, int64, error) {
	conn, err := d.db.Conn(ctx)
	if err != nil {
		return nil, 0, err
	}
	if schema != "" {
		useSQL := "USE `" + strings.ReplaceAll(schema, "`", "``") + "`"
		if _, err := conn.ExecContext(ctx, useSQL); err != nil {
			_ = conn.Close()
			return nil, 0, fmt.Errorf("select database %q: %w", schema, err)
		}
	}
	if d.profile.ReadOnly {
		if _, err := conn.ExecContext(ctx, "SET SESSION TRANSACTION READ ONLY"); err != nil {
			_ = conn.Close()
			return nil, 0, fmt.Errorf("enforce mysql read-only session: %w", err)
		}
	}
	var backendID int64
	if err := conn.QueryRowContext(ctx, "SELECT CONNECTION_ID()").Scan(&backendID); err != nil {
		_ = conn.Close()
		return nil, 0, err
	}
	return conn, backendID, nil
}

func (d *mysqlDriver) CancelQuery(ctx context.Context, backendID int64) error {
	if backendID <= 0 {
		return nil
	}
	_, err := d.db.ExecContext(ctx, fmt.Sprintf("KILL QUERY %d", backendID))
	return err
}

func (d *mysqlDriver) KillConnection(ctx context.Context, backendID int64) error {
	if backendID <= 0 {
		return nil
	}
	_, err := d.db.ExecContext(ctx, fmt.Sprintf("KILL %d", backendID))
	return err
}

func (d *mysqlDriver) Close() error {
	var firstErr error
	if d.db != nil {
		firstErr = d.db.Close()
	}
	if d.tunnel != nil {
		if err := d.tunnel.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
