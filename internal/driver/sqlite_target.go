package driver

import (
	"context"
	"crypto/sha256"
	"database/sql"
	sqlDriver "database/sql/driver"
	"encoding/hex"
	"fmt"
	"hash/fnv"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/haloka/TableFold/internal/i18n"
	"modernc.org/sqlite"
)

const MaxSQLiteAttachments = 10

// SQLiteWALInspection summarizes pre-open file and WAL journal state on disk.
type SQLiteWALInspection struct {
	FilePath       string `json:"filePath"`
	Exists         bool   `json:"exists"`
	MainBytes      int64  `json:"mainBytes"`
	WalBytes       int64  `json:"walBytes"`
	ShmBytes       int64  `json:"shmBytes"`
	HasUnmergedWAL bool   `json:"hasUnmergedWal"`
}

// InspectSQLiteWAL inspects main/.db-wal/.db-shm sizes before opening a SQLite file.
func InspectSQLiteWAL(filePath string) SQLiteWALInspection {
	clean := strings.TrimSpace(filePath)
	out := SQLiteWALInspection{FilePath: clean}
	if clean == "" || clean == ":memory:" || strings.HasPrefix(clean, "file::memory:") {
		return out
	}
	if st, err := os.Stat(clean); err == nil && !st.IsDir() {
		out.Exists = true
		out.MainBytes = st.Size()
	}
	if st, err := os.Stat(clean + "-wal"); err == nil && !st.IsDir() {
		out.WalBytes = st.Size()
		if out.WalBytes > 0 {
			out.HasUnmergedWAL = true
		}
	}
	if st, err := os.Stat(clean + "-shm"); err == nil && !st.IsDir() {
		out.ShmBytes = st.Size()
	}
	return out
}

// ValidateSQLitePath normalizes a SQLite file path and enforces allowedRoot when configured (English locale).
func ValidateSQLitePath(filePath string, allowedRoot string) (string, error) {
	return ValidateSQLitePathWithLocale(filePath, allowedRoot, i18n.LocaleEN)
}

// ValidateSQLitePathWithLocale normalizes a SQLite file path and localizes validation errors using loc.
func ValidateSQLitePathWithLocale(filePath string, allowedRoot string, loc i18n.Locale) (string, error) {
	trimmed := strings.TrimSpace(filePath)
	if trimmed == "" {
		return "", fmt.Errorf("%s", i18n.TLocale(loc, "driver.sqlite_path_empty"))
	}
	if trimmed == ":memory:" {
		if allowedRoot != "" {
			return "", fmt.Errorf("%s", i18n.TLocale(loc, "driver.sqlite_memory_forbidden"))
		}
		return ":memory:", nil
	}
	absPath, err := filepath.Abs(filepath.Clean(trimmed))
	if err != nil {
		return "", fmt.Errorf("%s: %w", i18n.TLocale(loc, "driver.sqlite_path_resolve_failed"), err)
	}
	resolved := evalPathSymlinksBestEffort(absPath)

	if allowedRoot != "" {
		rootAbs, err := filepath.Abs(filepath.Clean(allowedRoot))
		if err != nil {
			return "", fmt.Errorf("%s: %w", i18n.TLocale(loc, "driver.sqlite_root_resolve_failed"), err)
		}
		rootResolved := evalPathSymlinksBestEffort(rootAbs)
		rel, err := filepath.Rel(rootResolved, resolved)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			return "", fmt.Errorf("%s", i18n.TLocale(loc, "driver.sqlite_path_outside_root", resolved, rootResolved))
		}
	}
	return resolved, nil
}

func evalPathSymlinksBestEffort(absPath string) string {
	if realPath, err := filepath.EvalSymlinks(absPath); err == nil {
		return realPath
	}
	dir := filepath.Dir(absPath)
	if realDir, err := filepath.EvalSymlinks(dir); err == nil {
		return filepath.Join(realDir, filepath.Base(absPath))
	}
	return absPath
}

func BuildSQLiteURI(absPath string, mode string) string {
	if absPath == ":memory:" {
		return ":memory:"
	}
	slash := filepath.ToSlash(absPath)
	// Percent-encode URI special characters while keeping Windows drive ':' and '/' intact.
	var esc strings.Builder
	for i := 0; i < len(slash); i++ {
		c := slash[i]
		switch c {
		case '%':
			esc.WriteString("%25")
		case '?':
			esc.WriteString("%3F")
		case '#':
			esc.WriteString("%23")
		case ' ':
			esc.WriteString("%20")
		default:
			esc.WriteByte(c)
		}
	}
	prefix := "file:"
	if !strings.HasPrefix(slash, "/") {
		// Windows paths like C:/data/app.db -> file:///C:/data/app.db (RFC 8089 / SQLite URI)
		prefix = "file:///"
	}
	u := prefix + esc.String()
	switch mode {
	case "immutable":
		return u + "?mode=ro&immutable=1"
	case "ro":
		return u + "?mode=ro&_busy_timeout=5000"
	default:
		return u + "?_busy_timeout=5000&_foreign_keys=on&_synchronous=NORMAL"
	}
}

type sqliteTargetConnector struct {
	base        sqlDriver.Connector
	mode        string
	attachments []SQLiteAttachment
	allowedRoot string
}

func (c *sqliteTargetConnector) Driver() sqlDriver.Driver {
	return c.base.Driver()
}

