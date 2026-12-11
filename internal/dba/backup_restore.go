package dba

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/haloka/TableFold/internal/audit"
	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/executor"
	"github.com/haloka/TableFold/internal/i18n"
	"github.com/haloka/TableFold/internal/jobs"
	"github.com/haloka/TableFold/internal/store"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// MaxLogicalBackupRows caps in-memory rows captured in a single portable .tfbak.json bundle to prevent OOM.
const MaxLogicalBackupRows int64 = 200_000

// BackupCell preserves exact value type across JSON serialization (int64 strings, bytes hex, null).
type BackupCell struct {
	Kind string `json:"k"` // "null" | "int64" | "float64" | "bool" | "bytes" | "string"
	Val  any    `json:"v"`
}

// BackupTableEntry captures one table or MongoDB collection's DDL, indexes, and optional rows.
type BackupTableEntry struct {
	Name             string             `json:"name"`
	Detail           driver.TableDetail `json:"detail"`
	CreateSQL        string             `json:"createSql,omitempty"`
	MongoOptionsJSON string             `json:"mongoOptionsJson,omitempty"`
	MongoIndexesJSON []string           `json:"mongoIndexesJson,omitempty"`
	Columns          []string           `json:"columns,omitempty"`
	Rows             [][]BackupCell     `json:"rows,omitempty"`
	DocsEJSON        []string           `json:"docsEjson,omitempty"`
}

// BackupViewEntry captures one view's definition.
type BackupViewEntry struct {
	Name      string `json:"name"`
	CreateSQL string `json:"createSql,omitempty"`
	Body      string `json:"body,omitempty"`
}

// BackupTriggerEntry captures one trigger's definition.
type BackupTriggerEntry struct {
	Name      string `json:"name"`
	Table     string `json:"table"`
	Timing    string `json:"timing,omitempty"`
	Event     string `json:"event,omitempty"`
	Body      string `json:"body,omitempty"`
	CreateSQL string `json:"createSql,omitempty"`
}

// LogicalBackupBundle is a self-contained, portable, zero-CGO logical backup archive (.tfbak.json).
type LogicalBackupBundle struct {
	Format       string               `json:"format"` // "tablefold-logical-backup/v1"
	BackupID     string               `json:"backupId"`
	Engine       driver.Dialect       `json:"engine"`
	SourceSchema string               `json:"sourceSchema"`
	CreatedAt    string               `json:"createdAt"`
	IncludeData  bool                 `json:"includeData"`
	RowCount     int64                `json:"rowCount"`
	Tables       []BackupTableEntry   `json:"tables"`
	Views        []BackupViewEntry    `json:"views,omitempty"`
	Triggers     []BackupTriggerEntry `json:"triggers,omitempty"`
}

// LogicalBackupRequest selects scope for CreateLogicalBackup.
type LogicalBackupRequest struct {
	ConnID      string   `json:"connId"`
	Schema      string   `json:"schema"`
	Tables      []string `json:"tables,omitempty"`
	IncludeData *bool    `json:"includeData,omitempty"` // default true
}

// LogicalRestoreRequest configures restoring a LogicalBackupBundle into a target connection/schema.
type LogicalRestoreRequest struct {
	ConnID       string `json:"connId"`
	TargetSchema string `json:"targetSchema"`
	BackupID     string `json:"backupId,omitempty"`
	BundleJSON   string `json:"bundleJson,omitempty"`
	Overwrite    bool   `json:"overwrite,omitempty"`
	ConfirmText  string `json:"confirmText,omitempty"`
}

// LogicalRestoreResult summarizes restored objects and row count.
type LogicalRestoreResult struct {
	TargetSchema     string `json:"targetSchema"`
	RestoredTables   int    `json:"restoredTables"`
	RestoredViews    int    `json:"restoredViews"`
	RestoredTriggers int    `json:"restoredTriggers"`
	RestoredRows     int64  `json:"restoredRows"`
	DurationMs       int64  `json:"durationMs"`
}

