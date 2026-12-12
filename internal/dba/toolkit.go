package dba

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/haloka/TableFold/internal/audit"
	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/executor"
	"github.com/haloka/TableFold/internal/i18n"
	"github.com/haloka/TableFold/internal/jobs"
	"github.com/haloka/TableFold/internal/store"
)

// ObjectDetail enriches TableDetail with engine-specific properties, native DDL, and storage flags.
type ObjectDetail struct {
	driver.TableDetail
	Engine                  driver.Dialect           `json:"engine"`
	EngineMeta              map[string]string        `json:"engineMeta,omitempty"`
	CreateSQL               string                   `json:"createSql,omitempty"`
	SchemaFingerprint       string                   `json:"schemaFingerprint,omitempty"`
	InspectedAt             string                   `json:"inspectedAt,omitempty"`
	FromCache               bool                     `json:"fromCache,omitempty"`
	PartialCache            bool                     `json:"partialCache,omitempty"`
	PartitionCnt            int                      `json:"partitionCount,omitempty"`
	IndexStats              []InspectorIndexStat     `json:"indexStats,omitempty"`
	IndexCaveats            []string                 `json:"indexCaveats,omitempty"`
	Partitions              []InspectorPartitionNode `json:"partitions,omitempty"`
	CheckConstraints        []CheckConstraintItem    `json:"checkConstraints,omitempty"`
	RLSPolicies             []RLSPolicyItem          `json:"rlsPolicies,omitempty"`
	RLSEnabled              bool                     `json:"rlsEnabled,omitempty"`
	RLSForced               bool                     `json:"rlsForced,omitempty"`
	StorageSummary          map[string]string        `json:"storageSummary,omitempty"`
	PartitionIndexHelperSQL string                   `json:"partitionIndexHelperSql,omitempty"`
	Locale                  string                   `json:"locale,omitempty"`
}

// ObjectStalenessResult compares a cached object's structural fingerprint against the live remote database.
type ObjectStalenessResult struct {
	Schema            string `json:"schema"`
	Table             string `json:"table"`
	CachedFingerprint string `json:"cachedFingerprint"`
	RemoteFingerprint string `json:"remoteFingerprint"`
	Changed           bool   `json:"changed"`
	NotFound          bool   `json:"notFound,omitempty"`
	CheckedAt         string `json:"checkedAt"`
	DurationMs        int64  `json:"durationMs"`
}

// Setting represents one engine runtime/persistent parameter (PRAGMA / GUC / MySQL variable).
type Setting struct {
	Name           string  `json:"name"`
	Value          string  `json:"value"`
	SessionValue   *string `json:"sessionValue,omitempty"`
	SessionDiff    bool    `json:"sessionDiff,omitempty"`
	Unit           string `json:"unit,omitempty"`
	Scope          string `json:"scope"` // "connection" | "persistent" | "global" | pg context
	Source         string `json:"source,omitempty"`
	PendingRestart bool   `json:"pendingRestart,omitempty"`
	Mutable        bool   `json:"mutable"`
	NeedsVacuum    bool   `json:"needsVacuum,omitempty"`
	Description    string `json:"description,omitempty"`
}

// HealthCheckRequest selects database-wide integrity checks.
type HealthCheckRequest struct {
	ConnID string   `json:"connId"`
	Schema string   `json:"schema"`
	Checks []string `json:"checks,omitempty"` // SQLite: quick_check, integrity_check, foreign_key_check
}

// HealthCheckItem reports one diagnostic check result.
type HealthCheckItem struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	Status   string   `json:"status"` // "ok" | "warn" | "error"
	Summary  string   `json:"summary"`
	Messages []string `json:"messages,omitempty"`
}

// ForeignKeyViolation represents one orphan row flagged by SQLite PRAGMA foreign_key_check.
type ForeignKeyViolation struct {
	Table        string `json:"table"`
	RowID        *int64 `json:"rowId,omitempty"`
	WithoutRowID bool   `json:"withoutRowId,omitempty"`
	Parent       string `json:"parent"`
	FkID         int    `json:"fkId"`
	JumpSQL      string `json:"jumpSql"`
}

