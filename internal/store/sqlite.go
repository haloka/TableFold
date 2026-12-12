package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/metadata"
	"github.com/haloka/TableFold/internal/sharding"
	"github.com/haloka/TableFold/internal/stats"
	_ "modernc.org/sqlite"
)

// Store wraps the local pure-Go SQLite database for metadata caching, rules, history, and capacity snapshots.
type Store struct {
	db *sql.DB
}

// Open initializes (or migrates) the SQLite database at dbPath.
func Open(dbPath string) (*Store, error) {
	if dbPath != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
			return nil, fmt.Errorf("create store dir: %w", err)
		}
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// SQLite works best with a single writer connection in WAL mode to avoid SQLITE_BUSY under parallel writes.
	db.SetMaxOpenConns(1)

	pragmas := []string{
		"PRAGMA journal_mode = WAL;",
		"PRAGMA synchronous = NORMAL;",
		"PRAGMA cache_size = -32000;",
		"PRAGMA busy_timeout = 5000;",
		"PRAGMA foreign_keys = ON;",
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("sqlite pragma %q: %w", p, err)
		}
	}
	if _, err := db.Exec(SchemaDDL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("init sqlite schema: %w", err)
	}
	s := &Store{db: db}
	if err := s.ensureMigrations(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate sqlite schema: %w", err)
	}
	return s, nil
}

func (s *Store) ensureMigrations() error {
	rows, err := s.db.Query(`PRAGMA table_info(connections)`)
	if err != nil {
		return err
	}
	defer rows.Close()
	hasOptionsJSON := false
	for rows.Next() {
		var cid, notnull, pk int
		var name, colType string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notnull, &dflt, &pk); err == nil {
			if name == "options_json" {
				hasOptionsJSON = true
			}
		}
	}
	if !hasOptionsJSON {
		if _, err := s.db.Exec(`ALTER TABLE connections ADD COLUMN options_json TEXT NOT NULL DEFAULT '{}'`); err != nil {
			return err
		}
	}
	if err := s.migrateSavedQueriesViewMode(); err != nil {
		return err
	}
	if err := s.migrateShardingRulesPerSchema(); err != nil {
		return err
	}
	return nil
}