// CreateLogicalBackup exports structure + optional lossless data for MySQL, PG, SQLite, or MongoDB.
func CreateLogicalBackup(
	ctx context.Context,
	drv driver.DBDriver,
	req LogicalBackupRequest,
	rep *jobs.Reporter,
) (*LogicalBackupBundle, error) {
	dialect := drv.Dialect()
	sch := normalizeDiffSchema(dialect, req.Schema, drv.Profile().Database)
	includeData := true
	if req.IncludeData != nil {
		includeData = *req.IncludeData
	}

	diffReq := SchemaDiffRequest{
		SourceSchema: sch,
		TargetSchema: sch,
		Ignore: SchemaDiffIgnore{
			AutoIncrement: false,
			Comments:      false,
			Collation:     false,
			FoldShards:    false,
		},
	}
	model, err := loadSchemaObjectModel(ctx, drv, sch, nil, diffReq)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.backup_collect_fail"), err)
	}

	selectedSet := map[string]bool{}
	for _, t := range req.Tables {
		if strings.TrimSpace(t) != "" {
			selectedSet[strings.TrimSpace(t)] = true
		}
	}

	tblNames := make([]string, 0, len(model.tables))
	for k := range model.tables {
		if len(selectedSet) > 0 && !selectedSet[k] {
			continue
		}
		tblNames = append(tblNames, k)
	}
	sort.Strings(tblNames)

	var rb [4]byte
	_, _ = rand.Read(rb[:])
	bundle := &LogicalBackupBundle{
		Format:       "tablefold-logical-backup/v1",
		BackupID:     fmt.Sprintf("bak-%d-%s", time.Now().Unix(), hex.EncodeToString(rb[:])),
		Engine:       dialect,
		SourceSchema: sch,
		CreatedAt:    time.Now().UTC().Format(time.RFC3339),
		IncludeData:  includeData,
		Tables:       make([]BackupTableEntry, 0, len(tblNames)),
	}

	totalSteps := len(tblNames) + 1
	for idx, tblName := range tblNames {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if rep != nil {
			rep.Log(i18n.T(ctx, "dba.backup_progress", sch, tblName, idx+1, len(tblNames)))
			rep.SetProgress(float64(idx+1)/float64(max(1, totalSteps)), int64(idx+1), int64(totalSteps))
		}
		snap := model.tables[tblName]
		entry := BackupTableEntry{
			Name:      tblName,
			Detail:    *snap.detail,
			CreateSQL: snap.createTableSQL,
		}

		budget := MaxLogicalBackupRows - bundle.RowCount
		if dialect == driver.DialectMongoDB {
			if err := populateMongoBackupEntry(ctx, drv, sch, tblName, includeData, budget, &entry); err != nil {
				return nil, err
			}
			bundle.RowCount += int64(len(entry.DocsEJSON))
		} else if includeData {
			if err := populateSQLBackupRows(ctx, drv, sch, tblName, snap.detail, budget, &entry); err != nil {
				return nil, err
			}
			bundle.RowCount += int64(len(entry.Rows))
		}
		bundle.Tables = append(bundle.Tables, entry)
	}

	// Capture views & triggers (only when backing up full schema, or matching views)
	if len(selectedSet) == 0 {
		viewNames := make([]string, 0, len(model.views))
		for k := range model.views {
			viewNames = append(viewNames, k)
		}
		sort.Strings(viewNames)
		for _, vn := range viewNames {
			vw := model.views[vn]
			createSQL := renderViewCreateSQL(dialect, sch, vw)
			bundle.Views = append(bundle.Views, BackupViewEntry{
				Name:      vn,
				CreateSQL: createSQL,
				Body:      vw.body,
			})
		}

		trigKeys := make([]string, 0, len(model.triggers))
		for k := range model.triggers {
			trigKeys = append(trigKeys, k)
		}
		sort.Strings(trigKeys)
		for _, tk := range trigKeys {
			tr := model.triggers[tk]
			bundle.Triggers = append(bundle.Triggers, BackupTriggerEntry{
				Name:      tr.name,
				Table:     tr.table,
				Timing:    tr.timing,
				Event:     tr.event,
				Body:      tr.body,
				CreateSQL: renderTriggerCreateSQL(dialect, sch, tr),
			})
		}
	}

	return bundle, nil
}