func (c *sqliteTargetConnector) Connect(ctx context.Context) (sqlDriver.Conn, error) {
	conn, err := c.base.Connect(ctx)
	if err != nil {
		return nil, err
	}

	execer, hasExec := conn.(sqlite.ExecQuerierContext)
	if hasExec {
		if c.mode == "rw" {
			// Enforce foreign keys and reasonable busy timeout on every pooled connection.
			if _, err := execer.ExecContext(ctx, "PRAGMA busy_timeout = 5000", nil); err != nil {
				_ = conn.Close()
				return nil, fmt.Errorf("set sqlite busy_timeout: %w", err)
			}
			if _, err := execer.ExecContext(ctx, "PRAGMA foreign_keys = ON", nil); err != nil {
				_ = conn.Close()
				return nil, fmt.Errorf("set sqlite foreign_keys: %w", err)
			}
		}

		for _, att := range c.attachments {
			attMode := "ro"
			if !att.ReadOnly && c.mode == "rw" {
				attMode = "rw"
			} else if c.mode == "immutable" {
				attMode = "immutable"
			}
			attURI := BuildSQLiteURI(att.FilePath, attMode)
			alias := quoteSQLiteIdent(att.Alias)
			stmt := fmt.Sprintf("ATTACH DATABASE '%s' AS %s", strings.ReplaceAll(attURI, "'", "''"), alias)
			if _, err := execer.ExecContext(ctx, stmt, nil); err != nil {
				_ = conn.Close()
				return nil, fmt.Errorf("attach sqlite database %q (%s): %w", att.Alias, att.FilePath, err)
			}
		}
	}

	// Enforce server-mode path guard and read-only defense-in-depth at the SQLite authorizer layer.
	if c.allowedRoot != "" || c.mode == "ro" || c.mode == "immutable" {
		if reg, ok := conn.(sqlite.AuthorizerRegisterer); ok {
			allowedRoot := c.allowedRoot
			readOnly := c.mode == "ro" || c.mode == "immutable"
			_ = reg.RegisterAuthorizer(func(action sqlite.AuthorizerActionCode, arg1, arg2, dbName, triggerOrView string) sqlite.AuthorizerReturnCode {
				if allowedRoot != "" && action == sqlite.AuthAttach {
					candidate := extractSQLitePathFromAttachArg(arg1)
					if candidate == "" {
						return sqlite.AuthorizerDeny
					}
					if _, err := ValidateSQLitePath(candidate, allowedRoot); err != nil {
						return sqlite.AuthorizerDeny
					}
				}
				if readOnly && isSQLiteWriteAction(action, arg1, arg2) {
					return sqlite.AuthorizerDeny
				}
				return sqlite.AuthorizerOK
			})
		}
	}

	return conn, nil
}

func extractSQLitePathFromAttachArg(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || s == ":memory:" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(s), "file:") {
		if u, err := url.Parse(s); err == nil {
			p := u.Path
			if len(p) >= 3 && p[0] == '/' && p[2] == ':' {
				p = p[1:]
			}
			return filepath.FromSlash(p)
		}
		return ""
	}
	return s
}

func isSQLiteWriteAction(action sqlite.AuthorizerActionCode, arg1, arg2 string) bool {
	switch action {
	case sqlite.AuthInsert, sqlite.AuthUpdate, sqlite.AuthDelete,
		sqlite.AuthCreateTable, sqlite.AuthDropTable, sqlite.AuthAlterTable,
		sqlite.AuthCreateIndex, sqlite.AuthDropIndex,
		sqlite.AuthCreateTrigger, sqlite.AuthDropTrigger,
		sqlite.AuthCreateView, sqlite.AuthDropView,
		sqlite.AuthCreateVTable, sqlite.AuthDropVTable,
		sqlite.AuthReindex, sqlite.AuthAnalyze,
		sqlite.AuthAttach, sqlite.AuthDetach:
		return true
	case sqlite.AuthPragma:
		p := strings.ToLower(strings.TrimSpace(arg1))
		switch p {
		case "wal_checkpoint", "optimize", "incremental_vacuum", "shrink_memory",
			"writable_schema", "case_sensitive_like", "parser_trace", "vdbe_trace", "sql_trace":
			return true
		case "table_info", "table_xinfo", "table_list",
			"index_list", "index_info", "index_xinfo",
			"foreign_key_list", "foreign_key_check",
			"quick_check", "integrity_check", "index_check", "stats",
			"database_list", "collation_list", "function_list",
			"module_list", "pragma_list", "compile_options":
			return false
		default:
			// For all other pragmas, reading current value (arg2 == "") is allowed; setting a value (arg2 != "") is blocked.
			return arg2 != ""
		}
	}
	return false
}

type sqliteTargetDriver struct {
	profile       ConnectionProfile
	effectivePath string
	effectiveMode string
	tempDir       string
	walInspect    SQLiteWALInspection
	allowedRoot   string
	db            *sql.DB

	cancelSeq atomic.Int64
	cancelMu  sync.Mutex
	cancels   map[int64]context.CancelFunc
}

// OpenSQLiteTarget opens a target SQLite database with strict safety modes, WAL inspection, and ATTACH hooks.
func OpenSQLiteTarget(profile ConnectionProfile) (DBDriver, error) {
	return OpenSQLiteTargetWithRoot(profile, "")
}