func (s *Store) migrateSavedQueriesViewMode() error {
	rows, err := s.db.Query(`PRAGMA table_info(saved_queries)`)
	if err != nil {
		return err
	}
	hasViewMode := false
	for rows.Next() {
		var cid, notnull, pk int
		var name, colType string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notnull, &dflt, &pk); err == nil {
			if name == "view_mode" {
				hasViewMode = true
			}
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	if !hasViewMode {
		if _, err := s.db.Exec(`ALTER TABLE saved_queries ADD COLUMN view_mode TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) migrateShardingRulesPerSchema() error {
	rows, err := s.db.Query(`PRAGMA table_info(sharding_rules)`)
	if err != nil {
		return err
	}
	hasSchemaName := false
	for rows.Next() {
		var cid, notnull, pk int
		var name, colType string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notnull, &dflt, &pk); err == nil {
			if name == "schema_name" {
				hasSchemaName = true
			}
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	if hasSchemaName {
		return nil
	}

	type legacyRuleRow struct {
		connID    string
		yamlBody  string
		updatedAt string
	}
	legacyRows, err := s.db.Query(`SELECT connection_id, yaml_body, COALESCE(CAST(updated_at AS TEXT), '') FROM sharding_rules`)
	if err != nil {
		return err
	}
	var existing []legacyRuleRow
	for legacyRows.Next() {
		var r legacyRuleRow
		if err := legacyRows.Scan(&r.connID, &r.yamlBody, &r.updatedAt); err != nil {
			_ = legacyRows.Close()
			return err
		}
		existing = append(existing, r)
	}
	if err := legacyRows.Err(); err != nil {
		_ = legacyRows.Close()
		return err
	}
	_ = legacyRows.Close()

	ctx := context.Background()
	type migratedRuleRow struct {
		connID    string
		schema    string
		yamlBody  string
		updatedAt string
	}
	var migrated []migratedRuleRow

	for _, r := range existing {
		conn, _ := s.GetConnection(ctx, r.connID)
		cachedSchemas, _ := s.ListCachedSchemas(ctx, r.connID)
		knownDbs, _ := s.ListDatabases(ctx, r.connID)
		pack, parseErr := sharding.ImportYAML([]byte(r.yamlBody))

		var targets []string
		// 1. Physical table match across cached schemas.
		if parseErr == nil && len(pack.Rules) > 0 && len(cachedSchemas) > 0 {
			for _, sch := range cachedSchemas {
				tables, err := s.ListAllTablesInSchema(ctx, r.connID, sch)
				if err != nil || len(tables) == 0 {
					continue
				}
				insp := sharding.InspectPack(tables, pack)
				if insp.MatchedTables > 0 {
					targets = append(targets, sch)
				}
			}
		}

		// 2. Pack name match against candidate DB names.
		if len(targets) == 0 && parseErr == nil && strings.TrimSpace(pack.Name) != "" {
			normPack := normalizeRuleMatchToken(pack.Name)
			seenCand := map[string]bool{}
			var candidates []string
			addCand := func(name string) {
				name = strings.TrimSpace(name)
				if name != "" && !seenCand[name] {
					seenCand[name] = true
					candidates = append(candidates, name)
				}
			}
			for _, sch := range cachedSchemas {
				addCand(sch)
			}
			for _, dbName := range knownDbs {
				addCand(dbName)
			}
			if conn != nil {
				addCand(conn.Database)
			}
			for _, cand := range candidates {
				if len(cand) >= 3 && strings.Contains(normPack, normalizeRuleMatchToken(cand)) {
					targets = append(targets, cand)
				}
			}
		}

		// 3. Default fallback to preserve legacy rules without data loss.
		if len(targets) == 0 {
			switch {
			case conn != nil && conn.Database != "":
				targets = []string{conn.Database}
			case len(cachedSchemas) == 1:
				targets = []string{cachedSchemas[0]}
			case len(knownDbs) > 0:
				targets = []string{knownDbs[0]}
			case conn != nil && conn.Dialect == driver.DialectSQLite:
				targets = []string{"main"}
			case conn != nil && conn.Dialect == driver.DialectPostgres:
				targets = []string{"public"}
			default:
				targets = []string{""}
			}
		}

		targetSet := make(map[string]bool, len(targets))
		for _, t := range targets {
			targetSet[t] = true
			migrated = append(migrated, migratedRuleRow{
				connID:    r.connID,
				schema:    t,
				yamlBody:  r.yamlBody,
				updatedAt: r.updatedAt,
			})
		}

		// Clean stale rule-folded groups in cached schemas that did not receive this rule pack.
		for _, sch := range cachedSchemas {
			if targetSet[sch] {
				continue
			}
			tables, err := s.ListAllTablesInSchema(ctx, r.connID, sch)
			if err != nil || len(tables) == 0 {
				continue
			}
			classified := metadata.ClassifyTables(tables, nil)
			entries := make([]CatalogEntry, len(classified))
			for i, c := range classified {
				entries[i] = CatalogEntry{
					TableName:   c.TableName,
					GroupKey:    c.GroupKey,
					GroupKind:   c.GroupKind,
					RuleID:      c.RuleID,
					DisplayName: c.DisplayName,
				}
			}
			_ = s.ReplaceCatalogTables(ctx, r.connID, sch, entries)
		}
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `
		CREATE TABLE sharding_rules_v2 (
			connection_id TEXT NOT NULL,
			schema_name TEXT NOT NULL DEFAULT '',
			yaml_body TEXT NOT NULL,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			PRIMARY KEY (connection_id, schema_name)
		)
	`); err != nil {
		return err
	}

	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO sharding_rules_v2 (connection_id, schema_name, yaml_body, updated_at)
		VALUES (?, ?, ?, COALESCE(NULLIF(?, ''), CURRENT_TIMESTAMP))
	`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for _, m := range migrated {
		if _, err := stmt.ExecContext(ctx, m.connID, m.schema, m.yamlBody, m.updatedAt); err != nil {
			return err
		}
	}

	if _, err := tx.ExecContext(ctx, `DROP TABLE sharding_rules`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `ALTER TABLE sharding_rules_v2 RENAME TO sharding_rules`); err != nil {
		return err
	}
	return tx.Commit()
}

func normalizeRuleMatchToken(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.ReplaceAll(s, "-", "")
	s = strings.ReplaceAll(s, "_", "")
	return s
}

// Close closes the underlying SQLite handle.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// ---------- Connections ----------

type connectionOptions struct {
	SQLite *driver.SQLiteConfig `json:"sqlite,omitempty"`
	Mongo  *driver.MongoConfig  `json:"mongo,omitempty"`
	Redis  *driver.RedisConfig  `json:"redis,omitempty"`
}

func (s *Store) ListConnections(ctx context.Context) ([]driver.ConnectionProfile, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, dialect, env, host, port, username, database_name, ssl_mode, read_only, credential_ref, ssh_json, options_json, server_version
		FROM connections
		ORDER BY CASE env WHEN 'PROD' THEN 0 WHEN 'STAGING' THEN 1 WHEN 'DEV' THEN 2 ELSE 3 END, name ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]driver.ConnectionProfile, 0)
	for rows.Next() {
		var p driver.ConnectionProfile
		var ro int
		var sshRaw, optsRaw string
		if err := rows.Scan(&p.ID, &p.Name, &p.Dialect, &p.Env, &p.Host, &p.Port, &p.User, &p.Database, &p.SSLMode, &ro, &p.CredentialRef, &sshRaw, &optsRaw, &p.ServerVersion); err != nil {
			return nil, err
		}
		p.ReadOnly = ro != 0
		if sshRaw != "" {
			_ = json.Unmarshal([]byte(sshRaw), &p.SSH)
		}
		if optsRaw != "" {
			var opts connectionOptions
			if json.Unmarshal([]byte(optsRaw), &opts) == nil {
				if opts.SQLite != nil {
					p.SQLite = opts.SQLite
				}
				if opts.Mongo != nil {
					p.Mongo = opts.Mongo
				}
				if opts.Redis != nil {
					p.Redis = opts.Redis
				}
			}
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		dbs, err := s.ListDatabases(ctx, out[i].ID)
		if err == nil && len(dbs) > 0 {
			out[i].Databases = dbs
		} else if out[i].Database != "" {
			out[i].Databases = []string{out[i].Database}
		}
	}
	return out, nil
}

func (s *Store) GetConnection(ctx context.Context, id string) (*driver.ConnectionProfile, error) {
	var p driver.ConnectionProfile
	var ro int
	var sshRaw, optsRaw string
	err := s.db.QueryRowContext(ctx, `
		SELECT id, name, dialect, env, host, port, username, database_name, ssl_mode, read_only, credential_ref, ssh_json, options_json, server_version
		FROM connections WHERE id = ?
	`, id).Scan(&p.ID, &p.Name, &p.Dialect, &p.Env, &p.Host, &p.Port, &p.User, &p.Database, &p.SSLMode, &ro, &p.CredentialRef, &sshRaw, &optsRaw, &p.ServerVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	p.ReadOnly = ro != 0
	if sshRaw != "" {
		_ = json.Unmarshal([]byte(sshRaw), &p.SSH)
	}
	if optsRaw != "" {
		var opts connectionOptions
		if json.Unmarshal([]byte(optsRaw), &opts) == nil {
			if opts.SQLite != nil {
				p.SQLite = opts.SQLite
			}
			if opts.Mongo != nil {
				p.Mongo = opts.Mongo
			}
		}
	}
	dbs, err := s.ListDatabases(ctx, p.ID)
	if err == nil && len(dbs) > 0 {
		p.Databases = dbs
	} else if p.Database != "" {
		p.Databases = []string{p.Database}
	}
	return &p, nil
}

func (s *Store) SaveConnection(ctx context.Context, p driver.ConnectionProfile) error {
	if p.Env == "" {
		p.Env = driver.EnvDev
	}
	if p.SSLMode == "" {
		p.SSLMode = "preferred"
	}
	sshBytes, _ := json.Marshal(p.SSH)
	optsBytes, _ := json.Marshal(connectionOptions{SQLite: p.SQLite, Mongo: p.Mongo, Redis: p.Redis})
	ro := 0
	if p.ReadOnly {
		ro = 1
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO connections (id, name, dialect, env, host, port, username, database_name, ssl_mode, read_only, credential_ref, ssh_json, options_json, server_version, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			dialect = excluded.dialect,
			env = excluded.env,
			host = excluded.host,
			port = excluded.port,
			username = excluded.username,
			database_name = excluded.database_name,
			ssl_mode = excluded.ssl_mode,
			read_only = excluded.read_only,
			credential_ref = excluded.credential_ref,
			ssh_json = excluded.ssh_json,
			options_json = excluded.options_json,
			server_version = CASE WHEN excluded.server_version <> '' THEN excluded.server_version ELSE connections.server_version END,
			updated_at = CURRENT_TIMESTAMP
	`, p.ID, p.Name, p.Dialect, p.Env, p.Host, p.Port, p.User, p.Database, p.SSLMode, ro, p.CredentialRef, string(sshBytes), string(optsBytes), p.ServerVersion)
	return err
}

func (s *Store) UpdateConnectionVersion(ctx context.Context, id, version string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE connections SET server_version = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?`, version, id)
	return err
}

func (s *Store) DeleteConnection(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmts := []string{
		`DELETE FROM connections WHERE id = ?`,
		`DELETE FROM databases_cache WHERE connection_id = ?`,
		`DELETE FROM catalog_meta WHERE connection_id = ?`,
		`DELETE FROM table_catalog WHERE connection_id = ?`,
		`DELETE FROM table_catalog_fts WHERE connection_id = ?`,
		`DELETE FROM schema_templates WHERE connection_id = ?`,
		`DELETE FROM object_inspector_cache WHERE connection_id = ?`,
		`DELETE FROM sharding_rules WHERE connection_id = ?`,
		`DELETE FROM capacity_snapshots WHERE connection_id = ?`,
	}
	for _, q := range stmts {
		if _, err := tx.ExecContext(ctx, q, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ---------- Databases Cache ----------

func (s *Store) SaveDatabases(ctx context.Context, connID string, dbs []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM databases_cache WHERE connection_id = ?`, connID); err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT OR REPLACE INTO databases_cache (connection_id, db_name, synced_at) VALUES (?, ?, CURRENT_TIMESTAMP)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, dbName := range dbs {
		if dbName == "" {
			continue
		}
		if _, err := stmt.ExecContext(ctx, connID, dbName); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) ListDatabases(ctx context.Context, connID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT db_name FROM databases_cache WHERE connection_id = ? ORDER BY db_name ASC`, connID)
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
	sortDatabaseNames(out)
	return out, nil
}

func sortDatabaseNames(dbs []string) {
	parseRedisDBIdx := func(name string) (int, bool) {
		lower := strings.ToLower(strings.TrimSpace(name))
		if !strings.HasPrefix(lower, "db") || len(lower) <= 2 {
			return 0, false
		}
		n, err := strconv.Atoi(lower[2:])
		if err != nil || n < 0 {
			return 0, false
		}
		return n, true
	}
	sort.Slice(dbs, func(i, j int) bool {
		ni, oki := parseRedisDBIdx(dbs[i])
		nj, okj := parseRedisDBIdx(dbs[j])
		if oki && okj {
			if ni != nj {
				return ni < nj
			}
			return dbs[i] < dbs[j]
		}
		if oki != okj {
			return oki
		}
		return dbs[i] < dbs[j]
	})
}

// ---------- 60,000+ Table Catalog & FTS5 ----------

// CatalogEntry represents one physical table mapped to its folded logical group.
type CatalogEntry struct {
	TableName   string
	GroupKey    string
	GroupKind   string // "rule" | "auto" | "single"
	RuleID      string
	DisplayName string
}

// ReplaceCatalogTables replaces the cached physical tables for (connID, schema) in one transaction.
func (s *Store) ReplaceCatalogTables(ctx context.Context, connID, schema string, entries []CatalogEntry) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `DELETE FROM table_catalog WHERE connection_id = ? AND schema_name = ?`, connID, schema); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM table_catalog_fts WHERE connection_id = ? AND schema_name = ?`, connID, schema); err != nil {
		return err
	}

	catStmt, err := tx.PrepareContext(ctx, `
		INSERT INTO table_catalog (connection_id, schema_name, table_name, group_key, group_kind, rule_id, display_name, synced_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
	`)
	if err != nil {
		return err
	}
	defer catStmt.Close()

	ftsStmt, err := tx.PrepareContext(ctx, `
		INSERT INTO table_catalog_fts (connection_id, schema_name, table_name, group_key)
		VALUES (?, ?, ?, ?)
	`)
	if err != nil {
		return err
	}
	defer ftsStmt.Close()

	for _, e := range entries {
		if _, err := catStmt.ExecContext(ctx, connID, schema, e.TableName, e.GroupKey, e.GroupKind, e.RuleID, e.DisplayName); err != nil {
			return err
		}
		if _, err := ftsStmt.ExecContext(ctx, connID, schema, e.TableName, e.GroupKey); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// CatalogMeta tracks the last synced table count and remote fingerprint for drift detection.
type CatalogMeta struct {
	TableCount  int64
	Fingerprint string
	SyncedAt    string
}

func (s *Store) SaveCatalogMeta(ctx context.Context, connID, schema string, count int64, fingerprint string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO catalog_meta (connection_id, schema_name, table_count, fingerprint, synced_at)
		VALUES (?, ?, ?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(connection_id, schema_name) DO UPDATE SET
			table_count = excluded.table_count,
			fingerprint = excluded.fingerprint,
			synced_at = CURRENT_TIMESTAMP
	`, connID, schema, count, fingerprint)
	return err
}

func (s *Store) GetCatalogMeta(ctx context.Context, connID, schema string) (*CatalogMeta, error) {
	var m CatalogMeta
	err := s.db.QueryRowContext(ctx, `
		SELECT table_count, fingerprint, synced_at
		FROM catalog_meta
		WHERE connection_id = ? AND schema_name = ?
	`, connID, schema).Scan(&m.TableCount, &m.Fingerprint, &m.SyncedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

func (s *Store) CountCatalogTables(ctx context.Context, connID, schema string) (int64, error) {
	var cnt int64
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM table_catalog WHERE connection_id = ? AND schema_name = ?
	`, connID, schema).Scan(&cnt)
	return cnt, err
}

func (s *Store) ListCachedSchemas(ctx context.Context, connID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT DISTINCT schema_name FROM table_catalog WHERE connection_id = ? ORDER BY schema_name ASC
	`, connID)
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

func (s *Store) ListAllTablesInSchema(ctx context.Context, connID, schema string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT table_name FROM table_catalog WHERE connection_id = ? AND schema_name = ? ORDER BY table_name ASC
	`, connID, schema)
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

// ListCatalogGroups returns folded logical table group summaries from SQLite without loading 60k rows to UI.
func (s *Store) ListCatalogGroups(ctx context.Context, connID, schema string) ([]metadata.TableGroup, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT
			group_key,
			MAX(display_name) AS display_name,
			MAX(group_kind) AS group_kind,
			MAX(rule_id) AS rule_id,
			MAX(table_name) AS latest_table,
			COUNT(*) AS cnt
		FROM table_catalog
		WHERE connection_id = ? AND schema_name = ?
		GROUP BY group_key
		ORDER BY cnt DESC, group_key ASC
	`, connID, schema)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]metadata.TableGroup, 0)
	for rows.Next() {
		var g metadata.TableGroup
		if err := rows.Scan(&g.Key, &g.DisplayName, &g.Kind, &g.RuleID, &g.TemplateName, &g.Count); err != nil {
			return nil, err
		}
		if g.DisplayName == "" {
			g.DisplayName = g.Key
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// ListGroupShards returns a paginated slice of physical table names inside a logical group.
func (s *Store) ListGroupShards(ctx context.Context, connID, schema, groupKey, filter string, offset, limit int) ([]string, int, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	if offset < 0 {
		offset = 0
	}
	like := "%" + strings.TrimSpace(filter) + "%"
	var total int
	if err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM table_catalog
		WHERE connection_id = ? AND schema_name = ? AND group_key = ? AND (? = '%%' OR table_name LIKE ?)
	`, connID, schema, groupKey, like, like).Scan(&total); err != nil {
		return nil, 0, err
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT table_name FROM table_catalog
		WHERE connection_id = ? AND schema_name = ? AND group_key = ? AND (? = '%%' OR table_name LIKE ?)
		ORDER BY table_name DESC
		LIMIT ? OFFSET ?
	`, connID, schema, groupKey, like, like, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := make([]string, 0, min(limit, total))
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, 0, err
		}
		out = append(out, name)
	}
	return out, total, rows.Err()
}

// ListTablesByPrefix returns all cached physical table names matching prefix (used by sharding route intersection).
func (s *Store) ListTablesByPrefix(ctx context.Context, connID, schema, prefix string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT table_name FROM table_catalog
		WHERE connection_id = ? AND schema_name = ? AND table_name LIKE ?
		ORDER BY table_name ASC
	`, connID, schema, prefix+"%")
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

// ListTablesInGroup returns all cached physical table names belonging to a groupKey.
func (s *Store) ListTablesInGroup(ctx context.Context, connID, schema, groupKey string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT table_name FROM table_catalog
		WHERE connection_id = ? AND schema_name = ? AND group_key = ?
		ORDER BY table_name ASC
	`, connID, schema, groupKey)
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

// TableExistsSet checks which candidate table names exist in the local catalog cache.
func (s *Store) TableExistsSet(ctx context.Context, connID, schema string, candidates []string) (map[string]bool, error) {
	existing := make(map[string]bool, len(candidates))
	const batchSize = 500
	for start := 0; start < len(candidates); start += batchSize {
		part := candidates[start:min(start+batchSize, len(candidates))]
		placeholders := strings.Repeat("?,", len(part))
		placeholders = placeholders[:len(placeholders)-1]
		args := make([]any, 0, len(part)+2)
		args = append(args, connID, schema)
		for _, c := range part {
			args = append(args, c)
		}
		rows, err := s.db.QueryContext(ctx,
			`SELECT table_name FROM table_catalog WHERE connection_id = ? AND schema_name = ? AND table_name IN (`+placeholders+`)`,
			args...,
		)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				rows.Close()
				return nil, err
			}
			existing[name] = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return existing, nil
}

// SearchHit represents a fast FTS5/LIKE catalog match for Ctrl+P and SQL autocomplete.
type SearchHit struct {
	TableName string `json:"tableName"`
	GroupKey  string `json:"groupKey"`
}

// SearchCatalog searches physical tables in SQLite using multi-token LIKE/FTS5 in < 15ms across 60k rows.
func (s *Store) SearchCatalog(ctx context.Context, connID, schema, query string, limit int) ([]SearchHit, int, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	tokens := strings.Fields(strings.ToLower(strings.TrimSpace(query)))
	if len(tokens) == 0 {
		return []SearchHit{}, 0, nil
	}

	// Build safe tokenized LIKE clause backed by SQLite index scan; fast and supports arbitrary substring tokens (e.g. "101 20261207").
	conds := make([]string, 0, len(tokens))
	args := make([]any, 0, len(tokens)+3)
	args = append(args, connID, schema)
	for _, tok := range tokens {
		conds = append(conds, `(LOWER(table_name) LIKE ? OR LOWER(group_key) LIKE ?)`)
		pat := "%" + tok + "%"
		args = append(args, pat, pat)
	}
	whereSQL := `connection_id = ? AND schema_name = ? AND ` + strings.Join(conds, " AND ")

	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM table_catalog WHERE `+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	queryArgs := append(append([]any{}, args...), tokens[0]+"%", limit)
	rows, err := s.db.QueryContext(ctx, `
		SELECT table_name, group_key FROM table_catalog
		WHERE `+whereSQL+`
		ORDER BY CASE WHEN LOWER(table_name) LIKE ? THEN 0 ELSE 1 END, LENGTH(table_name) ASC, table_name DESC
		LIMIT ?
	`, queryArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	hits := make([]SearchHit, 0, min(limit, total))
	for rows.Next() {
		var h SearchHit
		if err := rows.Scan(&h.TableName, &h.GroupKey); err != nil {
			return nil, 0, err
		}
		hits = append(hits, h)
	}
	return hits, total, rows.Err()
}

// ---------- Schema Templates (Level-2 Lazy Cache) ----------

func (s *Store) GetSchemaTemplate(ctx context.Context, connID, schema, groupKey string) (*driver.TableDetail, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `
		SELECT detail_json FROM schema_templates
		WHERE connection_id = ? AND schema_name = ? AND group_key = ?
	`, connID, schema, groupKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var detail driver.TableDetail
	if err := json.Unmarshal([]byte(raw), &detail); err != nil {
		return nil, err
	}
	return &detail, nil
}

func (s *Store) SaveSchemaTemplate(ctx context.Context, connID, schema, groupKey string, detail *driver.TableDetail) error {
	raw, err := json.Marshal(detail)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO schema_templates (connection_id, schema_name, group_key, template_table, detail_json, updated_at)
		VALUES (?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(connection_id, schema_name, group_key) DO UPDATE SET
			template_table = excluded.template_table,
			detail_json = excluded.detail_json,
			updated_at = CURRENT_TIMESTAMP
	`, connID, schema, groupKey, detail.Table, string(raw))
	return err
}

func (s *Store) ListSchemaTemplates(ctx context.Context, connID, schema string) (map[string]*driver.TableDetail, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT group_key, detail_json
		FROM schema_templates
		WHERE connection_id = ? AND schema_name = ?
	`, connID, schema)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*driver.TableDetail{}
	for rows.Next() {
		var gk, raw string
		if err := rows.Scan(&gk, &raw); err != nil {
			continue
		}
		var det driver.TableDetail
		if json.Unmarshal([]byte(raw), &det) == nil {
			out[gk] = &det
		}
	}
	return out, rows.Err()
}

// ObjectInspectorCacheEntry holds a persisted ObjectDetail JSON snapshot and its structural fingerprint.
type ObjectInspectorCacheEntry struct {
	Fingerprint string
	DetailJSON  string
	UpdatedAt   string
}

// GetObjectInspectorCache returns the cached ObjectDetail JSON for a connection/schema/object, or (nil, nil) on miss.
func (s *Store) GetObjectInspectorCache(ctx context.Context, connID, schema, objectName string) (*ObjectInspectorCacheEntry, error) {
	var entry ObjectInspectorCacheEntry
	err := s.db.QueryRowContext(ctx, `
		SELECT fingerprint, detail_json, updated_at
		FROM object_inspector_cache
		WHERE connection_id = ? AND schema_name = ? AND object_name = ?
	`, connID, schema, objectName).Scan(&entry.Fingerprint, &entry.DetailJSON, &entry.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &entry, nil
}

// SaveObjectInspectorCache upserts a serialized ObjectDetail snapshot and structural fingerprint.
func (s *Store) SaveObjectInspectorCache(ctx context.Context, connID, schema, objectName, fingerprint, detailJSON string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO object_inspector_cache (connection_id, schema_name, object_name, fingerprint, detail_json, updated_at)
		VALUES (?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(connection_id, schema_name, object_name) DO UPDATE SET
			fingerprint = excluded.fingerprint,
			detail_json = excluded.detail_json,
			updated_at = CURRENT_TIMESTAMP
	`, connID, schema, objectName, fingerprint, detailJSON)
	return err
}

// FindSchemaTemplateByTable looks up a cached TableDetail matching the table name or group key as a warm-start fallback.
func (s *Store) FindSchemaTemplateByTable(ctx context.Context, connID, schema, tableName string) (*driver.TableDetail, string, error) {
	var raw, updatedAt string
	err := s.db.QueryRowContext(ctx, `
		SELECT detail_json, updated_at
		FROM schema_templates
		WHERE connection_id = ? AND schema_name = ? AND (template_table = ? OR group_key = ?)
		ORDER BY updated_at DESC
		LIMIT 1
	`, connID, schema, tableName, tableName).Scan(&raw, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	var detail driver.TableDetail
	if err := json.Unmarshal([]byte(raw), &detail); err != nil {
		return nil, "", err
	}
	return &detail, updatedAt, nil
}

// ---------- Sharding Rules ----------

type SavedRulePackInfo struct {
	ConnID    string `json:"connId"`
	ConnName  string `json:"connName"`
	Env       string `json:"env"`
	Schema    string `json:"schema"`
	PackName  string `json:"packName"`
	RuleCount int    `json:"ruleCount"`
	UpdatedAt string `json:"updatedAt"`
}

func (s *Store) GetRulePackYAML(ctx context.Context, connID, schema string) (string, error) {
	var body string
	err := s.db.QueryRowContext(ctx, `
		SELECT yaml_body FROM sharding_rules WHERE connection_id = ? AND schema_name = ?
	`, connID, schema).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) && schema != "" {
		err = s.db.QueryRowContext(ctx, `
			SELECT yaml_body FROM sharding_rules WHERE connection_id = ? AND schema_name = ''
		`, connID).Scan(&body)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return body, err
}

func (s *Store) SaveRulePackYAML(ctx context.Context, connID, schema, yamlBody string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO sharding_rules (connection_id, schema_name, yaml_body, updated_at)
		VALUES (?, ?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(connection_id, schema_name) DO UPDATE SET
			yaml_body = excluded.yaml_body,
			updated_at = CURRENT_TIMESTAMP
	`, connID, schema, yamlBody); err != nil {
		return err
	}
	if schema != "" {
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM sharding_rules WHERE connection_id = ? AND schema_name = ''
		`, connID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) DeleteRulePackYAML(ctx context.Context, connID, schema string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `
		DELETE FROM sharding_rules WHERE connection_id = ? AND schema_name = ?
	`, connID, schema); err != nil {
		return err
	}
	if schema != "" {
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM sharding_rules WHERE connection_id = ? AND schema_name = ''
		`, connID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) ListConnectionRulePacks(ctx context.Context, connID string) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT schema_name, yaml_body FROM sharding_rules WHERE connection_id = ?
	`, connID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]string)
	for rows.Next() {
		var sch, body string
		if err := rows.Scan(&sch, &body); err != nil {
			return nil, err
		}
		out[sch] = body
	}
	return out, rows.Err()
}

func (s *Store) ListSavedRulePacks(ctx context.Context) ([]SavedRulePackInfo, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT
			r.connection_id,
			COALESCE(c.name, r.connection_id),
			COALESCE(c.env, ''),
			r.schema_name,
			r.yaml_body,
			COALESCE(CAST(r.updated_at AS TEXT), '')
		FROM sharding_rules r
		LEFT JOIN connections c ON c.id = r.connection_id
		ORDER BY r.updated_at DESC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]SavedRulePackInfo, 0)
	for rows.Next() {
		var item SavedRulePackInfo
		var yamlBody string
		if err := rows.Scan(&item.ConnID, &item.ConnName, &item.Env, &item.Schema, &yamlBody, &item.UpdatedAt); err != nil {
			return nil, err
		}
		pack, err := sharding.ImportYAML([]byte(yamlBody))
		if err != nil || len(pack.Rules) == 0 {
			continue
		}
		item.PackName = pack.Name
		item.RuleCount = len(pack.Rules)
		out = append(out, item)
	}
	return out, rows.Err()
}