// RestoreLogicalBackup restores tables/collections, indexes, rows/documents, views, and triggers into an empty or overwritten schema.
func RestoreLogicalBackup(
	ctx context.Context,
	st *store.Store,
	drv driver.DBDriver,
	bundle *LogicalBackupBundle,
	targetSchema string,
	overwrite bool,
	clientAddr string,
	rep *jobs.Reporter,
) (*LogicalRestoreResult, error) {
	start := time.Now()
	profile := drv.Profile()
	dialect := drv.Dialect()

	if bundle == nil || bundle.Format != "tablefold-logical-backup/v1" {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.restore_invalid_format"))
	}
	compatible := bundle.Engine == dialect || (bundle.Engine.IsMySQLFamily() && dialect.IsMySQLFamily())
	if !compatible {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.restore_engine_mismatch", bundle.Engine, dialect))
	}

	dstSchema := normalizeDiffSchema(dialect, targetSchema, profile.Database)
	risk := RiskHigh
	if overwrite {
		risk = RiskDestructive
	}
	auditStmt := fmt.Sprintf("RESTORE BACKUP %s FROM %s TO %s (tables=%d, overwrite=%t)",
		bundle.BackupID, bundle.SourceSchema, dstSchema, len(bundle.Tables), overwrite)

	if profile.ReadOnly {
		audit.Record(ctx, st, audit.Entry{
			ClientAddr: clientAddr,
			ConnID:     profile.ID,
			Env:        string(profile.Env),
			Action:     "restore",
			Risk:       string(risk),
			Statement:  auditStmt,
			Result:     "rejected",
			Error:      i18n.T(ctx, "dba.restore_ro_audit"),
		})
		return nil, fmt.Errorf("%w: %s", executor.ErrReadOnly, i18n.T(ctx, "dba.restore_ro_err"))
	}

	var (
		res     *LogicalRestoreResult
		execErr error
	)
	if dialect == driver.DialectMongoDB {
		res, execErr = restoreMongoBundle(ctx, drv, bundle, dstSchema, overwrite, rep)
	} else {
		res, execErr = restoreSQLBundle(ctx, drv, bundle, dstSchema, overwrite, rep)
	}

	resState := "ok"
	errMsg := ""
	var affected int64
	if execErr != nil {
		if ctx.Err() != nil {
			resState = "cancelled"
		} else {
			resState = "error"
		}
		errMsg = execErr.Error()
	} else if res != nil {
		affected = res.RestoredRows
		res.DurationMs = time.Since(start).Milliseconds()
	}

	audit.Record(ctx, st, audit.Entry{
		ClientAddr: clientAddr,
		ConnID:     profile.ID,
		Env:        string(profile.Env),
		Action:     "restore",
		Risk:       string(risk),
		Statement:  auditStmt,
		Affected:   affected,
		Result:     resState,
		Error:      errMsg,
		DurationMs: time.Since(start).Milliseconds(),
	})

	if execErr != nil {
		return nil, execErr
	}
	return res, nil
}

func populateSQLBackupRows(
	ctx context.Context,
	drv driver.DBDriver,
	schema, table string,
	det *driver.TableDetail,
	maxRemainingRows int64,
	entry *BackupTableEntry,
) error {
	if drv.RawDB() == nil || len(det.Columns) == 0 {
		return nil
	}
	dialect := drv.Dialect()
	tblIdent := qualifyForDiff(dialect, schema, table)
	colNames := make([]string, 0, len(det.Columns))
	quotedCols := make([]string, 0, len(det.Columns))
	for _, c := range det.Columns {
		if c.Generated {
			continue
		}
		colNames = append(colNames, c.Name)
		quotedCols = append(quotedCols, quoteIdentFor(dialect, c.Name))
	}
	if len(colNames) == 0 {
		return nil
	}
	entry.Columns = colNames

	conn, _, err := drv.AcquireConn(ctx, schema)
	if err != nil {
		return err
	}
	defer conn.Close()

	orderClause := ""
	if len(det.PrimaryKeys) > 0 {
		pks := make([]string, len(det.PrimaryKeys))
		for i, pk := range det.PrimaryKeys {
			pks[i] = quoteIdentFor(dialect, pk)
		}
		orderClause = " ORDER BY " + strings.Join(pks, ", ")
	}
	q := fmt.Sprintf("SELECT %s FROM %s%s", strings.Join(quotedCols, ", "), tblIdent, orderClause)
	rows, err := conn.QueryContext(ctx, q)
	if err != nil {
		return fmt.Errorf("%s: %w", i18n.T(ctx, "dba.backup_export_tbl_fail", table), err)
	}
	defer rows.Close()

	nCols := len(colNames)
	rawVals := make([]any, nCols)
	ptrs := make([]any, nCols)
	for i := range rawVals {
		ptrs[i] = &rawVals[i]
	}

	var captured int64
	for rows.Next() {
		if captured >= maxRemainingRows {
			return fmt.Errorf("%s", i18n.T(ctx, "dba.backup_sql_row_limit", MaxLogicalBackupRows))
		}
		if err := rows.Scan(ptrs...); err != nil {
			return err
		}
		rec := make([]BackupCell, nCols)
		for i, v := range rawVals {
			rec[i] = encodeBackupCell(v)
		}
		entry.Rows = append(entry.Rows, rec)
		captured++
	}
	return rows.Err()
}