// OpenSQLiteTargetWithRoot opens SQLite while optionally confining file paths to allowedRoot.
func OpenSQLiteTargetWithRoot(profile ConnectionProfile, allowedRoot string) (DBDriver, error) {
	return OpenSQLiteTargetWithRootAndLocale(profile, allowedRoot, i18n.LocaleEN)
}

// OpenSQLiteTargetWithRootAndLocale opens SQLite while optionally confining file paths and formatting errors in loc.
func OpenSQLiteTargetWithRootAndLocale(profile ConnectionProfile, allowedRoot string, loc i18n.Locale) (DBDriver, error) {
	cfg := profile.NormalizedSQLiteConfig()
	if len(cfg.Attachments) > MaxSQLiteAttachments {
		return nil, fmt.Errorf("%s", i18n.TLocale(loc, "driver.sqlite_max_attach", MaxSQLiteAttachments, len(cfg.Attachments)))
	}

	resolvedPath, err := ValidateSQLitePathWithLocale(cfg.FilePath, allowedRoot, loc)
	if err != nil {
		return nil, err
	}

	if resolvedPath != ":memory:" && (cfg.Mode == "ro" || cfg.Mode == "immutable") {
		if _, statErr := os.Stat(resolvedPath); statErr != nil {
			return nil, fmt.Errorf("%s: %w", i18n.TLocale(loc, "driver.sqlite_file_missing", resolvedPath), statErr)
		}
	}

	walInfo := InspectSQLiteWAL(resolvedPath)

	validAttachments := make([]SQLiteAttachment, 0, len(cfg.Attachments))
	seenAlias := map[string]bool{"main": true, "temp": true}
	for _, att := range cfg.Attachments {
		alias := strings.TrimSpace(att.Alias)
		if alias == "" {
			continue
		}
		lowerAlias := strings.ToLower(alias)
		if seenAlias[lowerAlias] {
			return nil, fmt.Errorf("%s", i18n.TLocale(loc, "driver.sqlite_attach_conflict", alias))
		}
		seenAlias[lowerAlias] = true
		attPath, err := ValidateSQLitePathWithLocale(att.FilePath, allowedRoot, loc)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", i18n.TLocale(loc, "driver.sqlite_attach_bad_path", alias), err)
		}
		if attPath != ":memory:" {
			if _, statErr := os.Stat(attPath); statErr != nil {
				return nil, fmt.Errorf("%s: %w", i18n.TLocale(loc, "driver.sqlite_attach_missing", alias), statErr)
			}
		}
		validAttachments = append(validAttachments, SQLiteAttachment{
			Alias:    alias,
			FilePath: attPath,
			ReadOnly: att.ReadOnly || cfg.Mode != "rw",
		})
	}

	openPath := resolvedPath
	openMode := cfg.Mode
	var tempDir string

	// If opening an immutable snapshot that has a non-empty -wal sidecar and user chose temp-copy RO,
	// copy .db / -wal / -shm into an isolated temp directory and open as mode=ro so original files stay untouched.
	if resolvedPath != ":memory:" && cfg.Mode == "immutable" && cfg.CopyTempWAL && walInfo.HasUnmergedWAL {
		td, cpErr := copySQLiteWithWALToTemp(resolvedPath)
		if cpErr != nil {
			return nil, fmt.Errorf("%s: %w", i18n.TLocale(loc, "driver.sqlite_wal_copy_failed"), cpErr)
		}
		tempDir = td
		openPath = filepath.Join(td, filepath.Base(resolvedPath))
		openMode = "ro"
	}

	uri := BuildSQLiteURI(openPath, openMode)
	baseConn, err := sqlite.NewConnector(uri)
	if err != nil {
		if tempDir != "" {
			_ = os.RemoveAll(tempDir)
		}
		return nil, fmt.Errorf("%s: %w", i18n.TLocale(loc, "driver.sqlite_connector_failed"), err)
	}

	conn := &sqliteTargetConnector{
		base:        baseConn,
		mode:        openMode,
		attachments: validAttachments,
		allowedRoot: allowedRoot,
	}

	db := sql.OpenDB(conn)
	if openPath == ":memory:" {
		db.SetMaxOpenConns(1)
	} else if openMode == "rw" {
		db.SetMaxOpenConns(4)
		db.SetMaxIdleConns(2)
	} else {
		db.SetMaxOpenConns(6)
		db.SetMaxIdleConns(2)
	}

	prof := profile
	prof.Dialect = DialectSQLite
	prof.Host = resolvedPath
	if prof.Database == "" {
		prof.Database = "main"
	}
	if cfg.Mode != "rw" {
		prof.ReadOnly = true
	}
	prof.SQLite = &cfg

	drv := &sqliteTargetDriver{
		profile:       prof,
		effectivePath: openPath,
		effectiveMode: openMode,
		tempDir:       tempDir,
		walInspect:    walInfo,
		allowedRoot:   allowedRoot,
		db:            db,
		cancels:       map[int64]context.CancelFunc{},
	}

	// Best-effort WAL mode initialization only when explicitly opened read-write on a real file.
	if cfg.Mode == "rw" && openPath != ":memory:" {
		_, _ = db.Exec("PRAGMA journal_mode = WAL;")
	}

	return drv, nil
}

