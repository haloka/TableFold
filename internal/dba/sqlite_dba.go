package dba

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/haloka/TableFold/internal/audit"
	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/executor"
	"github.com/haloka/TableFold/internal/i18n"
	"github.com/haloka/TableFold/internal/jobs"
	"github.com/haloka/TableFold/internal/store"
	"modernc.org/sqlite"
)

type sqlitePragmaSpec struct {
	Name        string
	Scope       string
	Mutable     bool
	NeedsVacuum bool
	DescKey     string
	AllowedVals []string
}

var sqlitePragmaCatalog = []sqlitePragmaSpec{
	{Name: "journal_mode", Scope: "persistent", Mutable: true, DescKey: "dba.sqlite_pragma_journal_mode", AllowedVals: []string{"DELETE", "TRUNCATE", "PERSIST", "MEMORY", "WAL", "OFF"}},
	{Name: "synchronous", Scope: "connection", Mutable: true, DescKey: "dba.sqlite_pragma_synchronous", AllowedVals: []string{"OFF", "NORMAL", "FULL", "EXTRA", "0", "1", "2", "3"}},
	{Name: "foreign_keys", Scope: "connection", Mutable: true, DescKey: "dba.sqlite_pragma_foreign_keys", AllowedVals: []string{"ON", "OFF", "1", "0", "true", "false"}},
	{Name: "busy_timeout", Scope: "connection", Mutable: true, DescKey: "dba.sqlite_pragma_busy_timeout"},
	{Name: "cache_size", Scope: "connection", Mutable: true, DescKey: "dba.sqlite_pragma_cache_size"},
	{Name: "mmap_size", Scope: "connection", Mutable: true, DescKey: "dba.sqlite_pragma_mmap_size"},
	{Name: "temp_store", Scope: "connection", Mutable: true, DescKey: "dba.sqlite_pragma_temp_store", AllowedVals: []string{"DEFAULT", "FILE", "MEMORY", "0", "1", "2"}},
	{Name: "wal_autocheckpoint", Scope: "connection", Mutable: true, DescKey: "dba.sqlite_pragma_wal_autocheckpoint"},
	{Name: "page_size", Scope: "persistent", Mutable: true, NeedsVacuum: true, DescKey: "dba.sqlite_pragma_page_size"},
	{Name: "auto_vacuum", Scope: "persistent", Mutable: true, NeedsVacuum: true, DescKey: "dba.sqlite_pragma_auto_vacuum", AllowedVals: []string{"NONE", "FULL", "INCREMENTAL", "0", "1", "2"}},
	{Name: "user_version", Scope: "persistent", Mutable: true, DescKey: "dba.sqlite_pragma_user_version"},
	{Name: "application_id", Scope: "persistent", Mutable: true, DescKey: "dba.sqlite_pragma_application_id"},
	{Name: "page_count", Scope: "readonly", Mutable: false, DescKey: "dba.sqlite_pragma_page_count"},
	{Name: "freelist_count", Scope: "readonly", Mutable: false, DescKey: "dba.sqlite_pragma_freelist_count"},
	{Name: "encoding", Scope: "readonly", Mutable: false, DescKey: "dba.sqlite_pragma_encoding"},
}

// SQLiteFileReport summarizes on-disk database / WAL / SHM sizes and page header flags.
type SQLiteFileReport struct {
	ConnID         string `json:"connId"`
	Schema         string `json:"schema"`
	FilePath       string `json:"filePath"`
	OpenMode       string `json:"openMode"`
	EffectiveMode  string `json:"effectiveMode"`
	MainBytes      int64  `json:"mainBytes"`
	WalBytes       int64  `json:"walBytes"`
	ShmBytes       int64  `json:"shmBytes"`
	PageSize       int64  `json:"pageSize"`
	PageCount      int64  `json:"pageCount"`
	FreelistCount  int64  `json:"freelistCount"`
	LogicalBytes   int64  `json:"logicalBytes"`
	FreeBytes      int64  `json:"freeBytes"`
	FreeRatio      float64 `json:"freeRatio"`
	JournalMode    string `json:"journalMode"`
	AutoVacuum     int    `json:"autoVacuum"`
	UserVersion    int64  `json:"userVersion"`
	ApplicationID  int64  `json:"applicationId"`
	HasUnmergedWAL bool   `json:"hasUnmergedWal"`
	WalWarning     string `json:"walWarning,omitempty"`
}

// SQLiteCheckpointResult preserves the exact 3 integers returned by PRAGMA wal_checkpoint.
type SQLiteCheckpointResult struct {
	Mode         string `json:"mode"`
	Busy         int    `json:"busy"`
	Log          int    `json:"log"`
	Checkpointed int    `json:"checkpointed"`
	DurationMs   int64  `json:"durationMs"`
}

// DbstatRow summarizes B-Tree page distribution per table/index object.
type DbstatRow struct {
	Name          string  `json:"name"`
	ObjType       string  `json:"objType"` // "table" | "index"
	TableName     string  `json:"tableName,omitempty"`
	TotalPages    int64   `json:"totalPages"`
	LeafPages     int64   `json:"leafPages"`
	InteriorPages int64   `json:"interiorPages"`
	OverflowPages int64   `json:"overflowPages"`
	TotalBytes    int64   `json:"totalBytes"`
	PayloadBytes  int64   `json:"payloadBytes"`
	UnusedBytes   int64   `json:"unusedBytes"`
	FillRatio     float64 `json:"fillRatio"`
	OverflowRatio float64 `json:"overflowRatio"`
	HighOverflow  bool    `json:"highOverflow"`
}

// AffinityColumnReport holds typeof() runtime storage class counts for one SQLite table column.
type AffinityColumnReport struct {
	Column         string           `json:"column"`
	DeclaredType   string           `json:"declaredType"`
	Affinity       string           `json:"affinity"`
	Counts         map[string]int64 `json:"counts"` // integer/real/text/blob/null
	TotalScanned   int64            `json:"totalScanned"`
	DriftCount     int64            `json:"driftCount"`
	LocateDriftSQL string           `json:"locateDriftSql,omitempty"`
}

// AffinityScanResult bundles storage-class distribution across a SQLite table.
type AffinityScanResult struct {
	Schema     string                 `json:"schema"`
	Table      string                 `json:"table"`
	Mode       string                 `json:"mode"` // "sample" | "full"
	Columns    []AffinityColumnReport `json:"columns"`
	DurationMs int64                  `json:"durationMs"`
}

// RebuildColumnSpec defines a target column inside SQLite's 12-Step Safe Rebuild wizard.
type RebuildColumnSpec struct {
	Name         string `json:"name"`
	SourceColumn string `json:"sourceColumn,omitempty"`
	Type         string `json:"type"`
	NotNull      bool   `json:"notNull"`
	DefaultExpr  string `json:"defaultExpr,omitempty"`
	PrimaryKey   int    `json:"primaryKey,omitempty"` // 0 = no, 1..N = composite ordinal
	Unique       bool   `json:"unique,omitempty"`
	CheckExpr    string `json:"checkExpr,omitempty"`
	CastMode     string `json:"castMode,omitempty"` // "" | "cast" | "null_on_fail"
}

// RebuildRequest specifies target table schema edits for 12-Step Safe Rebuild.
type RebuildRequest struct {
	Schema       string                  `json:"schema"`
	Table        string                  `json:"table"`
	Columns      []RebuildColumnSpec     `json:"columns"`
	ForeignKeys  []driver.ForeignKeyMeta `json:"foreignKeys,omitempty"`
	Strict       bool                    `json:"strict"`
	WithoutRowID bool                    `json:"withoutRowId"`
}