// ---------- Capacity Snapshots ----------

func (s *Store) SaveCapacitySnapshot(ctx context.Context, snap *stats.CapacitySnapshot) error {
	raw, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO capacity_snapshots (connection_id, schema_name, collected_at, total_data_bytes, total_index_bytes, total_free_bytes, payload_json)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`, snap.ConnectionID, snap.Schema, snap.CollectedAt.UTC().Format(time.RFC3339), snap.DataBytes, snap.IndexBytes, snap.FreeBytes, string(raw))
	return err
}

func (s *Store) LatestCapacitySnapshot(ctx context.Context, connID, schema string) (*stats.CapacitySnapshot, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `
		SELECT payload_json FROM capacity_snapshots
		WHERE connection_id = ? AND schema_name = ?
		ORDER BY collected_at DESC LIMIT 1
	`, connID, schema).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var snap stats.CapacitySnapshot
	if err := json.Unmarshal([]byte(raw), &snap); err != nil {
		return nil, err
	}
	return &snap, nil
}

// FindSnapshotBefore returns the closest snapshot taken at or before targetTime (for 24h / 7d delta).
func (s *Store) FindSnapshotBefore(ctx context.Context, connID, schema string, targetTime time.Time) (*stats.CapacitySnapshot, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `
		SELECT payload_json FROM capacity_snapshots
		WHERE connection_id = ? AND schema_name = ? AND collected_at <= ?
		ORDER BY collected_at DESC LIMIT 1
	`, connID, schema, targetTime.UTC().Format(time.RFC3339)).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var snap stats.CapacitySnapshot
	if err := json.Unmarshal([]byte(raw), &snap); err != nil {
		return nil, err
	}
	return &snap, nil
}

// CapacityPoint is one historical point for trend charts.
type CapacityPoint struct {
	CollectedAt string `json:"collectedAt"`
	DataBytes   int64  `json:"dataBytes"`
	IndexBytes  int64  `json:"indexBytes"`
	FreeBytes   int64  `json:"freeBytes"`
}

func (s *Store) ListCapacityHistory(ctx context.Context, connID, schema string, days int) ([]CapacityPoint, error) {
	if days <= 0 {
		days = 7
	}
	since := time.Now().UTC().AddDate(0, 0, -days).Format(time.RFC3339)
	rows, err := s.db.QueryContext(ctx, `
		SELECT collected_at, total_data_bytes, total_index_bytes, total_free_bytes
		FROM capacity_snapshots
		WHERE connection_id = ? AND schema_name = ? AND collected_at >= ?
		ORDER BY collected_at ASC
	`, connID, schema, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]CapacityPoint, 0)
	for rows.Next() {
		var p CapacityPoint
		if err := rows.Scan(&p.CollectedAt, &p.DataBytes, &p.IndexBytes, &p.FreeBytes); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ---------- Query History ----------

type QueryHistoryRecord struct {
	ID         string `json:"id"`
	DocID      string `json:"docId"`
	ConnID     string `json:"connId"`
	DB         string `json:"db"`
	SQL        string `json:"sql"`
	OK         bool   `json:"ok"`
	DurationMs int64  `json:"durationMs"`
	Rows       int64  `json:"rows"`
	At         int64  `json:"at"`
}

func (s *Store) AddQueryHistory(ctx context.Context, r QueryHistoryRecord) error {
	okInt := 0
	if r.OK {
		okInt = 1
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT OR REPLACE INTO query_history (id, doc_id, conn_id, db_name, sql_text, ok, duration_ms, rows_count, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, r.ID, r.DocID, r.ConnID, r.DB, r.SQL, okInt, r.DurationMs, r.Rows, r.At)
	return err
}

func (s *Store) ListQueryHistory(ctx context.Context, limit int) ([]QueryHistoryRecord, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, doc_id, conn_id, db_name, sql_text, ok, duration_ms, rows_count, created_at
		FROM query_history ORDER BY created_at DESC LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]QueryHistoryRecord, 0)
	for rows.Next() {
		var r QueryHistoryRecord
		var okInt int
		if err := rows.Scan(&r.ID, &r.DocID, &r.ConnID, &r.DB, &r.SQL, &okInt, &r.DurationMs, &r.Rows, &r.At); err != nil {
			return nil, err
		}
		r.OK = okInt != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) ClearQueryHistory(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM query_history`)
	return err
}