func encodeBackupCell(v any) BackupCell {
	if v == nil {
		return BackupCell{Kind: "null", Val: nil}
	}
	switch t := v.(type) {
	case int64:
		return BackupCell{Kind: "int64", Val: strconv.FormatInt(t, 10)}
	case int32:
		return BackupCell{Kind: "int64", Val: strconv.FormatInt(int64(t), 10)}
	case int:
		return BackupCell{Kind: "int64", Val: strconv.Itoa(t)}
	case uint64:
		return BackupCell{Kind: "int64", Val: strconv.FormatUint(t, 10)}
	case float64:
		return BackupCell{Kind: "float64", Val: t}
	case float32:
		return BackupCell{Kind: "float64", Val: float64(t)}
	case bool:
		return BackupCell{Kind: "bool", Val: t}
	case []byte:
		return BackupCell{Kind: "bytes", Val: hex.EncodeToString(t)}
	case time.Time:
		return BackupCell{Kind: "string", Val: t.UTC().Format(time.RFC3339Nano)}
	default:
		return BackupCell{Kind: "string", Val: fmt.Sprint(t)}
	}
}

func decodeBackupCell(c BackupCell) any {
	switch c.Kind {
	case "null":
		return nil
	case "int64":
		if n, err := strconv.ParseInt(fmt.Sprint(c.Val), 10, 64); err == nil {
			return n
		}
		return fmt.Sprint(c.Val)
	case "float64":
		return c.Val
	case "bool":
		return c.Val
	case "bytes":
		if b, err := hex.DecodeString(fmt.Sprint(c.Val)); err == nil {
			return b
		}
		return []byte(fmt.Sprint(c.Val))
	default:
		if c.Val == nil {
			return nil
		}
		return fmt.Sprint(c.Val)
	}
}

func populateMongoBackupEntry(
	ctx context.Context,
	drv driver.DBDriver,
	dbName, collName string,
	includeData bool,
	maxRemainingRows int64,
	entry *BackupTableEntry,
) error {
	md, ok := drv.(*driver.MongoDriver)
	if !ok {
		return fmt.Errorf("%s", i18n.T(ctx, "dba.mongo_not_driver"))
	}
	db := md.Client().Database(dbName)

	// Capture collection options from listCollections
	cur, err := db.RunCommandCursor(ctx, bson.D{
		{Key: "listCollections", Value: 1},
		{Key: "filter", Value: bson.D{{Key: "name", Value: collName}}},
	})
	if err == nil {
		if cur.Next(ctx) {
			if rawOpts := cur.Current.Lookup("options"); rawOpts.Type == bson.TypeEmbeddedDocument {
				if ejson, eerr := bson.MarshalExtJSON(rawOpts.Document(), true, false); eerr == nil {
					entry.MongoOptionsJSON = string(ejson)
				}
			}
		}
		cur.Close(ctx)
	}

	// Capture index specs
	idxCur, err := db.Collection(collName).Indexes().List(ctx)
	if err == nil {
		for idxCur.Next(ctx) {
			if ejson, eerr := bson.MarshalExtJSON(idxCur.Current, true, false); eerr == nil {
				entry.MongoIndexesJSON = append(entry.MongoIndexesJSON, string(ejson))
			}
		}
		idxCur.Close(ctx)
	}

	if includeData {
		dCur, err := db.Collection(collName).Find(ctx, bson.D{})
		if err != nil {
			return err
		}
		defer dCur.Close(ctx)
		var captured int64
		for dCur.Next(ctx) {
			if captured >= maxRemainingRows {
				return fmt.Errorf("%s", i18n.T(ctx, "dba.restore_mongo_doc_limit", MaxLogicalBackupRows))
			}
			ej, err := driver.BSONRawToCanonicalEJSON(dCur.Current)
			if err != nil {
				return err
			}
			entry.DocsEJSON = append(entry.DocsEJSON, ej)
			captured++
		}
		if err := dCur.Err(); err != nil {
			return err
		}
	}
	return nil
}