// SQLiteFileStatus returns main/-wal/-shm file sizes and PRAGMA page metadata.
func SQLiteFileStatus(ctx context.Context, drv driver.DBDriver, schema string) (*SQLiteFileReport, error) {
	if drv.Dialect() != driver.DialectSQLite {
		return nil, driver.ErrNotSupported{Feature: driver.FeatStorageDbstat, Reason: i18n.T(ctx, "dba.sqlite_only_file_wal"), Locale: i18n.FromContext(ctx)}
	}
	if schema == "" {
		schema = "main"
	}
	db := drv.RawDB()
	qSchema := quoteSQLiteIdent(schema)

	var filePath string
	rows, err := db.QueryContext(ctx, "PRAGMA database_list")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var seq int
		var name string
		var fp sql.NullString
		if rows.Scan(&seq, &name, &fp) == nil && name == schema {
			filePath = fp.String
		}
	}
	_ = rows.Close()

	walInfo := driver.InspectSQLiteWAL(filePath)
	cfg := drv.Profile().NormalizedSQLiteConfig()

	var rep SQLiteFileReport
	rep.ConnID = drv.Profile().ID
	rep.Schema = schema
	rep.FilePath = filePath
	rep.OpenMode = cfg.Mode
	rep.EffectiveMode = cfg.Mode
	if fpProvider, ok := drv.(interface {
		EffectiveFilePath() string
		EffectiveMode() string
	}); ok {
		if fp := fpProvider.EffectiveFilePath(); fp != "" {
			rep.EffectiveMode = fpProvider.EffectiveMode()
		}
	}
	rep.MainBytes = walInfo.MainBytes
	rep.WalBytes = walInfo.WalBytes
	rep.ShmBytes = walInfo.ShmBytes
	rep.HasUnmergedWAL = walInfo.HasUnmergedWAL

	_ = db.QueryRowContext(ctx, fmt.Sprintf("PRAGMA %s.page_size", qSchema)).Scan(&rep.PageSize)
	_ = db.QueryRowContext(ctx, fmt.Sprintf("PRAGMA %s.page_count", qSchema)).Scan(&rep.PageCount)
	_ = db.QueryRowContext(ctx, fmt.Sprintf("PRAGMA %s.freelist_count", qSchema)).Scan(&rep.FreelistCount)
	_ = db.QueryRowContext(ctx, fmt.Sprintf("PRAGMA %s.journal_mode", qSchema)).Scan(&rep.JournalMode)
	_ = db.QueryRowContext(ctx, fmt.Sprintf("PRAGMA %s.auto_vacuum", qSchema)).Scan(&rep.AutoVacuum)
	_ = db.QueryRowContext(ctx, fmt.Sprintf("PRAGMA %s.user_version", qSchema)).Scan(&rep.UserVersion)
	_ = db.QueryRowContext(ctx, fmt.Sprintf("PRAGMA %s.application_id", qSchema)).Scan(&rep.ApplicationID)

	rep.LogicalBytes = rep.PageSize * rep.PageCount
	rep.FreeBytes = rep.PageSize * rep.FreelistCount
	if rep.LogicalBytes > 0 {
		rep.FreeRatio = float64(rep.FreeBytes) / float64(rep.LogicalBytes)
	}
	if rep.HasUnmergedWAL && rep.EffectiveMode == "immutable" {
		rep.WalWarning = i18n.T(ctx, "dba.sqlite_wal_immutable_warn", rep.WalBytes)
	}
	return &rep, nil
}