// ---------- Audit Log ----------

type AuditRecord struct {
	ID         int64  `json:"id"`
	At         string `json:"at"`
	OSUser     string `json:"osUser"`
	ClientAddr string `json:"clientAddr,omitempty"`
	ConnID     string `json:"connId"`
	Env        string `json:"env"`
	Action     string `json:"action"`
	Risk       string `json:"risk"`
	Statement  string `json:"statement"`
	StmtHash   string `json:"stmtHash"`
	Affected   int64  `json:"affected"`
	Result     string `json:"result"`
	Error      string `json:"error,omitempty"`
	DurationMs int64  `json:"durationMs"`
}

type AuditFilter struct {
	ConnID string `json:"connId,omitempty"`
	Env    string `json:"env,omitempty"`
	Risk   string `json:"risk,omitempty"`   // exact or "high_plus"
	Action string `json:"action,omitempty"` // exact or prefix
	Result string `json:"result,omitempty"`
	From   string `json:"from,omitempty"`
	To     string `json:"to,omitempty"`
	Query  string `json:"query,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

func (s *Store) InsertAuditLog(ctx context.Context, r AuditRecord) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO audit_log (os_user, client_addr, connection_id, env, action, risk, statement, stmt_hash, affected, result, error, duration_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, r.OSUser, r.ClientAddr, r.ConnID, r.Env, r.Action, r.Risk, r.Statement, r.StmtHash, r.Affected, r.Result, r.Error, r.DurationMs)
	return err
}

func (s *Store) ListAuditLogs(ctx context.Context, f AuditFilter) ([]AuditRecord, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 200
	}
	if limit > 5000 {
		limit = 5000
	}
	var conds []string
	var args []any
	if v := strings.TrimSpace(f.ConnID); v != "" {
		conds = append(conds, `connection_id = ?`)
		args = append(args, v)
	}
	if v := strings.TrimSpace(f.Env); v != "" {
		conds = append(conds, `env = ?`)
		args = append(args, v)
	}
	if v := strings.TrimSpace(f.Risk); v != "" {
		if v == "high_plus" {
			conds = append(conds, `risk IN ('high', 'destructive')`)
		} else {
			conds = append(conds, `risk = ?`)
			args = append(args, v)
		}
	}
	if v := strings.TrimSpace(f.Action); v != "" {
		conds = append(conds, `(action = ? OR action LIKE ?)`)
		args = append(args, v, v+":%")
	}
	if v := strings.TrimSpace(f.Result); v != "" {
		conds = append(conds, `result = ?`)
		args = append(args, v)
	}
	if v := strings.TrimSpace(f.From); v != "" {
		if len(v) == 10 {
			v += " 00:00:00"
		}
		conds = append(conds, `at >= ?`)
		args = append(args, v)
	}
	if v := strings.TrimSpace(f.To); v != "" {
		if len(v) == 10 {
			v += " 23:59:59"
		}
		conds = append(conds, `at <= ?`)
		args = append(args, v)
	}
	if v := strings.TrimSpace(f.Query); v != "" {
		like := "%" + v + "%"
		conds = append(conds, `(statement LIKE ? OR stmt_hash LIKE ? OR os_user LIKE ? OR client_addr LIKE ? OR error LIKE ? OR action LIKE ?)`)
		args = append(args, like, like, like, like, like, like)
	}
	q := `SELECT id, at, os_user, client_addr, connection_id, env, action, risk, statement, stmt_hash, affected, result, error, duration_ms FROM audit_log`
	if len(conds) > 0 {
		q += ` WHERE ` + strings.Join(conds, ` AND `)
	}
	q += ` ORDER BY at DESC, id DESC LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]AuditRecord, 0)
	for rows.Next() {
		var r AuditRecord
		if err := rows.Scan(&r.ID, &r.At, &r.OSUser, &r.ClientAddr, &r.ConnID, &r.Env, &r.Action, &r.Risk, &r.Statement, &r.StmtHash, &r.Affected, &r.Result, &r.Error, &r.DurationMs); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ---------- Pinned MongoDB Collections ----------

// ListPinnedCollections returns pinned collection names for (connID, dbName) in pin order.
func (s *Store) ListPinnedCollections(ctx context.Context, connID, dbName string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT collection_name
		FROM pinned_collections
		WHERE connection_id = ? AND db_name = ?
		ORDER BY pinned_at ASC, collection_name ASC
	`, connID, dbName)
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

// TogglePinCollection toggles pin state for a collection and returns true if now pinned.
func (s *Store) TogglePinCollection(ctx context.Context, connID, dbName, collName string) (bool, error) {
	var exists int
	err := s.db.QueryRowContext(ctx, `
		SELECT 1 FROM pinned_collections
		WHERE connection_id = ? AND db_name = ? AND collection_name = ?
	`, connID, dbName, collName).Scan(&exists)
	if err == nil {
		_, derr := s.db.ExecContext(ctx, `
			DELETE FROM pinned_collections
			WHERE connection_id = ? AND db_name = ? AND collection_name = ?
		`, connID, dbName, collName)
		return false, derr
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	_, ierr := s.db.ExecContext(ctx, `
		INSERT INTO pinned_collections (connection_id, db_name, collection_name)
		VALUES (?, ?, ?)
		ON CONFLICT(connection_id, db_name, collection_name) DO NOTHING
	`, connID, dbName, collName)
	return true, ierr
}