func restoreSQLBundle(
	ctx context.Context,
	drv driver.DBDriver,
	bundle *LogicalBackupBundle,
	dstSchema string,
	overwrite bool,
	rep *jobs.Reporter,
) (*LogicalRestoreResult, error) {
	dialect := drv.Dialect()
	if dialect.IsMySQLFamily() && strings.TrimSpace(dstSchema) != "" && drv.RawDB() != nil {
		if _, err := drv.RawDB().ExecContext(ctx, fmt.Sprintf("CREATE DATABASE IF NOT EXISTS %s;", quoteIdentFor(dialect, dstSchema))); err != nil {
			return nil, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.restore_create_db_fail", dstSchema), err)
		}
	}
	conn, _, err := drv.AcquireConn(ctx, dstSchema)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if dialect == driver.DialectPostgres && strings.TrimSpace(dstSchema) != "" && dstSchema != "public" {
		if _, err := conn.ExecContext(ctx, fmt.Sprintf("CREATE SCHEMA IF NOT EXISTS %s;", quoteIdentFor(dialect, dstSchema))); err != nil {
			return nil, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.restore_create_schema_fail", dstSchema), err)
		}
	}

	// Disable FK checks on MySQL/SQLite during restore so table load order cannot block data loading.
	switch {
	case dialect.IsMySQLFamily():
		_, _ = conn.ExecContext(ctx, "SET FOREIGN_KEY_CHECKS = 0")
		defer func() { _, _ = conn.ExecContext(context.Background(), "SET FOREIGN_KEY_CHECKS = 1") }()
	case dialect == driver.DialectSQLite:
		_, _ = conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF")
		defer func() { _, _ = conn.ExecContext(context.Background(), "PRAGMA foreign_keys = ON") }()
	}

	if overwrite {
		// Drop triggers -> views -> tables (reverse order) before recreating
		for _, tr := range bundle.Triggers {
			dropStmt := buildDropTriggerSQL(dialect, dstSchema, tr.Table, tr.Name)
			if _, derr := conn.ExecContext(ctx, dropStmt); derr != nil {
				return nil, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.restore_drop_trigger_fail", tr.Name), derr)
			}
		}
		for _, vw := range bundle.Views {
			if _, derr := conn.ExecContext(ctx, fmt.Sprintf("DROP VIEW IF EXISTS %s;", qualifyForDiff(dialect, dstSchema, vw.Name))); derr != nil {
				return nil, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.restore_drop_view_fail", vw.Name), derr)
			}
		}
		for i := len(bundle.Tables) - 1; i >= 0; i-- {
			tbl := bundle.Tables[i]
			dropStmt := fmt.Sprintf("DROP TABLE IF EXISTS %s;", qualifyForDiff(dialect, dstSchema, tbl.Name))
			if dialect == driver.DialectPostgres {
				dropStmt = fmt.Sprintf("DROP TABLE IF EXISTS %s CASCADE;", qualifyForDiff(dialect, dstSchema, tbl.Name))
			}
			if _, derr := conn.ExecContext(ctx, dropStmt); derr != nil {
				return nil, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.restore_drop_table_fail", tbl.Name), derr)
			}
		}
	}

	orderedTables := sortTablesByFKDependencies(bundle.Tables)
	res := &LogicalRestoreResult{TargetSchema: dstSchema}
	total := len(orderedTables) + len(bundle.Views) + len(bundle.Triggers)
	stepDone := 0

	// 1. Create tables & secondary indexes
	for _, tbl := range orderedTables {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		stepDone++
		if rep != nil {
			rep.Log(i18n.T(ctx, "dba.restore_table_progress", tbl.Name, stepDone, max(1, total)))
			rep.SetProgress(float64(stepDone)/float64(max(1, total)), int64(stepDone), int64(total))
		}

		snap := tableSnapshot{detail: &tbl.Detail, createTableSQL: tbl.CreateSQL}
		steps := buildCreateTableForwardStepsWithLocale(i18n.FromContext(ctx), dialect, dstSchema, snap)
		for _, st := range steps {
			execStmt := st.Statement
			if dialect == driver.DialectPostgres && bundle.SourceSchema != dstSchema {
				execStmt = rewriteSchemaQualifier(execStmt, dialect, bundle.SourceSchema, dstSchema)
			}
			if _, err := conn.ExecContext(ctx, execStmt); err != nil {
				return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.restore_create_obj_fail", tbl.Name, err, execStmt))
			}
		}

		// SQLite CreateSQL from sqlite_schema includes table only; restore secondary indexes explicitly.
		if dialect == driver.DialectSQLite {
			for _, ix := range tbl.Detail.Indexes {
				if !isSecondaryDiffIndex(ix) {
					continue
				}
				idxStmt, _, _ := buildAddIndexSQL(dialect, dstSchema, tbl.Name, ix.Name, ix)
				if _, err := conn.ExecContext(ctx, idxStmt); err != nil {
					return nil, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.restore_sqlite_idx_fail", tbl.Name, ix.Name), err)
				}
			}
		}

		res.RestoredTables++

		// 2. Restore rows inside a transaction
		if len(tbl.Rows) > 0 && len(tbl.Columns) > 0 {
			inserted, ierr := insertRestoredSQLRows(ctx, conn, dialect, dstSchema, tbl)
			if ierr != nil {
				return nil, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.restore_rows_fail", tbl.Name), ierr)
			}
			res.RestoredRows += inserted
		}
	}

	// Reset PG sequences & restore PG foreign keys
	if dialect == driver.DialectPostgres {
		for _, tbl := range orderedTables {
			for _, c := range tbl.Detail.Columns {
				if c.PrimaryKey && (strings.Contains(strings.ToLower(c.DefaultVal), "nextval") || c.AutoIncrement) {
					qTbl := qualifyForDiff(dialect, dstSchema, tbl.Name)
					qCol := quoteIdentFor(dialect, c.Name)
					_, _ = conn.ExecContext(ctx, fmt.Sprintf(
						`SELECT CASE WHEN (SELECT MAX(%s) FROM %s) IS NULL THEN setval(pg_get_serial_sequence('%s', '%s'), 1, false) ELSE setval(pg_get_serial_sequence('%s', '%s'), (SELECT MAX(%s) FROM %s), true) END`,
						qCol, qTbl,
						strings.ReplaceAll(qTbl, "'", "''"),
						strings.ReplaceAll(c.Name, "'", "''"),
						strings.ReplaceAll(qTbl, "'", "''"),
						strings.ReplaceAll(c.Name, "'", "''"),
						qCol, qTbl,
					))
				}
			}
			for _, fk := range tbl.Detail.ForeignKeys {
				if len(fk.Columns) == 0 || len(fk.RefColumns) == 0 || fk.RefTable == "" {
					continue
				}
				cols := make([]string, len(fk.Columns))
				for i, c := range fk.Columns {
					cols[i] = quoteIdentFor(dialect, c)
				}
				refCols := make([]string, len(fk.RefColumns))
				for i, c := range fk.RefColumns {
					refCols[i] = quoteIdentFor(dialect, c)
				}
				fkStmt := fmt.Sprintf("ALTER TABLE %s ADD FOREIGN KEY (%s) REFERENCES %s (%s)",
					qualifyForDiff(dialect, dstSchema, tbl.Name),
					strings.Join(cols, ", "),
					qualifyForDiff(dialect, dstSchema, fk.RefTable),
					strings.Join(refCols, ", "),
				)
				if fk.OnDelete != "" && strings.ToUpper(fk.OnDelete) != "NO ACTION" {
					fkStmt += " ON DELETE " + strings.ToUpper(fk.OnDelete)
				}
				if fk.OnUpdate != "" && strings.ToUpper(fk.OnUpdate) != "NO ACTION" {
					fkStmt += " ON UPDATE " + strings.ToUpper(fk.OnUpdate)
				}
				if _, ferr := conn.ExecContext(ctx, fkStmt+";"); ferr != nil {
					return nil, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.restore_fk_fail", tbl.Name), ferr)
				}
			}
		}
	}

	// 3. Restore views (ordered so dependent views follow base views when possible)
	orderedViews := sortViewsForRestore(bundle.Views)
	for _, vw := range orderedViews {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		stmt := vw.CreateSQL
		if bundle.SourceSchema != "" && dstSchema != "" && bundle.SourceSchema != dstSchema {
			if dialect == driver.DialectSQLite {
				stmt = rewriteSQLiteCreateHeader(stmt, "VIEW", dstSchema, vw.Name)
			} else {
				stmt = rewriteSchemaQualifier(stmt, dialect, bundle.SourceSchema, dstSchema)
			}
		}
		if _, err := conn.ExecContext(ctx, ensureSemi(stmt)); err != nil {
			return nil, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.restore_view_fail", vw.Name), err)
		}
		res.RestoredViews++
		stepDone++
	}

	// 4. Restore triggers
	for _, tr := range bundle.Triggers {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		stmt := tr.CreateSQL
		if bundle.SourceSchema != "" && dstSchema != "" && bundle.SourceSchema != dstSchema {
			if dialect == driver.DialectSQLite {
				stmt = rewriteSQLiteCreateHeader(stmt, "TRIGGER", dstSchema, tr.Name)
			} else {
				stmt = rewriteSchemaQualifier(stmt, dialect, bundle.SourceSchema, dstSchema)
			}
		}
		if _, err := conn.ExecContext(ctx, ensureSemi(stmt)); err != nil {
			return nil, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.restore_trigger_fail", tr.Name), err)
		}
		res.RestoredTriggers++
		stepDone++
	}

	return res, nil
}