func copySQLiteWithWALToTemp(srcPath string) (string, error) {
	td, err := os.MkdirTemp("", "tablefold-sqlite-wal-*")
	if err != nil {
		return "", err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(td)
		}
	}()

	base := filepath.Base(srcPath)
	files := []string{"", "-wal", "-shm"}
	for _, suffix := range files {
		src := srcPath + suffix
		st, err := os.Stat(src)
		if err != nil || st.IsDir() {
			if suffix == "" {
				return "", fmt.Errorf("stat %s: %w", src, err)
			}
			continue
		}
		if err := copyFileContents(src, filepath.Join(td, base+suffix)); err != nil {
			return "", err
		}
	}
	cleanup = false
	return td, nil
}

func copyFileContents(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func (d *sqliteTargetDriver) Dialect() Dialect           { return DialectSQLite }
func (d *sqliteTargetDriver) Profile() ConnectionProfile { return d.profile }
func (d *sqliteTargetDriver) RawDB() *sql.DB             { return d.db }
func (d *sqliteTargetDriver) WALInspection() SQLiteWALInspection {
	return d.walInspect
}
func (d *sqliteTargetDriver) EffectiveFilePath() string { return d.effectivePath }
func (d *sqliteTargetDriver) EffectiveMode() string     { return d.effectiveMode }

func (d *sqliteTargetDriver) Ping(ctx context.Context) (string, error) {
	var ver string
	if err := d.db.QueryRowContext(ctx, "SELECT sqlite_version()").Scan(&ver); err != nil {
		return "", err
	}
	return "SQLite " + ver, nil
}

func (d *sqliteTargetDriver) ServerInfo(ctx context.Context) (ServerInfo, error) {
	var ver, journalMode string
	_ = d.db.QueryRowContext(ctx, "SELECT sqlite_version()").Scan(&ver)
	_ = d.db.QueryRowContext(ctx, "PRAGMA main.journal_mode").Scan(&journalMode)
	return ServerInfo{
		Engine:     DialectSQLite,
		Version:    ver,
		RawVersion: "SQLite " + ver,
		ReadOnly:   d.profile.ReadOnly,
		Topology:   "file",
		Extra: map[string]string{
			"journalMode":   journalMode,
			"openMode":      d.profile.NormalizedSQLiteConfig().Mode,
			"effectiveMode": d.effectiveMode,
			"walWarning":    fmt.Sprintf("%t", d.walInspect.HasUnmergedWAL),
			"walBytes":      fmt.Sprintf("%d", d.walInspect.WalBytes),
		},
	}, nil
}

func (d *sqliteTargetDriver) Capabilities(ctx context.Context) (CapabilityManifest, error) {
	info, err := d.ServerInfo(ctx)
	if err != nil {
		return CapabilityManifest{}, err
	}
	cfg := d.profile.NormalizedSQLiteConfig()
	dbstatLevel := fullCap()
	if !d.hasCompileOption(ctx, "ENABLE_DBSTAT_VTAB") {
		dbstatLevel = noneCap(i18n.T(ctx, "driver.cap_sqlite_dbstat_reason"), i18n.T(ctx, "driver.cap_sqlite_dbstat_fix"))
	}

	txStatus := fullCap()
	rebuildStatus := fullCap()
	if cfg.Mode != "rw" {
		reason := i18n.T(ctx, "driver.cap_sqlite_ro_reason", cfg.Mode)
		fix := i18n.T(ctx, "driver.cap_sqlite_ro_fix")
		txStatus = partialCap(reason, fix)
		rebuildStatus = partialCap(i18n.T(ctx, "driver.cap_sqlite_ro_rebuild_reason", cfg.Mode), fix)
	}

	return CapabilityManifest{
		ConnID: d.profile.ID,
		Server: info,
		Features: map[FeatureKey]FeatureStatus{
			FeatQueryEditor:         fullCap(),
			FeatQueryCancel:         fullCap(),
			FeatQueryTxManual:       txStatus,
			FeatQuerySharding:       fullCap(),
			FeatExplainEstimate:     fullCap(),
			FeatExplainAnalyze:      noneCap(i18n.T(ctx, "driver.cap_sqlite_no_analyze_reason"), i18n.T(ctx, "driver.cap_sqlite_no_analyze_fix")),
			FeatInspectorDDL:        fullCap(),
			FeatInspectorRebuild:    rebuildStatus,
			FeatInspectorAffinity:   fullCap(),
			FeatInspectorPartitions: noneCap(i18n.T(ctx, "driver.cap_sqlite_no_partitions"), ""),
			FeatStorageOverview:     fullCap(),
			FeatStorageDbstat:       dbstatLevel,
			FeatStorageBloat:        noneCap(i18n.T(ctx, "driver.cap_sqlite_no_bloat"), ""),
			FeatMonitorSessions:     noneCap(i18n.T(ctx, "driver.cap_sqlite_sessions_reason"), i18n.T(ctx, "driver.cap_sqlite_sessions_fix")),
			FeatMonitorLocks:        noneCap(i18n.T(ctx, "driver.cap_sqlite_locks"), ""),
			FeatMonitorSlowQueries:  noneCap(i18n.T(ctx, "driver.cap_sqlite_slow_reason"), i18n.T(ctx, "driver.cap_sqlite_slow_fix")),
			FeatInternalsSettings:   fullCap(),
			FeatInternalsRepl:       noneCap(i18n.T(ctx, "driver.cap_sqlite_repl_reason"), i18n.T(ctx, "driver.cap_sqlite_repl_fix")),
			FeatInternalsSecurity:   noneCap(i18n.T(ctx, "driver.cap_sqlite_security"), ""),
			FeatHealthChecks:        fullCap(),
			FeatBackupCLIGen:        noneCap(i18n.T(ctx, "driver.cap_sqlite_backup_cli"), ""),
			FeatBackupOnlineCopy:    fullCap(),
		},
	}, nil
}

func (d *sqliteTargetDriver) hasCompileOption(ctx context.Context, opt string) bool {
	var hit int
	_ = d.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_compile_options WHERE compile_options = ?)", opt).Scan(&hit)
	return hit > 0
}