// SQLiteCheckpoint runs PRAGMA wal_checkpoint(MODE) and records an audit entry.
func SQLiteCheckpoint(ctx context.Context, st *store.Store, drv driver.DBDriver, schema, mode, clientAddr string) (*SQLiteCheckpointResult, error) {
	if drv.Dialect() != driver.DialectSQLite {
		return nil, driver.ErrNotSupported{Feature: driver.FeatStorageDbstat, Reason: i18n.T(ctx, "dba.sqlite_only_checkpoint"), Locale: i18n.FromContext(ctx)}
	}
	if drv.Profile().ReadOnly {
		return nil, fmt.Errorf("%w: %s", executor.ErrReadOnly, i18n.T(ctx, "dba.sqlite_ro_checkpoint"))
	}
	if schema == "" {
		schema = "main"
	}
	upper := strings.ToUpper(strings.TrimSpace(mode))
	switch upper {
	case "PASSIVE", "FULL", "RESTART", "TRUNCATE":
	default:
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.sqlite_bad_checkpoint_mode", mode))
	}

	start := time.Now()
	stmt := fmt.Sprintf("PRAGMA %s.wal_checkpoint(%s)", quoteSQLiteIdent(schema), upper)
	var out SQLiteCheckpointResult
	out.Mode = upper
	err := drv.RawDB().QueryRowContext(ctx, stmt).Scan(&out.Busy, &out.Log, &out.Checkpointed)
	out.DurationMs = time.Since(start).Milliseconds()

	risk := RiskLow
	if upper != "PASSIVE" {
		risk = RiskHigh
	}
	errMsg := ""
	resTag := "ok"
	if err != nil {
		resTag = "error"
		errMsg = err.Error()
	}
	audit.Record(context.Background(), st, audit.Entry{
		ClientAddr: clientAddr,
		ConnID:     drv.Profile().ID,
		Env:        string(drv.Profile().Env),
		Action:     "checkpoint",
		Risk:       string(risk),
		Statement:  stmt + ";",
		Result:     resTag,
		Error:      errMsg,
		DurationMs: out.DurationMs,
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// SQLiteVacuumInto creates a hot online backup via VACUUM INTO and verifies the result with PRAGMA quick_check.
func SQLiteVacuumInto(
	ctx context.Context,
	st *store.Store,
	drv driver.DBDriver,
	schema, destPath, allowedRoot, clientAddr string,
	rep *jobs.Reporter,
) (map[string]any, error) {
	if drv.Dialect() != driver.DialectSQLite {
		return nil, driver.ErrNotSupported{Feature: driver.FeatBackupOnlineCopy, Reason: i18n.T(ctx, "dba.sqlite_only_vacuum_into"), Locale: i18n.FromContext(ctx)}
	}
	if schema == "" {
		schema = "main"
	}
	absDest, err := driver.ValidateSQLitePathWithLocale(destPath, allowedRoot, i18n.FromContext(ctx))
	if err != nil {
		return nil, err
	}
	if absDest == ":memory:" {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.sqlite_vacuum_no_mem"))
	}
	if _, statErr := os.Stat(absDest); statErr == nil {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.sqlite_vacuum_dest_exists", absDest))
	}

	start := time.Now()
	if rep != nil {
		rep.Log(i18n.T(ctx, "dba.sqlite_vacuum_start", absDest))
	}
	escapedDest := strings.ReplaceAll(absDest, "'", "''")
	stmt := fmt.Sprintf("VACUUM %s INTO '%s'", quoteSQLiteIdent(schema), escapedDest)
	if _, err := drv.RawDB().ExecContext(ctx, stmt); err != nil {
		audit.Record(context.Background(), st, audit.Entry{
			ClientAddr: clientAddr,
			ConnID:     drv.Profile().ID,
			Env:        string(drv.Profile().Env),
			Action:     "vacuum_into",
			Risk:       string(RiskLow),
			Statement:  stmt + ";",
			Result:     "error",
			Error:      err.Error(),
			DurationMs: time.Since(start).Milliseconds(),
		})
		return nil, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.sqlite_vacuum_failed"), err)
	}

	if rep != nil {
		rep.Log(i18n.T(ctx, "dba.sqlite_vacuum_verify"))
	}
	conn, err := sqlite.NewConnector(driver.BuildSQLiteURI(absDest, "ro"))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.sqlite_vacuum_open_err"), err)
	}
	chkDB := sql.OpenDB(conn)
	var qcRows []string
	r, qerr := chkDB.QueryContext(ctx, "PRAGMA quick_check(10)")
	if qerr == nil {
		for r.Next() {
			var line string
			if r.Scan(&line) == nil {
				qcRows = append(qcRows, line)
			}
		}
		_ = r.Close()
	}
	_ = chkDB.Close()
	if qerr != nil {
		return nil, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.sqlite_vacuum_qc_err"), qerr)
	}
	if len(qcRows) != 1 || qcRows[0] != "ok" {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.sqlite_vacuum_qc_bad", qcRows))
	}
	var bytes int64
	if stInfo, err := os.Stat(absDest); err == nil {
		bytes = stInfo.Size()
	}
	elapsed := time.Since(start).Milliseconds()
	if rep != nil {
		rep.Log(i18n.T(ctx, "dba.sqlite_vacuum_ok", bytes, elapsed))
	}
	audit.Record(context.Background(), st, audit.Entry{
		ClientAddr: clientAddr,
		ConnID:     drv.Profile().ID,
		Env:        string(drv.Profile().Env),
		Action:     "vacuum_into",
		Risk:       string(RiskLow),
		Statement:  stmt + ";",
		Result:     "ok",
		DurationMs: elapsed,
	})
	return map[string]any{
		"destPath":   absDest,
		"bytes":      bytes,
		"quickCheck": "ok",
		"durationMs": elapsed,
	}, nil
}

// RunSQLiteDbstat scans the dbstat virtual table grouped by object & page type.
func RunSQLiteDbstat(ctx context.Context, drv driver.DBDriver, schema string, rep *jobs.Reporter) ([]DbstatRow, error) {
	if drv.Dialect() != driver.DialectSQLite {
		return nil, driver.ErrNotSupported{Feature: driver.FeatStorageDbstat, Reason: i18n.T(ctx, "dba.sqlite_only_dbstat"), Locale: i18n.FromContext(ctx)}
	}
	if schema == "" {
		schema = "main"
	}
	if rep != nil {
		rep.Log(i18n.T(ctx, "dba.sqlite_dbstat_scan", schema))
	}
	db := drv.RawDB()
	qSchema := quoteSQLiteIdent(schema)

	idxOwner := map[string]string{}
	if sr, err := db.QueryContext(ctx, fmt.Sprintf("SELECT name, tbl_name FROM %s.sqlite_schema WHERE type = 'index'", qSchema)); err == nil {
		for sr.Next() {
			var iname, tname string
			if sr.Scan(&iname, &tname) == nil {
				idxOwner[iname] = tname
			}
		}
		_ = sr.Close()
	}

	rows, err := db.QueryContext(ctx, `
		SELECT name, pagetype, COUNT(*) AS pages, COALESCE(SUM(payload), 0), COALESCE(SUM(unused), 0), COALESCE(SUM(pgsize), 0)
		FROM dbstat
		WHERE schema = ?
		GROUP BY name, pagetype
	`, schema)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.sqlite_dbstat_failed"), err)
	}
	defer rows.Close()

	accMap := map[string]*DbstatRow{}
	for rows.Next() {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var name, ptype string
		var pages, payload, unused, totalBytes int64
		if err := rows.Scan(&name, &ptype, &pages, &payload, &unused, &totalBytes); err != nil {
			return nil, err
		}
		r, ok := accMap[name]
		if !ok {
			objType := "table"
			tblName := name
			if owner, isIdx := idxOwner[name]; isIdx {
				objType = "index"
				tblName = owner
			}
			r = &DbstatRow{Name: name, ObjType: objType, TableName: tblName}
			accMap[name] = r
		}
		r.TotalPages += pages
		r.PayloadBytes += payload
		r.UnusedBytes += unused
		r.TotalBytes += totalBytes
		switch strings.ToLower(ptype) {
		case "leaf":
			r.LeafPages += pages
		case "interior":
			r.InteriorPages += pages
		case "overflow":
			r.OverflowPages += pages
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := make([]DbstatRow, 0, len(accMap))
	for _, r := range accMap {
		if r.TotalBytes > 0 {
			r.FillRatio = float64(r.TotalBytes-r.UnusedBytes) / float64(r.TotalBytes)
		}
		if r.TotalPages > 0 {
			r.OverflowRatio = float64(r.OverflowPages) / float64(r.TotalPages)
			r.HighOverflow = r.OverflowRatio > 0.20
		}
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].TotalBytes > out[j].TotalBytes })
	if rep != nil {
		rep.Log(i18n.T(ctx, "dba.sqlite_dbstat_done", len(out)))
	}
	return out, nil
}

// PlanSQLitePragma builds a safe reviewed ChangePlan for changing one SQLite PRAGMA (English locale).
func PlanSQLitePragma(drv driver.DBDriver, schema, name, value string) (*ChangePlan, error) {
	return PlanSQLitePragmaWithLocale(drv, schema, name, value, i18n.LocaleEN)
}

// PlanSQLitePragmaWithLocale builds a safe reviewed ChangePlan for changing one SQLite PRAGMA using loc.
func PlanSQLitePragmaWithLocale(drv driver.DBDriver, schema, name, value string, loc i18n.Locale) (*ChangePlan, error) {
	if drv.Dialect() != driver.DialectSQLite {
		return nil, driver.ErrNotSupported{Feature: driver.FeatInternalsSettings, Reason: i18n.TLocale(loc, "dba.sqlite_only_pragma"), Locale: loc}
	}
	if schema == "" {
		schema = "main"
	}
	cleanName := strings.ToLower(strings.TrimSpace(name))
	var spec *sqlitePragmaSpec
	for i := range sqlitePragmaCatalog {
		if sqlitePragmaCatalog[i].Name == cleanName {
			spec = &sqlitePragmaCatalog[i]
			break
		}
	}
	if spec == nil || !spec.Mutable {
		return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.sqlite_pragma_not_allowed", name))
	}
	trimmedVal := strings.TrimSpace(value)
	if trimmedVal == "" || strings.ContainsAny(trimmedVal, ";\r\n") {
		return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.sqlite_pragma_bad_val", value))
	}
	if len(spec.AllowedVals) > 0 {
		matched := false
		for _, a := range spec.AllowedVals {
			if strings.EqualFold(trimmedVal, a) {
				matched = true
				trimmedVal = a
				break
			}
		}
		if !matched {
			return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.sqlite_pragma_allowed", cleanName, spec.AllowedVals))
		}
	}

	risk := RiskLow
	lock := LockNone
	var warnings []string
	if spec.Scope == "persistent" {
		risk = RiskHigh
		lock = LockExclusiveDB
		warnings = append(warnings, i18n.TLocale(loc, "dba.sqlite_pragma_persistent_warn", cleanName, i18n.TLocale(loc, spec.DescKey)))
	} else {
		warnings = append(warnings, i18n.TLocale(loc, "dba.sqlite_pragma_session_warn", cleanName))
	}

	qSchema := quoteSQLiteIdent(schema)
	stmt := fmt.Sprintf("PRAGMA %s.%s = %s;", qSchema, cleanName, trimmedVal)
	if cleanName == "foreign_keys" || cleanName == "busy_timeout" || cleanName == "synchronous" || cleanName == "cache_size" || cleanName == "mmap_size" || cleanName == "temp_store" || cleanName == "wal_autocheckpoint" {
		stmt = fmt.Sprintf("PRAGMA %s = %s;", cleanName, trimmedVal)
	}

	steps := []PlanStep{{
		Index:     1,
		Title:     i18n.TLocale(loc, "dba.sqlite_pragma_step_title", cleanName, trimmedVal),
		Statement: stmt,
		Lock:      lock,
		OutsideTx: cleanName == "foreign_keys" || cleanName == "journal_mode",
	}}
	if spec.NeedsVacuum {
		steps = append(steps, PlanStep{
			Index:     2,
			Title:     i18n.TLocale(loc, "dba.sqlite_pragma_vacuum_title"),
			Statement: fmt.Sprintf("VACUUM %s;", qSchema),
			Lock:      LockExclusiveDB,
			OutsideTx: true,
			Note:      i18n.TLocale(loc, "dba.sqlite_pragma_vacuum_note"),
		})
	}

	prof := drv.Profile()
	return &ChangePlan{
		ConnID:       prof.ID,
		Kind:         "sqlite_pragma",
		Schema:       schema,
		Engine:       driver.DialectSQLite,
		Env:          prof.Env,
		Title:        i18n.TLocale(loc, "dba.sqlite_pragma_plan_title", cleanName, trimmedVal),
		TargetObject: schema + "." + cleanName,
		Risk:         risk,
		ConfirmMode:  ConfirmModeFor(prof.Env, risk),
		Warnings:     warnings,
		Steps:        steps,
	}, nil
}

func runSQLiteHealthCheck(ctx context.Context, drv driver.DBDriver, schema string, checks []string, rep *jobs.Reporter) (*HealthReport, error) {
	start := time.Now()
	if schema == "" {
		schema = "main"
	}
	if len(checks) == 0 {
		checks = []string{"quick_check", "foreign_key_check"}
	}
	want := map[string]bool{}
	for _, c := range checks {
		want[strings.ToLower(strings.TrimSpace(c))] = true
	}

	db := drv.RawDB()
	qSchema := quoteSQLiteIdent(schema)
	report := &HealthReport{
		ConnID:    drv.Profile().ID,
		Schema:    schema,
		Engine:    driver.DialectSQLite,
		CheckedAt: time.Now().UTC().Format(time.RFC3339),
		Items:     make([]HealthCheckItem, 0, 4),
	}

	if want["quick_check"] {
		if rep != nil {
			rep.Log(i18n.T(ctx, "dba.sqlite_hc_quick_log"))
		}
		msgs, err := scanSingleColStrings(ctx, db, fmt.Sprintf("PRAGMA %s.quick_check(100)", qSchema))
		if err != nil {
			return nil, err
		}
		if len(msgs) == 1 && msgs[0] == "ok" {
			report.Items = append(report.Items, HealthCheckItem{ID: "sqlite.quick_check", Title: i18n.T(ctx, "dba.sqlite_hc_quick_title"), Status: "ok", Summary: i18n.T(ctx, "dba.sqlite_hc_quick_ok")})
		} else {
			report.Items = append(report.Items, HealthCheckItem{ID: "sqlite.quick_check", Title: i18n.T(ctx, "dba.sqlite_hc_quick_title"), Status: "error", Summary: i18n.T(ctx, "dba.sqlite_hc_quick_err", len(msgs)), Messages: msgs})
		}
	}

	if want["integrity_check"] {
		if rep != nil {
			rep.Log(i18n.T(ctx, "dba.sqlite_hc_int_log"))
		}
		msgs, err := scanSingleColStrings(ctx, db, fmt.Sprintf("PRAGMA %s.integrity_check(100)", qSchema))
		if err != nil {
			return nil, err
		}
		if len(msgs) == 1 && msgs[0] == "ok" {
			report.Items = append(report.Items, HealthCheckItem{ID: "sqlite.integrity_check", Title: i18n.T(ctx, "dba.sqlite_hc_int_title"), Status: "ok", Summary: i18n.T(ctx, "dba.sqlite_hc_int_ok")})
		} else {
			report.Items = append(report.Items, HealthCheckItem{ID: "sqlite.integrity_check", Title: i18n.T(ctx, "dba.sqlite_hc_int_title"), Status: "error", Summary: i18n.T(ctx, "dba.sqlite_hc_int_err", len(msgs)), Messages: msgs})
		}
	}

	if want["foreign_key_check"] {
		if rep != nil {
			rep.Log(i18n.T(ctx, "dba.sqlite_hc_fk_log"))
		}
		fkRows, err := db.QueryContext(ctx, fmt.Sprintf("PRAGMA %s.foreign_key_check", qSchema))
		if err != nil {
			return nil, err
		}
		type rawFKV struct {
			table  string
			rowid  sql.NullInt64
			parent string
			fkid   int
		}
		var rawList []rawFKV
		for fkRows.Next() {
			var v rawFKV
			if err := fkRows.Scan(&v.table, &v.rowid, &v.parent, &v.fkid); err != nil {
				fkRows.Close()
				return nil, err
			}
			rawList = append(rawList, v)
		}
		_ = fkRows.Close()

		// Build precise JumpSQL for both rowid tables and WITHOUT ROWID tables.
		seenWithoutRowid := map[string]bool{}
		for _, v := range rawList {
			viol := ForeignKeyViolation{
				Table:        v.table,
				WithoutRowID: !v.rowid.Valid,
				Parent:       v.parent,
				FkID:         v.fkid,
			}
			if v.rowid.Valid {
				rid := v.rowid.Int64
				viol.RowID = &rid
				viol.JumpSQL = fmt.Sprintf("SELECT * FROM %s.%s WHERE rowid = %d;", qSchema, quoteSQLiteIdent(v.table), rid)
			} else {
				// WITHOUT ROWID returns rowid = NULL; build LEFT JOIN locator via PRAGMA foreign_key_list(table).
				key := fmt.Sprintf("%s:%d", v.table, v.fkid)
				if !seenWithoutRowid[key] {
					seenWithoutRowid[key] = true
				}
				viol.JumpSQL = buildWithoutRowIDOrphanSQL(ctx, db, schema, v.table, v.parent, v.fkid)
			}
			report.FKViolations = append(report.FKViolations, viol)
		}
		if len(report.FKViolations) == 0 {
			report.Items = append(report.Items, HealthCheckItem{ID: "sqlite.foreign_key_check", Title: i18n.T(ctx, "dba.sqlite_hc_fk_title"), Status: "ok", Summary: i18n.T(ctx, "dba.sqlite_hc_fk_ok")})
		} else {
			report.Items = append(report.Items, HealthCheckItem{
				ID:      "sqlite.foreign_key_check",
				Title:   i18n.T(ctx, "dba.sqlite_hc_fk_title"),
				Status:  "warn",
				Summary: i18n.T(ctx, "dba.sqlite_hc_fk_warn", len(report.FKViolations)),
			})
		}
	}

	report.DurationMs = time.Since(start).Milliseconds()
	return report, nil
}

func buildWithoutRowIDOrphanSQL(ctx context.Context, db *sql.DB, schema, childTable, parentTable string, fkid int) string {
	qSchema := quoteSQLiteIdent(schema)
	qChild := quoteSQLiteIdent(childTable)
	qParent := quoteSQLiteIdent(parentTable)

	type fkPair struct {
		from string
		to   string
	}
	var pairs []fkPair
	rows, err := db.QueryContext(ctx, fmt.Sprintf("PRAGMA %s.foreign_key_list(%s)", qSchema, qChild))
	if err == nil {
		for rows.Next() {
			var id, seq int
			var tbl, from, onUpd, onDel, match string
			var to sql.NullString
			if rows.Scan(&id, &seq, &tbl, &from, &to, &onUpd, &onDel, &match) == nil && id == fkid {
				toCol := to.String
				if toCol == "" {
					toCol = from
				}
				pairs = append(pairs, fkPair{from: from, to: toCol})
			}
		}
		_ = rows.Close()
	}

	if len(pairs) == 0 {
		return fmt.Sprintf("SELECT * FROM %s.%s LIMIT 200;", qSchema, qChild)
	}
	joinConds := make([]string, 0, len(pairs))
	notNullConds := make([]string, 0, len(pairs))
	for _, p := range pairs {
		joinConds = append(joinConds, fmt.Sprintf("p.%s = c.%s", quoteSQLiteIdent(p.to), quoteSQLiteIdent(p.from)))
		notNullConds = append(notNullConds, fmt.Sprintf("c.%s IS NOT NULL", quoteSQLiteIdent(p.from)))
	}
	return fmt.Sprintf(
		"SELECT c.*\nFROM %s.%s AS c\nLEFT JOIN %s.%s AS p ON %s\nWHERE %s AND p.%s IS NULL\nLIMIT 200;",
		qSchema, qChild,
		qSchema, qParent,
		strings.Join(joinConds, " AND "),
		strings.Join(notNullConds, " AND "),
		quoteSQLiteIdent(pairs[0].to),
	)
}

func scanSingleColStrings(ctx context.Context, db *sql.DB, q string) ([]string, error) {
	rows, err := db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// RunAffinityScan scans SQLite typeof(col) runtime storage class distribution across a table's columns.
func RunAffinityScan(ctx context.Context, drv driver.DBDriver, schema, table, mode string, rep *jobs.Reporter) (*AffinityScanResult, error) {
	if drv.Dialect() != driver.DialectSQLite {
		return nil, driver.ErrNotSupported{Feature: driver.FeatInspectorAffinity, Reason: i18n.T(ctx, "dba.sqlite_only_affinity"), Locale: i18n.FromContext(ctx)}
	}
	if schema == "" {
		schema = "main"
	}
	if mode != "full" {
		mode = "sample"
	}
	start := time.Now()
	det, err := drv.DescribeTable(ctx, schema, table)
	if err != nil {
		return nil, err
	}

	var scanCols []driver.ColumnMeta
	for _, c := range det.Columns {
		if c.Generated {
			continue
		}
		scanCols = append(scanCols, c)
	}
	if len(scanCols) == 0 {
		return &AffinityScanResult{Schema: schema, Table: table, Mode: mode, Columns: []AffinityColumnReport{}, DurationMs: time.Since(start).Milliseconds()}, nil
	}
	if rep != nil {
		rep.Log(i18n.T(ctx, "dba.sqlite_aff_log", schema, table, mode, len(scanCols)))
	}

	qSchema := quoteSQLiteIdent(schema)
	qTable := quoteSQLiteIdent(table)
	fromSource := fmt.Sprintf("%s.%s", qSchema, qTable)
	if mode == "sample" {
		fromSource = fmt.Sprintf("(SELECT * FROM %s.%s LIMIT 100000)", qSchema, qTable)
	}

	unions := make([]string, 0, len(scanCols))
	for _, c := range scanCols {
		escColName := strings.ReplaceAll(c.Name, "'", "''")
		qCol := quoteSQLiteIdent(c.Name)
		unions = append(unions, fmt.Sprintf("SELECT '%s' AS col, typeof(%s) AS cls, COUNT(*) AS n FROM %s GROUP BY 2", escColName, qCol, fromSource))
	}
	sqlText := strings.Join(unions, "\nUNION ALL\n")

	rows, err := drv.RawDB().QueryContext(ctx, sqlText)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.sqlite_aff_failed"), err)
	}
	defer rows.Close()

	byCol := make(map[string]*AffinityColumnReport, len(scanCols))
	for _, c := range scanCols {
		aff := c.Affinity
		if aff == "" {
			aff = driver.SQLiteColumnAffinity(c.Type)
		}
		byCol[c.Name] = &AffinityColumnReport{
			Column:       c.Name,
			DeclaredType: c.Type,
			Affinity:     aff,
			Counts:       map[string]int64{},
		}
	}

	for rows.Next() {
		var colName, cls string
		var n int64
		if err := rows.Scan(&colName, &cls, &n); err != nil {
			return nil, err
		}
		cr := byCol[colName]
		if cr == nil {
			continue
		}
		lowerCls := strings.ToLower(cls)
		cr.Counts[lowerCls] += n
		cr.TotalScanned += n
		upperAff := strings.ToUpper(cr.Affinity)
		if (upperAff == "INTEGER" || upperAff == "REAL" || upperAff == "NUMERIC") && (lowerCls == "text" || lowerCls == "blob") {
			cr.DriftCount += n
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	reports := make([]AffinityColumnReport, 0, len(scanCols))
	for _, c := range scanCols {
		cr := byCol[c.Name]
		if cr.DriftCount > 0 {
			cr.LocateDriftSQL = fmt.Sprintf(
				"SELECT * FROM %s.%s WHERE typeof(%s) IN ('text', 'blob') LIMIT 200;",
				qSchema, qTable, quoteSQLiteIdent(c.Name),
			)
		}
		reports = append(reports, *cr)
	}
	return &AffinityScanResult{
		Schema:     schema,
		Table:      table,
		Mode:       mode,
		Columns:    reports,
		DurationMs: time.Since(start).Milliseconds(),
	}, nil
}

// PlanSQLiteRebuild generates the 12-Step Safe Rebuild ChangePlan per docs/dba/12-sqlite.md §8.
func PlanSQLiteRebuild(ctx context.Context, drv driver.DBDriver, req RebuildRequest) (*ChangePlan, error) {
	if drv.Dialect() != driver.DialectSQLite {
		return nil, driver.ErrNotSupported{Feature: driver.FeatInspectorRebuild, Reason: i18n.T(ctx, "dba.sqlite_only_rebuild"), Locale: i18n.FromContext(ctx)}
	}
	schema := req.Schema
	if schema == "" {
		schema = "main"
	}
	if strings.TrimSpace(req.Table) == "" {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.sqlite_rebuild_empty_tbl"))
	}
	if len(req.Columns) == 0 {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.sqlite_rebuild_no_cols"))
	}

	db := drv.RawDB()
	qSchema := quoteSQLiteIdent(schema)
	qTable := quoteSQLiteIdent(req.Table)
	tempName := "_tf_new_" + req.Table
	qTemp := quoteSQLiteIdent(tempName)

	// Step 3: Capture existing indexes and triggers belonging to req.Table (skip autoindexes with sql IS NULL).
	type schemaObj struct {
		objType string
		name    string
		tbl     string
		sql     string
	}
	var ownedObjs []schemaObj
	rows, err := db.QueryContext(ctx,
		fmt.Sprintf("SELECT type, name, tbl_name, sql FROM %s.sqlite_schema WHERE tbl_name = ? AND type IN ('index', 'trigger') AND sql IS NOT NULL ORDER BY type ASC, name ASC", qSchema),
		req.Table,
	)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.sqlite_rebuild_meta_failed"), err)
	}
	for rows.Next() {
		var o schemaObj
		if err := rows.Scan(&o.objType, &o.name, &o.tbl, &o.sql); err != nil {
			rows.Close()
			return nil, err
		}
		ownedObjs = append(ownedObjs, o)
	}
	_ = rows.Close()

	// Step 4: Heuristically detect dependent VIEWs and external TRIGGERs referencing req.Table (SQLite 3.26+ rename guard).
	identPattern := fmt.Sprintf(`(?i)(?:^|[^A-Za-z0-9_])(?:"%s"|`+"`%s`"+`|\[%s\]|%s)(?:$|[^A-Za-z0-9_])`,
		regexp.QuoteMeta(req.Table), regexp.QuoteMeta(req.Table), regexp.QuoteMeta(req.Table), regexp.QuoteMeta(req.Table))
	reDep := regexp.MustCompile(identPattern)

	var depViews []schemaObj
	var depExtTriggers []schemaObj
	depRows, err := db.QueryContext(ctx,
		fmt.Sprintf("SELECT type, name, tbl_name, sql FROM %s.sqlite_schema WHERE type IN ('view', 'trigger') AND tbl_name <> ? AND sql IS NOT NULL ORDER BY type ASC, name ASC", qSchema),
		req.Table,
	)
	if err == nil {
		for depRows.Next() {
			var o schemaObj
			if depRows.Scan(&o.objType, &o.name, &o.tbl, &o.sql) == nil {
				if reDep.MatchString(o.sql) {
					if o.objType == "view" {
						depViews = append(depViews, o)
					} else {
						depExtTriggers = append(depExtTriggers, o)
					}
				}
			}
		}
		_ = depRows.Close()
	}

	var warnings []string
	var prechecks []string
	if len(depViews) > 0 || len(depExtTriggers) > 0 {
		var names []string
		for _, v := range depViews {
			names = append(names, "VIEW "+v.name)
		}
		for _, tr := range depExtTriggers {
			names = append(names, fmt.Sprintf("TRIGGER %s (on %s)", tr.name, tr.tbl))
		}
		warnings = append(warnings, i18n.T(ctx, "dba.sqlite_rebuild_deps_warn", len(names), strings.Join(names, ", ")))
	}

	// Build Step 6 CREATE TABLE definition & Step 7 INSERT SELECT mappings + conversion failure precheck.
	colDefs := make([]string, 0, len(req.Columns)+len(req.ForeignKeys)+1)
	var pkCols []RebuildColumnSpec
	for _, c := range req.Columns {
		if c.PrimaryKey > 0 {
			pkCols = append(pkCols, c)
		}
	}
	sort.Slice(pkCols, func(i, j int) bool { return pkCols[i].PrimaryKey < pkCols[j].PrimaryKey })
	singlePKName := ""
	if len(pkCols) == 1 {
		singlePKName = pkCols[0].Name
	}

	var insertCols []string
	var selectExprs []string
	for _, c := range req.Columns {
		colType := strings.TrimSpace(c.Type)
		if req.Strict && colType == "" {
			return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.sqlite_rebuild_strict_type", c.Name))
		}
		var defParts []string
		defParts = append(defParts, quoteSQLiteIdent(c.Name))
		if colType != "" {
			defParts = append(defParts, colType)
		}
		if c.Name == singlePKName {
			defParts = append(defParts, "PRIMARY KEY")
		}
		if c.NotNull {
			defParts = append(defParts, "NOT NULL")
		}
		if c.Unique && c.Name != singlePKName {
			defParts = append(defParts, "UNIQUE")
		}
		if strings.TrimSpace(c.DefaultExpr) != "" {
			defParts = append(defParts, "DEFAULT "+strings.TrimSpace(c.DefaultExpr))
		}
		if strings.TrimSpace(c.CheckExpr) != "" {
			defParts = append(defParts, fmt.Sprintf("CHECK (%s)", strings.TrimSpace(c.CheckExpr)))
		}
		colDefs = append(colDefs, "  "+strings.Join(defParts, " "))

		// Determine INSERT mapping + type conversion precheck.
		insertCols = append(insertCols, quoteSQLiteIdent(c.Name))
		if strings.TrimSpace(c.SourceColumn) == "" {
			if strings.TrimSpace(c.DefaultExpr) != "" {
				selectExprs = append(selectExprs, strings.TrimSpace(c.DefaultExpr))
			} else {
				selectExprs = append(selectExprs, "NULL")
			}
			continue
		}

		qSrc := quoteSQLiteIdent(c.SourceColumn)
		targetAff := driver.SQLiteColumnAffinity(colType)
		upperColType := strings.ToUpper(colType)
		isAnyCol := upperColType == "ANY"
		isTemporalCol := targetAff == "NUMERIC" && (strings.Contains(upperColType, "DATE") || strings.Contains(upperColType, "TIME"))
		isBoolCol := targetAff == "NUMERIC" && (upperColType == "BOOL" || upperColType == "BOOLEAN")

		switch {
		case isAnyCol || isTemporalCol:
			// Never CAST temporal or STRICT ANY columns to NUMERIC; SQLite CAST('2026-12-09' AS NUMERIC) truncates to 2026.
			selectExprs = append(selectExprs, qSrc)

		case isBoolCol:
			if c.CastMode == "cast" || c.CastMode == "null_on_fail" {
				var failCnt int64
				precheckSQL := fmt.Sprintf(
					`SELECT COUNT(*) FROM %s.%s WHERE %s IS NOT NULL AND (typeof(%s) = 'blob' OR (typeof(%s) = 'text' AND lower(trim(%s)) NOT IN ('0','1','true','false','t','f','yes','no','on','off')))`,
					qSchema, qTable, qSrc, qSrc, qSrc, qSrc,
				)
				_ = db.QueryRowContext(ctx, precheckSQL).Scan(&failCnt)
				prechecks = append(prechecks, i18n.T(ctx, "dba.sqlite_rebuild_cast_precheck", c.SourceColumn, "BOOLEAN", failCnt))
				if failCnt > 0 {
					warnings = append(warnings, i18n.T(ctx, "dba.sqlite_rebuild_cast_warn", c.SourceColumn, failCnt, "BOOLEAN"))
				}
			}
			switch c.CastMode {
			case "cast":
				selectExprs = append(selectExprs, fmt.Sprintf(
					"CASE WHEN typeof(%s) = 'blob' THEN %s WHEN typeof(%s) IN ('integer','real') THEN (CASE WHEN %s = 0 THEN 0 ELSE 1 END) WHEN lower(trim(%s)) IN ('1','true','t','yes','on') THEN 1 WHEN lower(trim(%s)) IN ('0','false','f','no','off') THEN 0 ELSE %s END",
					qSrc, qSrc, qSrc, qSrc, qSrc, qSrc, qSrc,
				))
			case "null_on_fail":
				selectExprs = append(selectExprs, fmt.Sprintf(
					"CASE WHEN typeof(%s) IN ('integer','real') THEN (CASE WHEN %s = 0 THEN 0 ELSE 1 END) WHEN typeof(%s) = 'text' AND lower(trim(%s)) IN ('1','true','t','yes','on') THEN 1 WHEN typeof(%s) = 'text' AND lower(trim(%s)) IN ('0','false','f','no','off') THEN 0 ELSE NULL END",
					qSrc, qSrc, qSrc, qSrc, qSrc, qSrc,
				))
			default:
				selectExprs = append(selectExprs, qSrc)
			}

		case targetAff == "NUMERIC":
			s1Expr := fmt.Sprintf("(CASE WHEN substr(trim(%s), 1, 1) IN ('+', '-') THEN substr(trim(%s), 2) ELSE trim(%s) END)", qSrc, qSrc, qSrc)
			cleanDecCond := fmt.Sprintf("(typeof(%s) = 'text' AND %s <> '' AND %s <> '.' AND %s NOT GLOB '*[^0-9.]*' AND (length(%s) - length(replace(%s, '.', ''))) <= 1)", qSrc, s1Expr, s1Expr, s1Expr, s1Expr, s1Expr)
			if c.CastMode == "cast" || c.CastMode == "null_on_fail" {
				var failCnt int64
				precheckSQL := fmt.Sprintf(
					`SELECT COUNT(*) FROM %s.%s WHERE %s IS NOT NULL AND NOT (typeof(%s) IN ('integer','real') OR %s)`,
					qSchema, qTable, qSrc, qSrc, cleanDecCond,
				)
				_ = db.QueryRowContext(ctx, precheckSQL).Scan(&failCnt)
				prechecks = append(prechecks, i18n.T(ctx, "dba.sqlite_rebuild_cast_precheck", c.SourceColumn, "NUMERIC", failCnt))
				if failCnt > 0 {
					warnings = append(warnings, i18n.T(ctx, "dba.sqlite_rebuild_cast_warn", c.SourceColumn, failCnt, "NUMERIC"))
				}
			}
			switch c.CastMode {
			case "cast":
				// Inserting directly into a NUMERIC-affinity column converts well-formed numeric strings natively while preserving non-numeric text without prefix truncation.
				selectExprs = append(selectExprs, qSrc)
			case "null_on_fail":
				selectExprs = append(selectExprs, fmt.Sprintf("CASE WHEN typeof(%s) IN ('integer','real') THEN %s WHEN %s THEN CAST(trim(%s) AS NUMERIC) ELSE NULL END", qSrc, qSrc, cleanDecCond, qSrc))
			default:
				selectExprs = append(selectExprs, qSrc)
			}

		default:
			if targetAff == "INTEGER" || targetAff == "REAL" {
				// Run precheck query counting rows that fail clean numeric cast.
				var failCnt int64
				precheckSQL := fmt.Sprintf(
					`SELECT COUNT(*) FROM %s.%s WHERE %s IS NOT NULL AND (typeof(%s) = 'blob' OR (typeof(%s) = 'text' AND CAST(%s AS %s) || '' <> trim(%s)))`,
					qSchema, qTable, qSrc, qSrc, qSrc, qSrc, targetAff, qSrc,
				)
				_ = db.QueryRowContext(ctx, precheckSQL).Scan(&failCnt)
				prechecks = append(prechecks, i18n.T(ctx, "dba.sqlite_rebuild_cast_precheck", c.SourceColumn, targetAff, failCnt))
				if failCnt > 0 {
					warnings = append(warnings, i18n.T(ctx, "dba.sqlite_rebuild_cast_warn", c.SourceColumn, failCnt, targetAff))
				}
			}

			switch c.CastMode {
			case "cast":
				selectExprs = append(selectExprs, fmt.Sprintf("CAST(%s AS %s)", qSrc, targetAff))
			case "null_on_fail":
				if targetAff == "INTEGER" || targetAff == "REAL" {
					selectExprs = append(selectExprs, fmt.Sprintf("CASE WHEN typeof(%s) IN ('integer','real') THEN CAST(%s AS %s) WHEN CAST(%s AS %s) || '' = trim(%s) THEN CAST(%s AS %s) ELSE NULL END", qSrc, qSrc, targetAff, qSrc, targetAff, qSrc, qSrc, targetAff))
				} else {
					selectExprs = append(selectExprs, fmt.Sprintf("CAST(%s AS %s)", qSrc, targetAff))
				}
			default:
				selectExprs = append(selectExprs, qSrc)
			}
		}
	}

	if len(pkCols) > 1 {
		pkQuoted := make([]string, len(pkCols))
		for i, c := range pkCols {
			pkQuoted[i] = quoteSQLiteIdent(c.Name)
		}
		colDefs = append(colDefs, fmt.Sprintf("  PRIMARY KEY (%s)", strings.Join(pkQuoted, ", ")))
	}
	for _, fk := range req.ForeignKeys {
		cols := make([]string, len(fk.Columns))
		for i, c := range fk.Columns {
			cols[i] = quoteSQLiteIdent(c)
		}
		rcols := make([]string, len(fk.RefColumns))
		for i, c := range fk.RefColumns {
			rcols[i] = quoteSQLiteIdent(c)
		}
		clause := fmt.Sprintf("  FOREIGN KEY (%s) REFERENCES %s (%s)", strings.Join(cols, ", "), quoteSQLiteIdent(fk.RefTable), strings.Join(rcols, ", "))
		if fk.OnUpdate != "" {
			clause += " ON UPDATE " + fk.OnUpdate
		}
		if fk.OnDelete != "" {
			clause += " ON DELETE " + fk.OnDelete
		}
		colDefs = append(colDefs, clause)
	}

	var tblOpts []string
	if req.WithoutRowID {
		tblOpts = append(tblOpts, "WITHOUT ROWID")
	}
	if req.Strict {
		tblOpts = append(tblOpts, "STRICT")
	}
	optSuffix := ""
	if len(tblOpts) > 0 {
		optSuffix = " " + strings.Join(tblOpts, ", ")
	}

	createNewSQL := fmt.Sprintf("CREATE TABLE %s.%s (\n%s\n)%s;", qSchema, qTemp, strings.Join(colDefs, ",\n"), optSuffix)
	copySQL := fmt.Sprintf("INSERT INTO %s.%s (%s)\nSELECT %s\nFROM %s.%s;", qSchema, qTemp, strings.Join(insertCols, ", "), strings.Join(selectExprs, ", "), qSchema, qTable)
	dropOldSQL := fmt.Sprintf("DROP TABLE %s.%s;", qSchema, qTable)
	renameSQL := fmt.Sprintf("ALTER TABLE %s.%s RENAME TO %s;", qSchema, qTemp, qTable)

	var estBytes int64
	_ = db.QueryRowContext(ctx, "SELECT COALESCE(SUM(pgsize), 0) FROM dbstat WHERE schema = ? AND name = ?", schema, req.Table).Scan(&estBytes)
	prechecks = append(prechecks, i18n.T(ctx, "dba.sqlite_rebuild_disk_est", estBytes))

	var dropViewStmts []string
	var recreateStmts []string
	for _, v := range depViews {
		dropViewStmts = append(dropViewStmts, fmt.Sprintf("DROP VIEW IF EXISTS %s.%s;", qSchema, quoteSQLiteIdent(v.name)))
	}
	for _, obj := range ownedObjs {
		recreateStmts = append(recreateStmts, ensureSemi(obj.sql))
	}
	for _, v := range depViews {
		recreateStmts = append(recreateStmts, ensureSemi(v.sql))
	}

	steps := []PlanStep{
		{Index: 1, Title: i18n.T(ctx, "dba.sqlite_rebuild_s1"), Statement: "PRAGMA foreign_keys = OFF;", Lock: LockNone, OutsideTx: true},
		{Index: 2, Title: i18n.T(ctx, "dba.sqlite_rebuild_s2"), Statement: "BEGIN IMMEDIATE;", Lock: LockExclusiveDB},
		{Index: 3, Title: i18n.T(ctx, "dba.sqlite_rebuild_s3_title", len(ownedObjs)), Statement: i18n.T(ctx, "dba.sqlite_rebuild_s3_stmt", len(ownedObjs)), Lock: LockNone},
		{Index: 4, Title: i18n.T(ctx, "dba.sqlite_rebuild_s4_title", len(depViews), len(depExtTriggers)), Statement: i18n.T(ctx, "dba.sqlite_rebuild_s4_stmt"), Lock: LockNone},
		{Index: 5, Title: i18n.T(ctx, "dba.sqlite_rebuild_s5_title"), Statement: joinOrComment(dropViewStmts, i18n.T(ctx, "dba.sqlite_rebuild_s5_none")), Lock: LockExclusiveDB},
		{Index: 6, Title: i18n.T(ctx, "dba.sqlite_rebuild_s6_title", tempName), Statement: createNewSQL, Lock: LockExclusiveDB},
		{Index: 7, Title: i18n.T(ctx, "dba.sqlite_rebuild_s7_title"), Statement: copySQL, Lock: LockExclusiveDB},
		{Index: 8, Title: i18n.T(ctx, "dba.sqlite_rebuild_s8_title", req.Table), Statement: dropOldSQL, Lock: LockExclusiveDB},
		{Index: 9, Title: i18n.T(ctx, "dba.sqlite_rebuild_s9_title", req.Table), Statement: renameSQL, Lock: LockExclusiveDB},
		{Index: 10, Title: i18n.T(ctx, "dba.sqlite_rebuild_s10_title"), Statement: joinOrComment(recreateStmts, i18n.T(ctx, "dba.sqlite_rebuild_s10_none")), Lock: LockExclusiveDB},
		{Index: 11, Title: i18n.T(ctx, "dba.sqlite_rebuild_s11_title"), Statement: fmt.Sprintf("PRAGMA %s.foreign_key_check;", qSchema), Lock: LockExclusiveDB},
		{Index: 12, Title: i18n.T(ctx, "dba.sqlite_rebuild_s12_title"), Statement: "COMMIT;\nPRAGMA foreign_keys = ON;", Lock: LockNone, OutsideTx: true},
	}

	var insideTx []string
	insideTx = append(insideTx, "BEGIN IMMEDIATE")
	insideTx = append(insideTx, dropViewStmts...)
	insideTx = append(insideTx, createNewSQL)
	insideTx = append(insideTx, copySQL)
	insideTx = append(insideTx, dropOldSQL)
	insideTx = append(insideTx, renameSQL)
	insideTx = append(insideTx, recreateStmts...)

	prof := drv.Profile()
	return &ChangePlan{
		ConnID:              prof.ID,
		Kind:                "sqlite_rebuild",
		Schema:              schema,
		Engine:              driver.DialectSQLite,
		Env:                 prof.Env,
		Title:               i18n.T(ctx, "dba.sqlite_rebuild_plan_title", schema, req.Table),
		TargetObject:        req.Table,
		Risk:                RiskHigh,
		ConfirmMode:         ConfirmModeFor(prof.Env, RiskHigh),
		Warnings:            warnings,
		Prechecks:           prechecks,
		EstimatedBytes:      estBytes,
		Steps:               steps,
		SQLiteFKCheckSchema: schema,
		OutsideTxPre:        []string{"PRAGMA foreign_keys = OFF;"},
		InsideTx:            insideTx,
		OutsideTxPost:       []string{"PRAGMA foreign_keys = ON;"},
	}, nil
}

func applySQLitePlan(ctx context.Context, drv driver.DBDriver, plan *ChangePlan, rep *jobs.Reporter) (any, error) {
	conn, _, err := drv.AcquireConn(ctx, plan.Schema)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	if plan.Kind != "sqlite_rebuild" {
		// Standard SQLite PRAGMA or single-statement execution on one pinned conn.
		for idx, st := range plan.Steps {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			s := strings.TrimSpace(st.Statement)
			if s == "" || strings.HasPrefix(s, "--") {
				continue
			}
			if rep != nil {
				rep.Log(i18n.T(ctx, "dba.sqlite_exec_step", idx+1, len(plan.Steps), st.Title))
			}
			if _, err := conn.ExecContext(ctx, s); err != nil {
				return nil, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.sqlite_exec_step_failed", st.Index), err)
			}
		}
		return map[string]any{"ok": true}, nil
	}

	// Execute all 12 SQLite rebuild steps sequentially on ONE physical *sql.Conn.
	if rep != nil {
		rep.Log(i18n.T(ctx, "dba.sqlite_exec_s1_log"))
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
		return nil, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.sqlite_exec_s1_err"), err)
	}
	defer func() {
		_, _ = conn.ExecContext(context.Background(), "PRAGMA foreign_keys = ON")
	}()

	total := int64(len(plan.InsideTx))
	txStarted := false
	rollbackAndErr := func(msg string, err error) (any, error) {
		if txStarted {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
		return nil, fmt.Errorf("%s: %w", msg, err)
	}

	for i, stmt := range plan.InsideTx {
		if ctx.Err() != nil {
			if txStarted {
				_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
			}
			return nil, ctx.Err()
		}
		clean := strings.TrimSpace(stmt)
		if clean == "" || strings.HasPrefix(clean, "--") {
			continue
		}
		if rep != nil {
			rep.SetProgress(float64(i+1)/float64(max(1, int(total+2))), int64(i+1), total+2)
			rep.Log(i18n.T(ctx, "dba.sqlite_exec_stmt_log", strings.SplitN(clean, "\n", 2)[0]))
		}
		if _, err := conn.ExecContext(ctx, clean); err != nil {
			return rollbackAndErr(i18n.T(ctx, "dba.sqlite_exec_rebuild_err", clean), err)
		}
		if strings.HasPrefix(strings.ToUpper(clean), "BEGIN") {
			txStarted = true
		}
	}

	// Step 11: PRAGMA foreign_key_check BEFORE COMMIT — rollback immediately on ANY row!
	schema := plan.SQLiteFKCheckSchema
	if schema == "" {
		schema = "main"
	}
	if rep != nil {
		rep.Log(fmt.Sprintf("Step 11: PRAGMA %s.foreign_key_check…", schema))
	}
	fkRows, err := conn.QueryContext(ctx, fmt.Sprintf("PRAGMA %s.foreign_key_check", quoteSQLiteIdent(schema)))
	if err != nil {
		return rollbackAndErr(i18n.T(ctx, "dba.sqlite_exec_fk_err"), err)
	}
	var violations []string
	for fkRows.Next() {
		var tbl, parent string
		var rowid sql.NullInt64
		var fkid int
		if fkRows.Scan(&tbl, &rowid, &parent, &fkid) == nil {
			ridStr := "WITHOUT ROWID"
			if rowid.Valid {
				ridStr = fmt.Sprintf("rowid=%d", rowid.Int64)
			}
			violations = append(violations, fmt.Sprintf("%s (%s) -> %s", tbl, ridStr, parent))
		}
	}
	_ = fkRows.Close()
	if len(violations) > 0 {
		if txStarted {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.sqlite_exec_fk_viol", len(violations), strings.Join(violations, "; ")))
	}

	// Step 12: COMMIT & restore foreign_keys = ON (also reinforced by defer).
	if rep != nil {
		rep.Log(i18n.T(ctx, "dba.sqlite_exec_s12_log"))
		rep.SetProgress(1, total+2, total+2)
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return rollbackAndErr(i18n.T(ctx, "dba.sqlite_exec_commit_err"), err)
	}
	txStarted = false
	_, _ = conn.ExecContext(ctx, "PRAGMA foreign_keys = ON")
	return map[string]any{"rebuilt": plan.TargetObject}, nil
}

func joinOrComment(stmts []string, fallback string) string {
	if len(stmts) == 0 {
		return fallback
	}
	return strings.Join(stmts, "\n")
}