func insertRestoredSQLRows(ctx context.Context, conn *sql.Conn, dialect driver.Dialect, dstSchema string, tbl BackupTableEntry) (int64, error) {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	tblIdent := qualifyForDiff(dialect, dstSchema, tbl.Name)
	qCols := make([]string, len(tbl.Columns))
	ph := make([]string, len(tbl.Columns))
	for i, c := range tbl.Columns {
		qCols[i] = quoteIdentFor(dialect, c)
		if dialect == driver.DialectPostgres {
			ph[i] = fmt.Sprintf("$%d", i+1)
		} else {
			ph[i] = "?"
		}
	}
	q := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)", tblIdent, strings.Join(qCols, ", "), strings.Join(ph, ", "))
	stmt, err := tx.PrepareContext(ctx, q)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()

	var inserted int64
	args := make([]any, len(tbl.Columns))
	for _, row := range tbl.Rows {
		for i := range tbl.Columns {
			if i < len(row) {
				args[i] = decodeBackupCell(row[i])
			} else {
				args[i] = nil
			}
		}
		if _, err := stmt.ExecContext(ctx, args...); err != nil {
			return 0, err
		}
		inserted++
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	committed = true
	return inserted, nil
}

func restoreMongoBundle(
	ctx context.Context,
	drv driver.DBDriver,
	bundle *LogicalBackupBundle,
	dstDB string,
	overwrite bool,
	rep *jobs.Reporter,
) (*LogicalRestoreResult, error) {
	md, ok := drv.(*driver.MongoDriver)
	if !ok {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.mongo_not_driver"))
	}
	db := md.Client().Database(dstDB)
	res := &LogicalRestoreResult{TargetSchema: dstDB}

	total := len(bundle.Tables)
	for idx, tbl := range bundle.Tables {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if rep != nil {
			rep.Log(i18n.T(ctx, "dba.restore_mongo_progress", dstDB, tbl.Name, idx+1, total))
			rep.SetProgress(float64(idx+1)/float64(max(1, total)), int64(idx+1), int64(total))
		}
		if overwrite {
			_ = db.Collection(tbl.Name).Drop(ctx)
		}

		createCmd := bson.D{{Key: "create", Value: tbl.Name}}
		if strings.TrimSpace(tbl.MongoOptionsJSON) != "" {
			var optsDoc bson.D
			if err := bson.UnmarshalExtJSON([]byte(tbl.MongoOptionsJSON), true, &optsDoc); err == nil {
				for _, elem := range optsDoc {
					createCmd = append(createCmd, elem)
				}
			}
		}
		if err := db.RunCommand(ctx, createCmd).Err(); err != nil {
			// If collection already exists cleanly when !overwrite, only fail if error isn't NamespaceExists
			if !strings.Contains(err.Error(), "NamespaceExists") && !strings.Contains(err.Error(), "already exists") {
				return nil, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.restore_mongo_create_fail", tbl.Name), err)
			}
		}

		// Insert lossless EJSON documents
		if len(tbl.DocsEJSON) > 0 {
			coll := db.Collection(tbl.Name)
			const batchSize = 500
			for start := 0; start < len(tbl.DocsEJSON); start += batchSize {
				end := start + batchSize
				if end > len(tbl.DocsEJSON) {
					end = len(tbl.DocsEJSON)
				}
				docs := make([]any, 0, end-start)
				for _, ej := range tbl.DocsEJSON[start:end] {
					var rawDoc bson.Raw
					if err := bson.UnmarshalExtJSON([]byte(ej), true, &rawDoc); err != nil {
						return nil, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.restore_mongo_parse_ejson_fail", tbl.Name), err)
					}
					docs = append(docs, rawDoc)
				}
				insRes, err := coll.InsertMany(ctx, docs, options.InsertMany().SetOrdered(true))
				if err != nil {
					return nil, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.restore_mongo_insert_fail", tbl.Name), err)
				}
				if insRes != nil {
					res.RestoredRows += int64(len(insRes.InsertedIDs))
				}
			}
		}

		// Restore secondary indexes
		var idxSpecs []bson.D
		for _, idxEJSON := range tbl.MongoIndexesJSON {
			var idxDoc bson.D
			if err := bson.UnmarshalExtJSON([]byte(idxEJSON), true, &idxDoc); err != nil {
				continue
			}
			var idxName string
			cleaned := make(bson.D, 0, len(idxDoc))
			for _, elem := range idxDoc {
				if elem.Key == "name" {
					idxName = fmt.Sprint(elem.Value)
				}
				if elem.Key == "ns" || elem.Key == "v" {
					continue
				}
				cleaned = append(cleaned, elem)
			}
			if idxName == "_id_" {
				continue
			}
			idxSpecs = append(idxSpecs, cleaned)
		}
		if len(idxSpecs) > 0 {
			cmd := bson.D{
				{Key: "createIndexes", Value: tbl.Name},
				{Key: "indexes", Value: idxSpecs},
			}
			if err := db.RunCommand(ctx, cmd).Err(); err != nil {
				return nil, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.restore_mongo_index_fail", tbl.Name), err)
			}
		}

		res.RestoredTables++
	}
	return res, nil
}