func (d *sqliteTargetDriver) ListDatabases(ctx context.Context) ([]string, error) {
	rows, err := d.db.QueryContext(ctx, "PRAGMA database_list")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]string, 0, 4)
	for rows.Next() {
		var seq int
		var name string
		var file sql.NullString
		if err := rows.Scan(&seq, &name, &file); err != nil {
			return nil, err
		}
		if name == "temp" {
			continue
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

type sqliteTableListRow struct {
	Schema string
	Name   string
	Type   string
	NCol   int
	WR     int
	Strict int
}

var reUsingVTab = regexp.MustCompile(`(?is)\bUSING\s+([A-Za-z_][A-Za-z0-9_]*)`)

func (d *sqliteTargetDriver) ListTables(ctx context.Context, schema string) ([]TableMeta, error) {
	if schema == "" {
		schema = "main"
	}
	qSchema := quoteSQLiteIdent(schema)
	rows, err := d.db.QueryContext(ctx, fmt.Sprintf("PRAGMA %s.table_list", qSchema))
	if err != nil {
		return nil, fmt.Errorf("pragma %s.table_list: %w", schema, err)
	}
	defer rows.Close()

	out := make([]TableMeta, 0, 64)
	for rows.Next() {
		var r sqliteTableListRow
		if err := rows.Scan(&r.Schema, &r.Name, &r.Type, &r.NCol, &r.WR, &r.Strict); err != nil {
			return nil, err
		}
		if strings.HasPrefix(r.Name, "sqlite_") {
			continue
		}
		// Fold shadow tables away from top-level flat table lists.
		if r.Type == "shadow" {
			continue
		}
		out = append(out, TableMeta{Schema: schema, Name: r.Name})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, rows.Err()
}

func (d *sqliteTargetDriver) ListChildren(ctx context.Context, path CatalogPath) ([]CatalogNode, error) {
	if path.Catalog == "" {
		rows, err := d.db.QueryContext(ctx, "PRAGMA database_list")
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var nodes []CatalogNode
		for rows.Next() {
			var seq int
			var name string
			var file sql.NullString
			if err := rows.Scan(&seq, &name, &file); err != nil {
				return nil, err
			}
			if name == "temp" {
				continue
			}
			meta := map[string]string{}
			if file.String != "" {
				meta["file"] = filepath.Base(file.String)
				meta["fullPath"] = file.String
			}
			var badges []string
			if name != "main" {
				badges = append(badges, "ATTACH")
			}
			nodes = append(nodes, CatalogNode{
				Path:        CatalogPath{Catalog: name, Kind: NodeDatabase, Name: name},
				DisplayName: name,
				Badges:      badges,
				HasChildren: true,
				Meta:        meta,
			})
		}
		return nodes, rows.Err()
	}

	schema := path.Catalog
	qSchema := quoteSQLiteIdent(schema)

	// Load schema DDL map to identify virtual table modules & triggers cleanly.
	ddlByName := map[string]string{}
	typeByName := map[string]string{}
	sRows, err := d.db.QueryContext(ctx, fmt.Sprintf("SELECT type, name, COALESCE(sql, '') FROM %s.sqlite_schema", qSchema))
	if err == nil {
		for sRows.Next() {
			var t, n, s string
			if sRows.Scan(&t, &n, &s) == nil {
				ddlByName[n] = s
				typeByName[n] = t
			}
		}
		sRows.Close()
	}

	rows, err := d.db.QueryContext(ctx, fmt.Sprintf("PRAGMA %s.table_list", qSchema))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var all []sqliteTableListRow
	var virtualNames []string
	var shadowRows []sqliteTableListRow
	for rows.Next() {
		var r sqliteTableListRow
		if err := rows.Scan(&r.Schema, &r.Name, &r.Type, &r.NCol, &r.WR, &r.Strict); err != nil {
			return nil, err
		}
		if strings.HasPrefix(r.Name, "sqlite_") {
			continue
		}
		all = append(all, r)
		if r.Type == "virtual" {
			virtualNames = append(virtualNames, r.Name)
		} else if r.Type == "shadow" {
			shadowRows = append(shadowRows, r)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Match shadow tables to owning virtual tables (longest prefix match).
	sort.Slice(virtualNames, func(i, j int) bool { return len(virtualNames[i]) > len(virtualNames[j]) })
	shadowsOf := map[string][]sqliteTableListRow{}
	for _, sh := range shadowRows {
		owner := ""
		for _, vt := range virtualNames {
			if strings.HasPrefix(sh.Name, vt+"_") {
				owner = vt
				break
			}
		}
		if owner != "" {
			shadowsOf[owner] = append(shadowsOf[owner], sh)
		}
	}

	// Returning folded shadow tables when expanding a specific virtual table node.
	if path.Kind == NodeVirtualTable && path.Name != "" {
		shList := shadowsOf[path.Name]
		nodes := make([]CatalogNode, 0, len(shList))
		for _, sh := range shList {
			nodes = append(nodes, CatalogNode{
				Path:        CatalogPath{Catalog: schema, Namespace: schema, Kind: NodeShadowTable, Name: sh.Name},
				ParentName:  path.Name,
				DisplayName: sh.Name,
				Badges:      []string{"SHADOW"},
				Actions:     []string{"browse", "inspect"},
				HasChildren: false,
				Meta:        map[string]string{"ncol": fmt.Sprintf("%d", sh.NCol)},
			})
		}
		sort.Slice(nodes, func(i, j int) bool { return nodes[i].DisplayName < nodes[j].DisplayName })
		return nodes, nil
	}

	nodes := make([]CatalogNode, 0, len(all))
	for _, r := range all {
		if r.Type == "shadow" {
			continue
		}
		var kind NodeKind
		var badges []string
		var hasChildren bool
		var childCount int
		actions := []string{"browse", "inspect", "ddl"}

		switch r.Type {
		case "view":
			kind = NodeView
			badges = append(badges, "VIEW")
		case "virtual":
			kind = NodeVirtualTable
			mod := parseVirtualModule(ddlByName[r.Name])
			if mod != "" {
				badges = append(badges, mod)
			} else {
				badges = append(badges, "VIRTUAL")
			}
			sh := shadowsOf[r.Name]
			childCount = len(sh)
			hasChildren = childCount > 0
		default:
			kind = NodeTable
			if r.Strict == 1 {
				badges = append(badges, "STRICT")
			}
			if r.WR == 1 {
				badges = append(badges, "WITHOUT ROWID")
			}
			if !d.profile.ReadOnly {
				actions = append(actions, "rebuild")
			}
			actions = append(actions, "affinity")
		}

		nodes = append(nodes, CatalogNode{
			Path:          CatalogPath{Catalog: schema, Namespace: schema, Kind: kind, Name: r.Name},
			DisplayName:   r.Name,
			Badges:        badges,
			Actions:       actions,
			HasChildren:   hasChildren,
			ChildrenCount: childCount,
			Meta:          map[string]string{"ncol": fmt.Sprintf("%d", r.NCol)},
		})
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].DisplayName < nodes[j].DisplayName })
	return nodes, nil
}

func parseVirtualModule(ddl string) string {
	m := reUsingVTab.FindStringSubmatch(ddl)
	if len(m) < 2 {
		return ""
	}
	upper := strings.ToUpper(m[1])
	switch upper {
	case "RTREE", "RTREE_I32":
		return "R*Tree"
	default:
		return upper
	}
}

func (d *sqliteTargetDriver) CatalogFingerprint(ctx context.Context, schema string) (CatalogFingerprint, error) {
	if schema == "" {
		schema = "main"
	}
	qSchema := quoteSQLiteIdent(schema)
	rows, err := d.db.QueryContext(ctx, fmt.Sprintf("PRAGMA %s.table_list", qSchema))
	if err != nil {
		return CatalogFingerprint{}, err
	}
	defer rows.Close()

	var names []string
	for rows.Next() {
		var r sqliteTableListRow
		if err := rows.Scan(&r.Schema, &r.Name, &r.Type, &r.NCol, &r.WR, &r.Strict); err != nil {
			return CatalogFingerprint{}, err
		}
		if strings.HasPrefix(r.Name, "sqlite_") || r.Type == "shadow" {
			continue
		}
		names = append(names, r.Name+":"+r.Type)
	}
	if err := rows.Err(); err != nil {
		return CatalogFingerprint{}, err
	}
	sort.Strings(names)
	h := fnv.New64a()
	for _, n := range names {
		_, _ = h.Write([]byte(n))
		_, _ = h.Write([]byte{0})
	}
	return CatalogFingerprint{
		TableCount:  int64(len(names)),
		Fingerprint: fmt.Sprintf("%016x", h.Sum64()),
	}, nil
}

func (d *sqliteTargetDriver) DescribeTable(ctx context.Context, schema, table string) (*TableDetail, error) {
	if schema == "" {
		schema = "main"
	}
	qSchema := quoteSQLiteIdent(schema)

	detail := &TableDetail{
		Schema:      schema,
		Table:       table,
		PrimaryKeys: []string{},
		UniqueKeys:  [][]string{},
		Columns:     []ColumnMeta{},
		Indexes:     []IndexMeta{},
	}

	var objType, ddl sql.NullString
	err := d.db.QueryRowContext(ctx,
		fmt.Sprintf("SELECT type, COALESCE(sql, '') FROM %s.sqlite_schema WHERE name = ? LIMIT 1", qSchema),
		table,
	).Scan(&objType, &ddl)
	if err != nil && err != sql.ErrNoRows {
		return nil, fmt.Errorf("lookup sqlite object %s.%s: %w", schema, table, err)
	}
	detail.DDL = ddl.String

	// Check table_list flags (wr / strict / type) for the target table only.
	applyTableListRow := func(r sqliteTableListRow) {
		detail.WithoutRowID = r.WR == 1
		detail.Strict = r.Strict == 1
		switch r.Type {
		case "virtual":
			detail.Kind = "virtual_table"
			detail.VirtualModule = parseVirtualModule(detail.DDL)
		case "view":
			detail.Kind = "view"
		case "shadow":
			detail.Kind = "shadow_table"
		default:
			detail.Kind = "table"
		}
	}

	tlRows, tlErr := d.db.QueryContext(ctx, fmt.Sprintf("PRAGMA %s.table_list(%s)", qSchema, quoteSQLiteIdent(table)))
	if tlErr == nil {
		for tlRows.Next() {
			var r sqliteTableListRow
			if tlRows.Scan(&r.Schema, &r.Name, &r.Type, &r.NCol, &r.WR, &r.Strict) == nil && r.Name == table {
				applyTableListRow(r)
				break
			}
		}
		tlRows.Close()
	} else {
		// Fallback for older SQLite builds without PRAGMA table_list(name).
		if fbRows, fbErr := d.db.QueryContext(ctx, fmt.Sprintf("PRAGMA %s.table_list", qSchema)); fbErr == nil {
			for fbRows.Next() {
				var r sqliteTableListRow
				if fbRows.Scan(&r.Schema, &r.Name, &r.Type, &r.NCol, &r.WR, &r.Strict) == nil && r.Name == table {
					applyTableListRow(r)
					break
				}
			}
			fbRows.Close()
		}
	}

	if detail.Kind == "virtual_table" {
		if shRows, shErr := d.db.QueryContext(ctx,
			fmt.Sprintf("SELECT name FROM %s.sqlite_schema WHERE type = 'table' AND name LIKE ? ORDER BY name ASC", qSchema),
			table+"_%",
		); shErr == nil {
			var shadows []string
			prefix := table + "_"
			for shRows.Next() {
				var name string
				if shRows.Scan(&name) == nil && strings.HasPrefix(name, prefix) {
					shadows = append(shadows, name)
				}
			}
			shRows.Close()
			sort.Strings(shadows)
			detail.ShadowTables = shadows
		}
	}

	// Columns via PRAGMA table_xinfo (includes hidden & generated columns).
	xRows, err := d.db.QueryContext(ctx, fmt.Sprintf("PRAGMA %s.table_xinfo(%s)", qSchema, quoteSQLiteIdent(table)))
	if err != nil {
		return nil, fmt.Errorf("pragma %s.table_xinfo(%s): %w", schema, table, err)
	}
	defer xRows.Close()

	type pkOrder struct {
		pos  int
		name string
	}
	var pks []pkOrder

	for xRows.Next() {
		var cid, notNull, pk, hidden int
		var name, colType string
		var dflt sql.NullString
		if err := xRows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk, &hidden); err != nil {
			return nil, err
		}
		if hidden == 1 {
			continue
		}
		col := ColumnMeta{
			Name:       name,
			Type:       colType,
			Affinity:   SQLiteColumnAffinity(colType),
			Nullable:   notNull == 0 && pk == 0,
			PrimaryKey: pk > 0,
			Generated:  hidden == 2 || hidden == 3,
			Hidden:     hidden,
			HasDefault: dflt.Valid,
			DefaultVal: dflt.String,
		}
		detail.Columns = append(detail.Columns, col)
		if pk > 0 {
			pks = append(pks, pkOrder{pos: pk, name: name})
		}
	}
	if err := xRows.Err(); err != nil {
		return nil, err
	}

	sort.Slice(pks, func(i, j int) bool { return pks[i].pos < pks[j].pos })
	for _, p := range pks {
		detail.PrimaryKeys = append(detail.PrimaryKeys, p.name)
	}
	detail.NoPK = len(detail.PrimaryKeys) == 0

	// Indexes via PRAGMA index_list + index_info + sqlite_schema SQL.
	idxSQLMap := map[string]string{}
	if sIdxRows, err := d.db.QueryContext(ctx,
		fmt.Sprintf("SELECT name, COALESCE(sql, '') FROM %s.sqlite_schema WHERE type = 'index' AND tbl_name = ?", qSchema),
		table,
	); err == nil {
		for sIdxRows.Next() {
			var n, s string
			if sIdxRows.Scan(&n, &s) == nil {
				idxSQLMap[n] = s
			}
		}
		sIdxRows.Close()
	}

	type rawIdx struct {
		name    string
		unique  bool
		origin  string
		partial bool
	}
	var rawIdxs []rawIdx
	if iRows, err := d.db.QueryContext(ctx, fmt.Sprintf("PRAGMA %s.index_list(%s)", qSchema, quoteSQLiteIdent(table))); err == nil {
		for iRows.Next() {
			var seq, unique, partial int
			var idxName, origin string
			if iRows.Scan(&seq, &idxName, &unique, &origin, &partial) == nil {
				rawIdxs = append(rawIdxs, rawIdx{
					name:    idxName,
					unique:  unique == 1,
					origin:  origin,
					partial: partial == 1,
				})
			}
		}
		iRows.Close()
	}

	ukSingle := map[string]bool{}
	for _, ri := range rawIdxs {
		var cols []string
		if icRows, err := d.db.QueryContext(ctx, fmt.Sprintf("PRAGMA %s.index_info(%s)", qSchema, quoteSQLiteIdent(ri.name))); err == nil {
			for icRows.Next() {
				var seqno, cid int
				var cName sql.NullString
				if icRows.Scan(&seqno, &cid, &cName) == nil {
					if cName.Valid {
						cols = append(cols, cName.String)
					} else {
						cols = append(cols, "(expr)")
					}
				}
			}
			icRows.Close()
		}
		idxSQL := idxSQLMap[ri.name]
		var partialWhere string
		if ri.partial && idxSQL != "" {
			if pos := strings.LastIndex(strings.ToUpper(idxSQL), " WHERE "); pos > 0 {
				partialWhere = strings.TrimSpace(idxSQL[pos+7:])
			}
		}
		detail.Indexes = append(detail.Indexes, IndexMeta{
			Name:         ri.name,
			Columns:      cols,
			Unique:       ri.unique,
			PartialWhere: partialWhere,
			Origin:       ri.origin,
			SQL:          idxSQL,
		})
		if ri.unique && ri.origin != "pk" && len(cols) > 0 && !ri.partial {
			hasExpr := false
			for _, c := range cols {
				if c == "(expr)" {
					hasExpr = true
					break
				}
			}
			if !hasExpr {
				detail.UniqueKeys = append(detail.UniqueKeys, cols)
				if len(cols) == 1 {
					ukSingle[cols[0]] = true
				}
			}
		}
	}
	for i := range detail.Columns {
		if ukSingle[detail.Columns[i].Name] {
			detail.Columns[i].UniqueKey = true
		}
	}

	// Foreign keys via PRAGMA foreign_key_list.
	if fkRows, err := d.db.QueryContext(ctx, fmt.Sprintf("PRAGMA %s.foreign_key_list(%s)", qSchema, quoteSQLiteIdent(table))); err == nil {
		fkMap := map[int]*ForeignKeyMeta{}
		var fkOrder []int
		for fkRows.Next() {
			var id, seq int
			var refTable, fromCol, onUpdate, onDelete, match string
			var toCol sql.NullString
			if fkRows.Scan(&id, &seq, &refTable, &fromCol, &toCol, &onUpdate, &onDelete, &match) == nil {
				fk, ok := fkMap[id]
				if !ok {
					fk = &ForeignKeyMeta{
						ID:       id,
						RefTable: refTable,
						OnUpdate: onUpdate,
						OnDelete: onDelete,
					}
					fkMap[id] = fk
					fkOrder = append(fkOrder, id)
				}
				fk.Columns = append(fk.Columns, fromCol)
				fk.RefColumns = append(fk.RefColumns, toCol.String)
			}
		}
		fkRows.Close()
		sort.Ints(fkOrder)
		for _, id := range fkOrder {
			detail.ForeignKeys = append(detail.ForeignKeys, *fkMap[id])
		}
	}

	// Triggers attached to this table.
	if trRows, err := d.db.QueryContext(ctx,
		fmt.Sprintf("SELECT name, tbl_name, COALESCE(sql, '') FROM %s.sqlite_schema WHERE type = 'trigger' AND tbl_name = ? ORDER BY name ASC", qSchema),
		table,
	); err == nil {
		for trRows.Next() {
			var t TriggerMeta
			if trRows.Scan(&t.Name, &t.Table, &t.SQL) == nil {
				detail.Triggers = append(detail.Triggers, t)
			}
		}
		trRows.Close()
	}

	// Cheap page-count based row estimate using dbstat if table is regular and DB is already cached;
	// omit expensive COUNT(*) scans in DescribeTable so level-2 schema load stays sub-millisecond.
	return detail, nil
}

func (d *sqliteTargetDriver) AcquireConn(ctx context.Context, schema string) (*sql.Conn, int64, error) {
	conn, err := d.db.Conn(ctx)
	if err != nil {
		return nil, 0, err
	}
	bid := d.cancelSeq.Add(1)
	return conn, bid, nil
}

func (d *sqliteTargetDriver) RegisterCancel(backendID int64, cancel context.CancelFunc) {
	if backendID <= 0 || cancel == nil {
		return
	}
	d.cancelMu.Lock()
	d.cancels[backendID] = cancel
	d.cancelMu.Unlock()
}

func (d *sqliteTargetDriver) UnregisterCancel(backendID int64) {
	d.cancelMu.Lock()
	delete(d.cancels, backendID)
	d.cancelMu.Unlock()
}

func (d *sqliteTargetDriver) CancelQuery(_ context.Context, backendID int64) error {
	d.cancelMu.Lock()
	fn := d.cancels[backendID]
	d.cancelMu.Unlock()
	if fn != nil {
		fn()
	}
	return nil
}

func (d *sqliteTargetDriver) KillConnection(ctx context.Context, backendID int64) error {
	return d.CancelQuery(ctx, backendID)
}

func (d *sqliteTargetDriver) Close() error {
	var err error
	if d.db != nil {
		err = d.db.Close()
	}
	// Clean up tempDir strictly AFTER db.Close() so Windows releases all WAL/SHM handles.
	if d.tempDir != "" {
		_ = os.RemoveAll(d.tempDir)
	}
	return err
}

func quoteSQLiteIdent(ident string) string {
	return `"` + strings.ReplaceAll(ident, `"`, `""`) + `"`
}

// ComputeFileSHA256 returns the lowercase hex SHA-256 digest of filePath (used in tests and verification).
func ComputeFileSHA256(filePath string) (string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