// HealthReport bundles check summaries and actionable row/object locators.
type HealthReport struct {
	ConnID       string                `json:"connId"`
	Schema       string                `json:"schema"`
	Engine       driver.Dialect        `json:"engine"`
	CheckedAt    string                `json:"checkedAt"`
	DurationMs   int64                 `json:"durationMs"`
	Items        []HealthCheckItem     `json:"items"`
	FKViolations []ForeignKeyViolation `json:"fkViolations,omitempty"`
}

func normalizeInspectorSchema(dialect driver.Dialect, path driver.CatalogPath) string {
	schema := path.Namespace
	if schema == "" {
		schema = path.Catalog
	}
	if dialect == driver.DialectSQLite && schema == "" {
		return "main"
	}
	if dialect == driver.DialectPostgres {
		return driver.PostgresNamespace(schema)
	}
	return schema
}

// CheckObjectStaleness computes a fast remote structural fingerprint and compares it with cachedFingerprint.
func CheckObjectStaleness(ctx context.Context, drv driver.DBDriver, path driver.CatalogPath, cachedFingerprint string) (*ObjectStalenessResult, error) {
	start := time.Now()
	schema := normalizeInspectorSchema(drv.Dialect(), path)
	remoteFP, exists, err := ComputeObjectFingerprint(ctx, drv, schema, path.Name)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	res := &ObjectStalenessResult{
		Schema:            schema,
		Table:             path.Name,
		CachedFingerprint: cachedFingerprint,
		RemoteFingerprint: remoteFP,
		CheckedAt:         now,
		DurationMs:        time.Since(start).Milliseconds(),
	}
	if !exists {
		res.Changed = true
		res.NotFound = true
		return res, nil
	}
	res.Changed = cachedFingerprint == "" || remoteFP != cachedFingerprint
	return res, nil
}

// InspectObject returns detailed schema metadata and native DDL for a table, view, or virtual table.
func InspectObject(ctx context.Context, drv driver.DBDriver, path driver.CatalogPath) (*ObjectDetail, error) {
	schema := normalizeInspectorSchema(drv.Dialect(), path)
	now := time.Now().UTC().Format(time.RFC3339)

	switch drv.Dialect() {
	case driver.DialectMySQL, driver.DialectMariaDB:
		var (
			det       *driver.TableDetail
			detErr    error
			createSQL string
			ddlErr    error
		)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			det, detErr = drv.DescribeTable(ctx, schema, path.Name)
		}()
		go func() {
			defer wg.Done()
			createSQL, _, ddlErr = showCreateMySQL(ctx, drv.RawDB(), schema, path.Name)
		}()
		wg.Wait()
		if detErr != nil {
			return nil, detErr
		}
		var ddl string
		var fp string
		if ddlErr == nil && createSQL != "" {
			ddl = ensureSemi(createSQL)
			fp = hashMySQLCreateSQL(createSQL)
			if det.DDL == "" {
				det.DDL = ddl
			}
		}
		out := &ObjectDetail{
			TableDetail:       *det,
			Engine:            drv.Dialect(),
			CreateSQL:         ddl,
			SchemaFingerprint: fp,
			InspectedAt:       now,
			EngineMeta:        map[string]string{},
		}
		enrichObjectDetail(ctx, drv, schema, path.Name, out)
		return out, nil

	case driver.DialectPostgres:
		det, err := drv.DescribeTable(ctx, schema, path.Name)
		if err != nil {
			return nil, err
		}
		out := &ObjectDetail{
			TableDetail: *det,
			Engine:      drv.Dialect(),
			InspectedAt: now,
			EngineMeta:  map[string]string{},
		}
		enrichObjectDetail(ctx, drv, schema, path.Name, out)
		return out, nil

	case driver.DialectSQLite:
		det, err := drv.DescribeTable(ctx, schema, path.Name)
		if err != nil {
			return nil, err
		}
		ddl := assembleSQLiteCreateSQL(det)
		if ddl == "" {
			if s, serr := ScriptObject(ctx, drv, path); serr == nil {
				ddl = s
			}
		}
		if ddl != "" && det.DDL == "" {
			det.DDL = ddl
		}
		fp, _, _ := computeSQLiteObjectFingerprint(ctx, drv.RawDB(), schema, path.Name)
		out := &ObjectDetail{
			TableDetail:       *det,
			Engine:            drv.Dialect(),
			CreateSQL:         ddl,
			SchemaFingerprint: fp,
			InspectedAt:       now,
			EngineMeta: map[string]string{
				"strict":       fmt.Sprintf("%t", det.Strict),
				"withoutRowId": fmt.Sprintf("%t", det.WithoutRowID),
			},
		}
		if det.VirtualModule != "" {
			out.EngineMeta["virtualModule"] = det.VirtualModule
		}
		enrichObjectDetail(ctx, drv, schema, path.Name, out)
		return out, nil

	default:
		det, err := drv.DescribeTable(ctx, schema, path.Name)
		if err != nil {
			return nil, err
		}
		ddl, ddlErr := ScriptObject(ctx, drv, path)
		if ddlErr == nil && ddl != "" && det.DDL == "" {
			det.DDL = ddl
		}
		out := &ObjectDetail{
			TableDetail: *det,
			Engine:      drv.Dialect(),
			CreateSQL:   ddl,
			InspectedAt: now,
			EngineMeta:  map[string]string{},
		}
		enrichObjectDetail(ctx, drv, schema, path.Name, out)
		return out, nil
	}
}