func sortTablesByFKDependencies(tables []BackupTableEntry) []BackupTableEntry {
	if len(tables) <= 1 {
		return tables
	}
	byName := make(map[string]BackupTableEntry, len(tables))
	for _, t := range tables {
		byName[t.Name] = t
	}
	visited := make(map[string]bool, len(tables))
	ordered := make([]BackupTableEntry, 0, len(tables))
	var visit func(name string)
	visit = func(name string) {
		if visited[name] {
			return
		}
		visited[name] = true
		t, ok := byName[name]
		if !ok {
			return
		}
		for _, fk := range t.Detail.ForeignKeys {
			if fk.RefTable != "" && fk.RefTable != name {
				visit(fk.RefTable)
			}
		}
		ordered = append(ordered, t)
	}
	for _, t := range tables {
		visit(t.Name)
	}
	return ordered
}

func sortViewsForRestore(views []BackupViewEntry) []BackupViewEntry {
	if len(views) <= 1 {
		return views
	}
	byName := make(map[string]BackupViewEntry, len(views))
	for _, v := range views {
		byName[v.Name] = v
	}
	visited := make(map[string]bool, len(views))
	ordered := make([]BackupViewEntry, 0, len(views))
	var visit func(name string)
	visit = func(name string) {
		if visited[name] {
			return
		}
		visited[name] = true
		v, ok := byName[name]
		if !ok {
			return
		}
		lowerBody := strings.ToLower(v.Body + " " + v.CreateSQL)
		for _, other := range views {
			if other.Name != name && strings.Contains(lowerBody, strings.ToLower(other.Name)) {
				visit(other.Name)
			}
		}
		ordered = append(ordered, v)
	}
	for _, v := range views {
		visit(v.Name)
	}
	return ordered
}

// MarshalBackupJSON serializes a LogicalBackupBundle to JSON bytes.
func MarshalBackupJSON(b *LogicalBackupBundle) (string, error) {
	raw, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// UnmarshalBackupJSON parses and validates a LogicalBackupBundle JSON string.
func UnmarshalBackupJSON(raw string) (*LogicalBackupBundle, error) {
	return UnmarshalBackupJSONWithLocale(raw, i18n.LocaleEN)
}

// UnmarshalBackupJSONWithLocale parses and validates a LogicalBackupBundle JSON string, returning localized errors in loc.
func UnmarshalBackupJSONWithLocale(raw string, loc i18n.Locale) (*LogicalBackupBundle, error) {
	var b LogicalBackupBundle
	if err := json.Unmarshal([]byte(raw), &b); err != nil {
		return nil, fmt.Errorf("%s: %w", i18n.TLocale(loc, "dba.backup_parse_json_fail"), err)
	}
	if b.Format != "tablefold-logical-backup/v1" {
		return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.backup_unsupported_format", b.Format))
	}
	return &b, nil
}

func buildDropTriggerSQL(dialect driver.Dialect, schema, table, triggerName string) string {
	if dialect == driver.DialectPostgres && strings.TrimSpace(table) != "" {
		return fmt.Sprintf("DROP TRIGGER IF EXISTS %s ON %s;", quoteIdentFor(dialect, triggerName), qualifyForDiff(dialect, schema, table))
	}
	return fmt.Sprintf("DROP TRIGGER IF EXISTS %s;", qualifyForDiff(dialect, schema, triggerName))
}