func assembleSQLiteCreateSQL(det *driver.TableDetail) string {
	var parts []string
	if strings.TrimSpace(det.DDL) != "" {
		parts = append(parts, ensureSemi(det.DDL))
	}
	idxCopy := make([]driver.IndexMeta, len(det.Indexes))
	copy(idxCopy, det.Indexes)
	sort.Slice(idxCopy, func(i, j int) bool { return idxCopy[i].Name < idxCopy[j].Name })
	for _, ix := range idxCopy {
		if strings.TrimSpace(ix.SQL) != "" {
			parts = append(parts, ensureSemi(ix.SQL))
		}
	}
	trCopy := make([]driver.TriggerMeta, len(det.Triggers))
	copy(trCopy, det.Triggers)
	sort.Slice(trCopy, func(i, j int) bool { return trCopy[i].Name < trCopy[j].Name })
	for _, tr := range trCopy {
		if strings.TrimSpace(tr.SQL) != "" {
			parts = append(parts, ensureSemi(tr.SQL))
		}
	}
	return strings.Join(parts, "\n\n")
}

// ScriptObject generates native DDL script for an object across MySQL, PostgreSQL, and SQLite.
func ScriptObject(ctx context.Context, drv driver.DBDriver, path driver.CatalogPath) (string, error) {
	schema := path.Namespace
	if schema == "" {
		schema = path.Catalog
	}
	db := drv.RawDB()

	switch drv.Dialect() {
	case driver.DialectSQLite:
		if schema == "" {
			schema = "main"
		}
		qSchema := quoteSQLiteIdent(schema)
		var mainSQL string
		err := db.QueryRowContext(ctx,
			fmt.Sprintf("SELECT COALESCE(sql, '') FROM %s.sqlite_schema WHERE name = ? AND type IN ('table','view') LIMIT 1", qSchema),
			path.Name,
		).Scan(&mainSQL)
		if err != nil && err != sql.ErrNoRows {
			return "", err
		}
		var parts []string
		if mainSQL != "" {
			parts = append(parts, ensureSemi(mainSQL))
		}
		rows, err := db.QueryContext(ctx,
			fmt.Sprintf("SELECT COALESCE(sql, '') FROM %s.sqlite_schema WHERE tbl_name = ? AND type IN ('index', 'trigger') AND sql IS NOT NULL ORDER BY type ASC, name ASC", qSchema),
			path.Name,
		)
		if err == nil {
			for rows.Next() {
				var s string
				if rows.Scan(&s) == nil && strings.TrimSpace(s) != "" {
					parts = append(parts, ensureSemi(s))
				}
			}
			rows.Close()
		}
		return strings.Join(parts, "\n\n"), nil

	case driver.DialectMySQL, driver.DialectMariaDB:
		createSQL, exists, err := showCreateMySQL(ctx, db, schema, path.Name)
		if err != nil {
			return "", err
		}
		if !exists {
			return "", fmt.Errorf("object %s.%s does not exist", schema, path.Name)
		}
		return ensureSemi(createSQL), nil

	case driver.DialectPostgres:
		schema = driver.PostgresNamespace(schema)
		det, err := drv.DescribeTable(ctx, schema, path.Name)
		if err != nil {
			return "", err
		}
		return synthesizePGDDLFull(ctx, drv, schema, path.Name, det), nil

	case driver.DialectMongoDB:
		return scriptMongoObject(ctx, drv, path)

	case driver.DialectRedis:
		return scriptRedisObject(ctx, drv, path)

	default:
		return "", driver.ErrNotSupported{
			Feature: driver.FeatInspectorDDL,
			Reason:  i18n.T(ctx, "dba.tk_ddl_unsupported", drv.Dialect()),
			Locale:  i18n.FromContext(ctx),
		}
	}
}

func synthesizePGDDL(det *driver.TableDetail) string {
	var b strings.Builder
	q := func(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }
	fmt.Fprintf(&b, "CREATE TABLE %s.%s (\n", q(det.Schema), q(det.Table))
	for i, c := range det.Columns {
		fmt.Fprintf(&b, "  %s %s", q(c.Name), c.Type)
		if !c.Nullable {
			b.WriteString(" NOT NULL")
		}
		if c.DefaultVal != "" {
			b.WriteString(" DEFAULT " + c.DefaultVal)
		}
		if i < len(det.Columns)-1 || len(det.PrimaryKeys) > 0 {
			b.WriteString(",")
		}
		b.WriteByte('\n')
	}
	if len(det.PrimaryKeys) > 0 {
		pks := make([]string, len(det.PrimaryKeys))
		for i, k := range det.PrimaryKeys {
			pks[i] = q(k)
		}
		fmt.Fprintf(&b, "  PRIMARY KEY (%s)\n", strings.Join(pks, ", "))
	}
	b.WriteString(");")
	return b.String()
}

// ListSettings lists inspectable parameters / PRAGMAs for the active connection.
func ListSettings(ctx context.Context, drv driver.DBDriver, filter string) ([]Setting, error) {
	needle := strings.ToLower(strings.TrimSpace(filter))
	db := drv.RawDB()

	switch drv.Dialect() {
	case driver.DialectSQLite:
		out := make([]Setting, 0, len(sqlitePragmaCatalog))
		for _, spec := range sqlitePragmaCatalog {
			desc := i18n.T(ctx, spec.DescKey)
			if needle != "" && !strings.Contains(strings.ToLower(spec.Name), needle) && !strings.Contains(strings.ToLower(desc), needle) {
				continue
			}
			var val string
			row := db.QueryRowContext(ctx, fmt.Sprintf("PRAGMA %s", spec.Name))
			var raw sql.NullString
			if err := row.Scan(&raw); err == nil && raw.Valid {
				val = raw.String
			}
			out = append(out, Setting{
				Name:        spec.Name,
				Value:       val,
				Scope:       spec.Scope,
				Mutable:     spec.Mutable && !drv.Profile().ReadOnly,
				NeedsVacuum: spec.NeedsVacuum,
				Description: desc,
			})
		}
		return out, nil

	case driver.DialectMySQL, driver.DialectMariaDB:
		sessMap := map[string]string{}
		if sRows, sErr := db.QueryContext(ctx, "SHOW SESSION VARIABLES"); sErr == nil {
			for sRows.Next() {
				var sn, sv string
				if scanErr := sRows.Scan(&sn, &sv); scanErr == nil {
					sessMap[sn] = sv
				}
			}
			_ = sRows.Close()
		}
		rows, err := db.QueryContext(ctx, "SHOW GLOBAL VARIABLES")
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := make([]Setting, 0, 64)
		for rows.Next() {
			var n, v string
			if err := rows.Scan(&n, &v); err != nil {
				return nil, err
			}
			if needle != "" && !strings.Contains(strings.ToLower(n), needle) {
				continue
			}
			item := Setting{Name: n, Value: v, Scope: "global", Mutable: false}
			if sv, ok := sessMap[n]; ok {
				svCopy := sv
				item.SessionValue = &svCopy
				item.SessionDiff = sv != v
			}
			out = append(out, item)
			if len(out) >= 1200 {
				break
			}
		}
		return out, rows.Err()

	case driver.DialectPostgres:
		rows, err := db.QueryContext(ctx, `
			SELECT
				name,
				COALESCE(setting, ''),
				COALESCE(unit, ''),
				COALESCE(context, ''),
				COALESCE(source, ''),
				COALESCE(pending_restart, false),
				COALESCE(short_desc, '')
			FROM pg_catalog.pg_settings
			ORDER BY name ASC
		`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := make([]Setting, 0, 64)
		for rows.Next() {
			var n, v, unit, ctxName, src, desc string
			var pendingRestart bool
			if err := rows.Scan(&n, &v, &unit, &ctxName, &src, &pendingRestart, &desc); err != nil {
				return nil, err
			}
			if needle != "" && !strings.Contains(strings.ToLower(n), needle) && !strings.Contains(strings.ToLower(desc), needle) {
				continue
			}
			out = append(out, Setting{
				Name:           n,
				Value:          v,
				Unit:           unit,
				Scope:          ctxName,
				Source:         src,
				PendingRestart: pendingRestart,
				Mutable:        false,
				Description:    desc,
			})
			if len(out) >= 1200 {
				break
			}
		}
		return out, rows.Err()

	case driver.DialectMongoDB:
		return listMongoSettings(ctx, drv, filter)

	case driver.DialectRedis:
		return listRedisSettings(ctx, drv, filter)

	default:
		return nil, driver.ErrNotSupported{Feature: driver.FeatInternalsSettings, Reason: i18n.T(ctx, "dba.tk_settings_unknown"), Locale: i18n.FromContext(ctx)}
	}
}

// RunHealthCheck executes engine-appropriate health checks inside a cancellable job.
func RunHealthCheck(ctx context.Context, drv driver.DBDriver, schema string, checks []string, rep *jobs.Reporter) (*HealthReport, error) {
	switch drv.Dialect() {
	case driver.DialectSQLite:
		return runSQLiteHealthCheck(ctx, drv, schema, checks, rep)
	case driver.DialectMySQL, driver.DialectMariaDB:
		return runMySQLHealthCheck(ctx, drv, schema, rep)
	case driver.DialectPostgres:
		return runPostgresHealthCheck(ctx, drv, schema, rep)
	case driver.DialectMongoDB:
		return runMongoHealthCheck(ctx, drv, schema, rep)
	case driver.DialectRedis:
		return runRedisHealthCheck(ctx, drv, schema, rep)
	default:
		return nil, driver.ErrNotSupported{Feature: driver.FeatHealthChecks, Reason: i18n.T(ctx, "dba.tk_health_unsupported"), Locale: i18n.FromContext(ctx)}
	}
}

func runMySQLHealthCheck(ctx context.Context, drv driver.DBDriver, schema string, rep *jobs.Reporter) (*HealthReport, error) {
	start := time.Now()
	if rep != nil {
		rep.Log(i18n.T(ctx, "dba.tk_mysql_health_start"))
	}
	db := drv.RawDB()
	items := make([]HealthCheckItem, 0, 4)

	var noPK []string
	rows, err := db.QueryContext(ctx, `
		SELECT t.TABLE_NAME
		FROM information_schema.TABLES t
		LEFT JOIN information_schema.TABLE_CONSTRAINTS c
		  ON c.TABLE_SCHEMA = t.TABLE_SCHEMA AND c.TABLE_NAME = t.TABLE_NAME AND c.CONSTRAINT_TYPE = 'PRIMARY KEY'
		WHERE t.TABLE_SCHEMA = ? AND t.TABLE_TYPE = 'BASE TABLE' AND c.CONSTRAINT_NAME IS NULL
		ORDER BY t.TABLE_NAME ASC
		LIMIT 100
	`, schema)
	if err == nil {
		for rows.Next() {
			var n string
			if rows.Scan(&n) == nil {
				noPK = append(noPK, n)
			}
		}
		rows.Close()
	}
	if len(noPK) > 0 {
		items = append(items, HealthCheckItem{
			ID:       "mysql.no_pk",
			Title:    i18n.T(ctx, "dba.tk_no_pk_title"),
			Status:   "warn",
			Summary:  i18n.T(ctx, "dba.tk_mysql_no_pk_warn", len(noPK)),
			Messages: noPK,
		})
	} else {
		items = append(items, HealthCheckItem{ID: "mysql.no_pk", Title: i18n.T(ctx, "dba.tk_no_pk_title"), Status: "ok", Summary: i18n.T(ctx, "dba.tk_mysql_no_pk_ok")})
	}

	var collCount int
	_ = db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT TABLE_COLLATION) FROM information_schema.TABLES WHERE TABLE_SCHEMA = ? AND TABLE_TYPE = 'BASE TABLE'`, schema).Scan(&collCount)
	if collCount > 1 {
		items = append(items, HealthCheckItem{
			ID:      "mysql.collations",
			Title:   i18n.T(ctx, "dba.tk_mysql_coll_title"),
			Status:  "warn",
			Summary: i18n.T(ctx, "dba.tk_mysql_coll_warn", collCount),
		})
	} else {
		items = append(items, HealthCheckItem{ID: "mysql.collations", Title: i18n.T(ctx, "dba.tk_mysql_coll_title"), Status: "ok", Summary: i18n.T(ctx, "dba.tk_mysql_coll_ok")})
	}

	return &HealthReport{
		ConnID:     drv.Profile().ID,
		Schema:     schema,
		Engine:     drv.Dialect(),
		CheckedAt:  time.Now().UTC().Format(time.RFC3339),
		DurationMs: time.Since(start).Milliseconds(),
		Items:      items,
	}, nil
}

func runPostgresHealthCheck(ctx context.Context, drv driver.DBDriver, schema string, rep *jobs.Reporter) (*HealthReport, error) {
	start := time.Now()
	schema = driver.PostgresNamespace(schema)
	if rep != nil {
		rep.Log(i18n.T(ctx, "dba.tk_pg_health_start"))
	}
	db := drv.RawDB()
	items := make([]HealthCheckItem, 0, 4)

	var invalidIdx []string
	rows, err := db.QueryContext(ctx, `
		SELECT c.relname
		FROM pg_catalog.pg_index ix
		JOIN pg_catalog.pg_class c ON c.oid = ix.indexrelid
		JOIN pg_catalog.pg_class t ON t.oid = ix.indrelid
		JOIN pg_catalog.pg_namespace n ON n.oid = t.relnamespace
		WHERE n.nspname = $1 AND NOT ix.indisvalid
	`, schema)
	if err == nil {
		for rows.Next() {
			var n string
			if rows.Scan(&n) == nil {
				invalidIdx = append(invalidIdx, n)
			}
		}
		rows.Close()
	}
	if len(invalidIdx) > 0 {
		items = append(items, HealthCheckItem{
			ID:       "pg.invalid_idx",
			Title:    i18n.T(ctx, "dba.tk_pg_invalid_idx_title_err"),
			Status:   "error",
			Summary:  i18n.T(ctx, "dba.tk_pg_invalid_idx_err", len(invalidIdx)),
			Messages: invalidIdx,
		})
	} else {
		items = append(items, HealthCheckItem{ID: "pg.invalid_idx", Title: i18n.T(ctx, "dba.tk_pg_invalid_idx_title"), Status: "ok", Summary: i18n.T(ctx, "dba.tk_pg_invalid_idx_ok")})
	}

	var noPK []string
	pkRows, err := db.QueryContext(ctx, `
		SELECT c.relname
		FROM pg_catalog.pg_class c
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1 AND c.relkind IN ('r', 'p')
		  AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_index ix WHERE ix.indrelid = c.oid AND ix.indisprimary)
		ORDER BY c.relname ASC LIMIT 100
	`, schema)
	if err == nil {
		for pkRows.Next() {
			var n string
			if pkRows.Scan(&n) == nil {
				noPK = append(noPK, n)
			}
		}
		pkRows.Close()
	}
	if len(noPK) > 0 {
		items = append(items, HealthCheckItem{
			ID:       "pg.no_pk",
			Title:    i18n.T(ctx, "dba.tk_no_pk_title"),
			Status:   "warn",
			Summary:  i18n.T(ctx, "dba.tk_pg_no_pk_warn", len(noPK)),
			Messages: noPK,
		})
	} else {
		items = append(items, HealthCheckItem{ID: "pg.no_pk", Title: i18n.T(ctx, "dba.tk_no_pk_title"), Status: "ok", Summary: i18n.T(ctx, "dba.tk_pg_no_pk_ok")})
	}

	return &HealthReport{
		ConnID:     drv.Profile().ID,
		Schema:     schema,
		Engine:     drv.Dialect(),
		CheckedAt:  time.Now().UTC().Format(time.RFC3339),
		DurationMs: time.Since(start).Milliseconds(),
		Items:      items,
	}, nil
}

// ApplyPlan executes a validated ChangePlan inside a cancellable job and logs to audit_log.
func ApplyPlan(
	ctx context.Context,
	st *store.Store,
	drv driver.DBDriver,
	plan *ChangePlan,
	confirmText string,
	clientAddr string,
	rep *jobs.Reporter,
) (any, error) {
	start := time.Now()
	profile := drv.Profile()
	if profile.ReadOnly && plan.Risk != RiskRead {
		audit.Record(ctx, st, audit.Entry{
			ClientAddr: clientAddr,
			ConnID:     profile.ID,
			Env:        string(profile.Env),
			Action:     "applyPlan:" + plan.Kind,
			Risk:       string(plan.Risk),
			Statement:  plan.CombinedScript,
			Result:     "rejected",
			Error:      i18n.T(ctx, "dba.tk_ro_plan_rejected"),
		})
		return nil, fmt.Errorf("%w: %s", executor.ErrReadOnly, i18n.T(ctx, "dba.tk_ro_plan_blocked"))
	}

	if err := ValidateConfirmationWithLocale(plan, profile, confirmText, i18n.FromContext(ctx)); err != nil {
		audit.Record(ctx, st, audit.Entry{
			ClientAddr: clientAddr,
			ConnID:     profile.ID,
			Env:        string(profile.Env),
			Action:     "applyPlan:" + plan.Kind,
			Risk:       string(plan.Risk),
			Statement:  plan.CombinedScript,
			Result:     "rejected",
			Error:      err.Error(),
		})
		return nil, err
	}

	var res any
	var execErr error
	if plan.Engine == driver.DialectSQLite {
		res, execErr = applySQLitePlan(ctx, drv, plan, rep)
	} else if plan.Engine == driver.DialectMongoDB {
		res, execErr = applyMongoPlan(ctx, drv, plan, rep)
	} else if plan.Engine == driver.DialectRedis {
		res, execErr = applyRedisPlan(ctx, drv, plan, rep)
	} else {
		res, execErr = applyGenericSQLPlan(ctx, drv, plan, rep)
	}

	resultTag := "ok"
	errMsg := ""
	if execErr != nil {
		if ctx.Err() != nil {
			resultTag = "cancelled"
		} else {
			resultTag = "error"
		}
		errMsg = execErr.Error()
	}

	audit.Record(ctx, st, audit.Entry{
		ClientAddr: clientAddr,
		ConnID:     profile.ID,
		Env:        string(profile.Env),
		Action:     "applyPlan:" + plan.Kind,
		Risk:       string(plan.Risk),
		Statement:  plan.CombinedScript,
		Result:     resultTag,
		Error:      errMsg,
		DurationMs: time.Since(start).Milliseconds(),
	})

	return res, execErr
}

func applyGenericSQLPlan(ctx context.Context, drv driver.DBDriver, plan *ChangePlan, rep *jobs.Reporter) (any, error) {
	conn, _, err := drv.AcquireConn(ctx, plan.Schema)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	total := int64(len(plan.Steps))
	for idx, step := range plan.Steps {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if rep != nil {
			rep.Log(i18n.T(ctx, "dba.tk_exec_step", idx+1, len(plan.Steps), step.Title))
			rep.SetProgress(float64(idx+1)/float64(max(1, int(total))), int64(idx+1), total)
		}
		s := strings.TrimSpace(step.RawStatement)
		if s == "" {
			s = strings.TrimSpace(step.Statement)
		}
		clean := strings.TrimSpace(stripLeadingSQLComments(s))
		if clean == "" {
			continue
		}
		if _, err := conn.ExecContext(ctx, clean); err != nil {
			return nil, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.tk_step_failed", step.Index, step.Title), err)
		}
	}
	return map[string]any{"appliedSteps": len(plan.Steps)}, nil
}

func stripLeadingSQLComments(s string) string {
	cur := strings.TrimSpace(s)
	for cur != "" {
		if strings.HasPrefix(cur, "--") || strings.HasPrefix(cur, "#") {
			if nl := strings.IndexByte(cur, '\n'); nl >= 0 {
				cur = strings.TrimSpace(cur[nl+1:])
				continue
			}
			return ""
		}
		if strings.HasPrefix(cur, "/*") {
			if end := strings.Index(cur[2:], "*/"); end >= 0 {
				cur = strings.TrimSpace(cur[2+end+2:])
				continue
			}
			return ""
		}
		break
	}
	return cur
}

func quoteSQLiteIdent(ident string) string {
	return `"` + strings.ReplaceAll(ident, `"`, `""`) + `"`
}

func ensureSemi(s string) string {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" || strings.HasSuffix(trimmed, ";") {
		return trimmed
	}
	return trimmed + ";"
}
