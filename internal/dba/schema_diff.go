package dba

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/i18n"
	"github.com/haloka/TableFold/internal/jobs"
	"github.com/haloka/TableFold/internal/metadata"
	"github.com/haloka/TableFold/internal/sharding"
)

// SchemaDiffIgnore configures schema normalization & de-noising rules.
type SchemaDiffIgnore struct {
	AutoIncrement bool `json:"autoIncrement"`
	Comments      bool `json:"comments"`
	Collation     bool `json:"collation"`
	FoldShards    bool `json:"foldShards"`
}

// SchemaDiffRequest specifies source & target connections/schemas to compare.
type SchemaDiffRequest struct {
	SourceConnID string           `json:"sourceConnId"`
	SourceSchema string           `json:"sourceSchema"`
	TargetConnID string           `json:"targetConnId"`
	TargetSchema string           `json:"targetSchema"`
	ScopeGroup   string           `json:"scopeGroup,omitempty"`
	Ignore       SchemaDiffIgnore `json:"ignore"`
}

// DiffPlanStep embeds PlanStep plus dependency-ordering Phase (10=drop deps, 20=create tables, 30=alter tables, 40=create indexes, 50=create views/triggers, 60=drop tables).
type DiffPlanStep struct {
	Phase     int       `json:"phase"`
	Title     string    `json:"title"`
	Statement string    `json:"statement"`
	Lock      LockLevel `json:"lock"`
	OutsideTx bool      `json:"outsideTx,omitempty"`
}

// SchemaDiffEntry represents one logical difference item with both Forward and Rollback step templates.
type SchemaDiffEntry struct {
	ID              string         `json:"id"`
	ObjectKind      string         `json:"objectKind"` // "table" | "column" | "index" | "view" | "trigger"
	ObjectName      string         `json:"objectName"`
	TableName       string         `json:"tableName,omitempty"`
	Action          string         `json:"action"` // "add" | "modify" | "drop"
	Destructive     bool           `json:"destructive"`
	DefaultSelected bool           `json:"defaultSelected"`
	Summary         string         `json:"summary"`
	SourceDDL       string         `json:"sourceDdl,omitempty"`
	TargetDDL       string         `json:"targetDdl,omitempty"`
	ForwardSteps    []DiffPlanStep `json:"forwardSteps,omitempty"`
	RollbackSteps   []DiffPlanStep `json:"rollbackSteps,omitempty"`
}

// SchemaDiffReport bundles all structural differences and summary counters between Source and Target.
type SchemaDiffReport struct {
	DiffID           string            `json:"diffId"`
	Engine           driver.Dialect    `json:"engine"`
	SourceConnID     string            `json:"sourceConnId"`
	SourceConnName   string            `json:"sourceConnName"`
	SourceSchema     string            `json:"sourceSchema"`
	TargetConnID     string            `json:"targetConnId"`
	TargetConnName   string            `json:"targetConnName"`
	TargetSchema     string            `json:"targetSchema"`
	TargetScope      string            `json:"targetScope,omitempty"`
	TargetEnv        driver.EnvTag     `json:"targetEnv"`
	AddedCount       int               `json:"addedCount"`
	ModifiedCount    int               `json:"modifiedCount"`
	DroppedCount     int               `json:"droppedCount"`
	DestructiveCount int               `json:"destructiveCount"`
	IdenticalCount   int               `json:"identicalCount"`
	DurationMs       int64             `json:"durationMs"`
	Entries          []SchemaDiffEntry `json:"entries"`
}

type schemaObjectModel struct {
	tables   map[string]tableSnapshot
	views    map[string]viewSnapshot
	triggers map[string]triggerSnapshot
}

type tableSnapshot struct {
	detail         *driver.TableDetail
	createTableSQL string
}

type viewSnapshot struct {
	name   string
	schema string
	body   string
	rawSQL string
}

type triggerSnapshot struct {
	key    string
	name   string
	table  string
	schema string
	timing string
	event  string
	body   string
	rawSQL string
}

var (
	rePGTypeCast         = regexp.MustCompile(`::[A-Za-z_][A-Za-z0-9_ \[\]]*$`)
	reMultiSpace         = regexp.MustCompile(`\s+`)
	reMySQLAutoIncOpt    = regexp.MustCompile(`(?i)\s+AUTO_INCREMENT=\d+`)
	reMySQLCommentOpt    = regexp.MustCompile(`(?i)\s+COMMENT\s*='(?:''|[^'])*'`)
	reMySQLOnUpdate      = regexp.MustCompile(`(?i)\bon\s+update\s+current_timestamp(?:\s*\(\s*\d*\s*\))?`)
	reTemporalFunc       = regexp.MustCompile(`(?i)^(?:CURRENT_TIMESTAMP(?:\s*\(\s*\d*\s*\))?|NOW\s*\(\s*\d*\s*\)|LOCALTIME(?:\s*\(\s*\d*\s*\))?|LOCALTIMESTAMP(?:\s*\(\s*\d*\s*\))?)$`)
	reNumericLiteral     = regexp.MustCompile(`^[+-]?(?:\d+(?:\.\d+)?|\.\d+)(?:[eE][+-]?\d+)?$`)
	reBitLiteral         = regexp.MustCompile(`^[bB]'[01]+'$`)
	reSQLiteCreateHeader = regexp.MustCompile(`(?is)^\s*CREATE\s+(?:(?:TEMP|TEMPORARY)\s+)?(TABLE|VIEW|TRIGGER)\s+(?:IF\s+NOT\s+EXISTS\s+)?(?:"(?:""|[^"])+"|\x60(?:\x60\x60|[^\x60])+\x60|\[[^\]]+\]|[A-Za-z_][A-Za-z0-9_$]*)(?:\s*\.\s*(?:"(?:""|[^"])+"|\x60(?:\x60\x60|[^\x60])+\x60|\[[^\]]+\]|[A-Za-z_][A-Za-z0-9_$]*))?`)
	reMySQLCreateTable   = regexp.MustCompile(`(?is)^\s*CREATE\s+(?:TEMPORARY\s+)?TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?(?:\x60(?:\x60\x60|[^\x60])+\x60|[A-Za-z_][A-Za-z0-9_$]*)(?:\s*\.\s*(?:\x60(?:\x60\x60|[^\x60])+\x60|[A-Za-z_][A-Za-z0-9_$]*))?`)
)

// NormalizeTypeForDiff maps dialect-specific aliases (int(11)->int, character varying->varchar) into canonical form.
func NormalizeTypeForDiff(dialect driver.Dialect, rawType string) string {
	t := strings.ToLower(strings.TrimSpace(reMultiSpace.ReplaceAllString(rawType, " ")))
	switch {
	case dialect.IsMySQLFamily():
		t = strings.ReplaceAll(t, "utf8mb3", "utf8")
		switch t {
		case "int(11)", "integer":
			return "int"
		case "int(10) unsigned", "integer unsigned":
			return "int unsigned"
		case "bigint(20)":
			return "bigint"
		case "bigint(20) unsigned":
			return "bigint unsigned"
		case "smallint(6)":
			return "smallint"
		case "tinyint(4)":
			return "tinyint"
		}
		return t
	case dialect == driver.DialectPostgres:
		t = strings.ReplaceAll(t, "character varying", "varchar")
		t = strings.ReplaceAll(t, "timestamp without time zone", "timestamp")
		t = strings.ReplaceAll(t, "timestamp with time zone", "timestamptz")
		t = strings.ReplaceAll(t, "double precision", "float8")
		if t == "integer" || t == "int4" {
			return "int"
		}
		if t == "int8" {
			return "bigint"
		}
		if t == "int2" {
			return "smallint"
		}
		if t == "boolean" {
			return "bool"
		}
		return t
	default:
		return strings.ToUpper(t)
	}
}

// NormalizeDefaultForDiff removes redundant PG type casts and outer wrapping parens on default expressions.
func NormalizeDefaultForDiff(dialect driver.Dialect, rawDef string) string {
	d := strings.TrimSpace(rawDef)
	if d == "" {
		return ""
	}
	if dialect == driver.DialectPostgres {
		d = rePGTypeCast.ReplaceAllString(d, "")
	}
	for strings.HasPrefix(d, "(") && strings.HasSuffix(d, ")") {
		inner := strings.TrimSpace(d[1 : len(d)-1])
		if inner == "" {
			break
		}
		d = inner
	}
	return d
}

// RunSchemaDiff compares Source and Target databases (read-only) and produces forward + rollback diff entries.
func RunSchemaDiff(
	ctx context.Context,
	srcDrv driver.DBDriver,
	dstDrv driver.DBDriver,
	srcRules []sharding.Rule,
	dstRules []sharding.Rule,
	req SchemaDiffRequest,
	rep *jobs.Reporter,
) (*SchemaDiffReport, error) {
	loc := i18n.FromContext(ctx)
	if srcDrv.Dialect() != dstDrv.Dialect() && !(srcDrv.Dialect().IsMySQLFamily() && dstDrv.Dialect().IsMySQLFamily()) {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.sdiff_same_engine_only", srcDrv.Dialect(), dstDrv.Dialect()))
	}

	start := time.Now()
	dialect := dstDrv.Dialect()
	srcSchema := normalizeDiffSchema(dialect, req.SourceSchema, srcDrv.Profile().Database)
	dstSchema := normalizeDiffSchema(dialect, req.TargetSchema, dstDrv.Profile().Database)

	if rep != nil {
		rep.Log(i18n.T(ctx, "dba.sdiff_collecting_log", srcDrv.Profile().Name, srcSchema, dstDrv.Profile().Name, dstSchema))
		rep.SetProgress(0.15, 1, 5)
	}

	srcModel, err := loadSchemaObjectModel(ctx, srcDrv, srcSchema, srcRules, req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.sdiff_read_src_fail"), err)
	}
	if rep != nil {
		rep.SetProgress(0.55, 3, 5)
	}
	dstModel, err := loadSchemaObjectModel(ctx, dstDrv, dstSchema, dstRules, req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.sdiff_read_dst_fail"), err)
	}
	if rep != nil {
		rep.Log(i18n.T(ctx, "dba.sdiff_comparing_log"))
		rep.SetProgress(0.85, 4, 5)
	}

	targetEnv := dstDrv.Profile().Env
	report := &SchemaDiffReport{
		DiffID:         fmt.Sprintf("sdiff-%d", time.Now().UnixNano()),
		Engine:         dialect,
		SourceConnID:   srcDrv.Profile().ID,
		SourceConnName: srcDrv.Profile().Name,
		SourceSchema:   srcSchema,
		TargetConnID:   dstDrv.Profile().ID,
		TargetConnName: dstDrv.Profile().Name,
		TargetSchema:   dstSchema,
		TargetScope:    req.TargetSchema,
		TargetEnv:      targetEnv,
		Entries:        []SchemaDiffEntry{},
	}

	seq := 0
	addEntry := func(e SchemaDiffEntry) {
		seq++
		e.ID = fmt.Sprintf("diff-%03d", seq)
		if targetEnv == driver.EnvProd && e.Destructive {
			e.DefaultSelected = false
		} else {
			e.DefaultSelected = true
		}
		switch e.Action {
		case "add":
			report.AddedCount++
		case "modify":
			report.ModifiedCount++
		case "drop":
			report.DroppedCount++
		}
		if e.Destructive {
			report.DestructiveCount++
		}
		report.Entries = append(report.Entries, e)
	}

	// 1. Compare tables (sorted deterministically)
	tblKeysMap := map[string]bool{}
	for k := range srcModel.tables {
		tblKeysMap[k] = true
	}
	for k := range dstModel.tables {
		tblKeysMap[k] = true
	}
	tblNames := sortedMapKeys(tblKeysMap)

	for _, tbl := range tblNames {
		sTbl, inSrc := srcModel.tables[tbl]
		dTbl, inDst := dstModel.tables[tbl]

		switch {
		case inSrc && !inDst:
			fwd := buildCreateTableForwardStepsWithLocale(loc, dialect, dstSchema, sTbl)
			rbk := []DiffPlanStep{{
				Phase:     60,
				Title:     i18n.T(ctx, "dba.sdiff_rbk_drop_new_tbl", tbl),
				Statement: fmt.Sprintf("DROP TABLE IF EXISTS %s;", qualifyForDiff(dialect, dstSchema, tbl)),
				Lock:      LockExclusiveTable,
			}}
			addEntry(SchemaDiffEntry{
				ObjectKind:    "table",
				ObjectName:    tbl,
				TableName:     tbl,
				Action:        "add",
				Summary:       i18n.T(ctx, "dba.sdiff_sum_add_tbl", tbl, len(sTbl.detail.Columns), len(sTbl.detail.Indexes)),
				SourceDDL:     sTbl.createTableSQL,
				ForwardSteps:  fwd,
				RollbackSteps: rbk,
			})

		case !inSrc && inDst:
			rbk := buildCreateTableForwardStepsWithLocale(loc, dialect, dstSchema, dTbl)
			fwd := []DiffPlanStep{{
				Phase:     60,
				Title:     i18n.T(ctx, "dba.sdiff_fwd_drop_extra_tbl", tbl),
				Statement: fmt.Sprintf("DROP TABLE IF EXISTS %s;", qualifyForDiff(dialect, dstSchema, tbl)),
				Lock:      LockExclusiveTable,
			}}
			addEntry(SchemaDiffEntry{
				ObjectKind:    "table",
				ObjectName:    tbl,
				TableName:     tbl,
				Action:        "drop",
				Destructive:   true,
				Summary:       i18n.T(ctx, "dba.sdiff_sum_drop_tbl", tbl),
				TargetDDL:     dTbl.createTableSQL,
				ForwardSteps:  fwd,
				RollbackSteps: rbk,
			})

		default:
			beforeCount := len(report.Entries)
			diffExistingTableWithLocale(loc, dialect, dstSchema, tbl, sTbl, dTbl, req.Ignore, addEntry)
			if len(report.Entries) == beforeCount {
				report.IdenticalCount++
			}
		}
	}

	// 2. Compare Views
	viewKeysMap := map[string]bool{}
	for k := range srcModel.views {
		viewKeysMap[k] = true
	}
	for k := range dstModel.views {
		viewKeysMap[k] = true
	}
	for _, v := range sortedMapKeys(viewKeysMap) {
		sView, inSrc := srcModel.views[v]
		dView, inDst := dstModel.views[v]
		qView := qualifyForDiff(dialect, dstSchema, v)
		sRenderedForDst := ""
		sDisplay := ""
		if inSrc {
			sRenderedForDst = renderViewCreateSQL(dialect, dstSchema, sView)
			sDisplay = renderViewCreateSQL(dialect, srcSchema, sView)
		}
		dDisplay := ""
		if inDst {
			dDisplay = renderViewCreateSQL(dialect, dstSchema, dView)
		}
		switch {
		case inSrc && !inDst:
			addEntry(SchemaDiffEntry{
				ObjectKind: "view",
				ObjectName: v,
				Action:     "add",
				Summary:    i18n.T(ctx, "dba.sdiff_sum_add_view", v),
				SourceDDL:  sDisplay,
				ForwardSteps: []DiffPlanStep{{
					Phase:     50,
					Title:     i18n.T(ctx, "dba.sdiff_step_create_view", v),
					Statement: ensureSemi(sRenderedForDst),
					Lock:      LockMetadata,
				}},
				RollbackSteps: []DiffPlanStep{{
					Phase:     10,
					Title:     i18n.T(ctx, "dba.sdiff_step_rbk_drop_view", v),
					Statement: fmt.Sprintf("DROP VIEW IF EXISTS %s;", qView),
					Lock:      LockMetadata,
				}},
			})
		case !inSrc && inDst:
			addEntry(SchemaDiffEntry{
				ObjectKind: "view",
				ObjectName: v,
				Action:     "drop",
				Summary:    i18n.T(ctx, "dba.sdiff_sum_drop_view", v),
				TargetDDL:  dDisplay,
				ForwardSteps: []DiffPlanStep{{
					Phase:     10,
					Title:     i18n.T(ctx, "dba.sdiff_step_drop_view", v),
					Statement: fmt.Sprintf("DROP VIEW IF EXISTS %s;", qView),
					Lock:      LockMetadata,
				}},
				RollbackSteps: []DiffPlanStep{{
					Phase:     50,
					Title:     i18n.T(ctx, "dba.sdiff_step_rbk_restore_view", v),
					Statement: ensureSemi(dDisplay),
					Lock:      LockMetadata,
				}},
			})
		case normalizeDDLText(sRenderedForDst) != normalizeDDLText(dDisplay):
			// Every statement MUST be standalone: split DROP VIEW (Phase 10) + CREATE VIEW (Phase 50)!
			addEntry(SchemaDiffEntry{
				ObjectKind: "view",
				ObjectName: v,
				Action:     "modify",
				Summary:    i18n.T(ctx, "dba.sdiff_sum_mod_view", v),
				SourceDDL:  sDisplay,
				TargetDDL:  dDisplay,
				ForwardSteps: []DiffPlanStep{
					{Phase: 10, Title: i18n.T(ctx, "dba.sdiff_step_remove_old_view", v), Statement: fmt.Sprintf("DROP VIEW IF EXISTS %s;", qView), Lock: LockMetadata},
					{Phase: 50, Title: i18n.T(ctx, "dba.sdiff_step_recreate_view", v), Statement: ensureSemi(sRenderedForDst), Lock: LockMetadata},
				},
				RollbackSteps: []DiffPlanStep{
					{Phase: 10, Title: i18n.T(ctx, "dba.sdiff_step_rbk_remove_view", v), Statement: fmt.Sprintf("DROP VIEW IF EXISTS %s;", qView), Lock: LockMetadata},
					{Phase: 50, Title: i18n.T(ctx, "dba.sdiff_step_rbk_restore_orig_view", v), Statement: ensureSemi(dDisplay), Lock: LockMetadata},
				},
			})
		default:
			report.IdenticalCount++
		}
	}

	// 3. Compare Triggers
	trigKeysMap := map[string]bool{}
	for k := range srcModel.triggers {
		trigKeysMap[k] = true
	}
	for k := range dstModel.triggers {
		trigKeysMap[k] = true
	}
	for _, trKey := range sortedMapKeys(trigKeysMap) {
		sTr, inSrc := srcModel.triggers[trKey]
		dTr, inDst := dstModel.triggers[trKey]
		trName := sTr.name
		trTable := sTr.table
		if trName == "" {
			trName = dTr.name
			trTable = dTr.table
		}
		objName := trName
		if dialect == driver.DialectPostgres && trTable != "" {
			objName = trTable + "." + trName
		}

		fwdDropStmt := fmt.Sprintf("DROP TRIGGER IF EXISTS %s;", qualifyForDiff(dialect, dstSchema, dTr.name))
		if dialect == driver.DialectPostgres {
			fwdDropStmt = fmt.Sprintf("DROP TRIGGER IF EXISTS %s ON %s;", quoteIdentFor(dialect, dTr.name), qualifyForDiff(dialect, dstSchema, dTr.table))
		}
		rbkDropStmt := fmt.Sprintf("DROP TRIGGER IF EXISTS %s;", qualifyForDiff(dialect, dstSchema, sTr.name))
		if dialect == driver.DialectPostgres {
			rbkDropStmt = fmt.Sprintf("DROP TRIGGER IF EXISTS %s ON %s;", quoteIdentFor(dialect, sTr.name), qualifyForDiff(dialect, dstSchema, sTr.table))
		}

		sRenderedForDst := ""
		sDisplay := ""
		if inSrc {
			sRenderedForDst = renderTriggerCreateSQL(dialect, dstSchema, sTr)
			sDisplay = renderTriggerCreateSQL(dialect, srcSchema, sTr)
		}
		dDisplay := ""
		if inDst {
			dDisplay = renderTriggerCreateSQL(dialect, dstSchema, dTr)
		}

		switch {
		case inSrc && !inDst:
			addEntry(SchemaDiffEntry{
				ObjectKind: "trigger",
				ObjectName: objName,
				TableName:  sTr.table,
				Action:     "add",
				Summary:    i18n.T(ctx, "dba.sdiff_sum_add_trig", objName),
				SourceDDL:  sDisplay,
				ForwardSteps: []DiffPlanStep{{
					Phase:     50,
					Title:     i18n.T(ctx, "dba.sdiff_step_create_trig", objName),
					Statement: ensureSemi(sRenderedForDst),
					Lock:      LockMetadata,
				}},
				RollbackSteps: []DiffPlanStep{{
					Phase:     10,
					Title:     i18n.T(ctx, "dba.sdiff_step_rbk_drop_trig", objName),
					Statement: rbkDropStmt,
					Lock:      LockMetadata,
				}},
			})
		case !inSrc && inDst:
			addEntry(SchemaDiffEntry{
				ObjectKind: "trigger",
				ObjectName: objName,
				TableName:  dTr.table,
				Action:     "drop",
				Summary:    i18n.T(ctx, "dba.sdiff_sum_drop_trig", objName),
				TargetDDL:  dDisplay,
				ForwardSteps: []DiffPlanStep{{
					Phase:     10,
					Title:     i18n.T(ctx, "dba.sdiff_step_drop_trig", objName),
					Statement: fwdDropStmt,
					Lock:      LockMetadata,
				}},
				RollbackSteps: []DiffPlanStep{{
					Phase:     50,
					Title:     i18n.T(ctx, "dba.sdiff_step_rbk_restore_trig", objName),
					Statement: ensureSemi(dDisplay),
					Lock:      LockMetadata,
				}},
			})
		case normalizeDDLText(sRenderedForDst) != normalizeDDLText(dDisplay):
			addEntry(SchemaDiffEntry{
				ObjectKind: "trigger",
				ObjectName: objName,
				TableName:  sTr.table,
				Action:     "modify",
				Summary:    i18n.T(ctx, "dba.sdiff_sum_mod_trig", objName),
				SourceDDL:  sDisplay,
				TargetDDL:  dDisplay,
				ForwardSteps: []DiffPlanStep{
					{Phase: 10, Title: i18n.T(ctx, "dba.sdiff_step_remove_old_trig", objName), Statement: fwdDropStmt, Lock: LockMetadata},
					{Phase: 50, Title: i18n.T(ctx, "dba.sdiff_step_recreate_trig", objName), Statement: ensureSemi(sRenderedForDst), Lock: LockMetadata},
				},
				RollbackSteps: []DiffPlanStep{
					{Phase: 10, Title: i18n.T(ctx, "dba.sdiff_step_rbk_remove_trig", objName), Statement: rbkDropStmt, Lock: LockMetadata},
					{Phase: 50, Title: i18n.T(ctx, "dba.sdiff_step_rbk_restore_orig_trig", objName), Statement: ensureSemi(dDisplay), Lock: LockMetadata},
				},
			})
		default:
			report.IdenticalCount++
		}
	}

	report.DurationMs = time.Since(start).Milliseconds()
	if rep != nil {
		rep.SetProgress(1, 5, 5)
		rep.Log(i18n.T(ctx, "dba.sdiff_done_log", report.AddedCount, report.ModifiedCount, report.DroppedCount, report.IdenticalCount, report.DurationMs))
	}
	return report, nil
}

func diffExistingTable(
	dialect driver.Dialect,
	dstSchema, tbl string,
	sTbl, dTbl tableSnapshot,
	ignore SchemaDiffIgnore,
	addEntry func(SchemaDiffEntry),
) {
	diffExistingTableWithLocale(i18n.LocaleEN, dialect, dstSchema, tbl, sTbl, dTbl, ignore, addEntry)
}

func diffExistingTableWithLocale(
	loc i18n.Locale,
	dialect driver.Dialect,
	dstSchema, tbl string,
	sTbl, dTbl tableSnapshot,
	ignore SchemaDiffIgnore,
	addEntry func(SchemaDiffEntry),
) {
	sCols := map[string]driver.ColumnMeta{}
	for _, c := range sTbl.detail.Columns {
		sCols[c.Name] = c
	}
	dCols := map[string]driver.ColumnMeta{}
	for _, c := range dTbl.detail.Columns {
		dCols[c.Name] = c
	}

	// Columns: added / dropped / modified
	for _, sc := range sTbl.detail.Columns {
		dc, ok := dCols[sc.Name]
		if !ok {
			addColStmt := buildAddColumnSQL(dialect, dstSchema, tbl, sc)
			dropColStmt := buildDropColumnSQL(dialect, dstSchema, tbl, sc.Name)
			addEntry(SchemaDiffEntry{
				ObjectKind:    "column",
				ObjectName:    tbl + "." + sc.Name,
				TableName:     tbl,
				Action:        "add",
				Summary:       i18n.TLocale(loc, "dba.sdiff_sum_add_col", tbl, sc.Name, sc.Type),
				SourceDDL:     formatColumnSummary(sc),
				ForwardSteps:  []DiffPlanStep{{Phase: 30, Title: i18n.TLocale(loc, "dba.sdiff_step_add_col", tbl, sc.Name), Statement: addColStmt, Lock: LockNone}},
				RollbackSteps: []DiffPlanStep{{Phase: 30, Title: i18n.TLocale(loc, "dba.sdiff_step_rbk_drop_col", tbl, sc.Name), Statement: dropColStmt, Lock: LockMetadata}},
			})
			continue
		}
		if columnsDiffer(dialect, sc, dc, ignore) {
			var fwdStmt, rbkStmt string
			if dialect == driver.DialectPostgres {
				fwdStmt = buildPGModifyColumnSQL(dstSchema, tbl, sc, dc)
				rbkStmt = buildPGModifyColumnSQL(dstSchema, tbl, dc, sc)
			} else {
				fwdStmt = buildModifyColumnSQLWithLocale(loc, dialect, dstSchema, tbl, sc)
				rbkStmt = buildModifyColumnSQLWithLocale(loc, dialect, dstSchema, tbl, dc)
			}
			addEntry(SchemaDiffEntry{
				ObjectKind:    "column",
				ObjectName:    tbl + "." + sc.Name,
				TableName:     tbl,
				Action:        "modify",
				Summary:       i18n.TLocale(loc, "dba.sdiff_sum_mod_col", tbl, sc.Name),
				SourceDDL:     formatColumnSummary(sc),
				TargetDDL:     formatColumnSummary(dc),
				ForwardSteps:  []DiffPlanStep{{Phase: 30, Title: i18n.TLocale(loc, "dba.sdiff_step_mod_col", tbl, sc.Name), Statement: fwdStmt, Lock: LockExclusiveTable}},
				RollbackSteps: []DiffPlanStep{{Phase: 30, Title: i18n.TLocale(loc, "dba.sdiff_step_rbk_mod_col", tbl, sc.Name), Statement: rbkStmt, Lock: LockExclusiveTable}},
			})
		}
	}

	for _, dc := range dTbl.detail.Columns {
		if _, ok := sCols[dc.Name]; !ok {
			addEntry(SchemaDiffEntry{
				ObjectKind:    "column",
				ObjectName:    tbl + "." + dc.Name,
				TableName:     tbl,
				Action:        "drop",
				Destructive:   true,
				Summary:       i18n.TLocale(loc, "dba.sdiff_sum_drop_col", tbl, dc.Name),
				TargetDDL:     formatColumnSummary(dc),
				ForwardSteps:  []DiffPlanStep{{Phase: 30, Title: i18n.TLocale(loc, "dba.sdiff_step_drop_col", tbl, dc.Name), Statement: buildDropColumnSQL(dialect, dstSchema, tbl, dc.Name), Lock: LockExclusiveTable}},
				RollbackSteps: []DiffPlanStep{{Phase: 30, Title: i18n.TLocale(loc, "dba.sdiff_step_rbk_restore_col", tbl, dc.Name), Statement: buildAddColumnSQL(dialect, dstSchema, tbl, dc), Lock: LockNone}},
			})
		}
	}

	// Secondary indexes: skip PRIMARY & sqlite_autoindex_
	sIdxs := map[string]driver.IndexMeta{}
	for _, ix := range sTbl.detail.Indexes {
		if isSecondaryDiffIndex(ix) {
			sIdxs[ix.Name] = ix
		}
	}
	dIdxs := map[string]driver.IndexMeta{}
	for _, ix := range dTbl.detail.Indexes {
		if isSecondaryDiffIndex(ix) {
			dIdxs[ix.Name] = ix
		}
	}

	for _, ixName := range sortedIdxKeys(sIdxs) {
		six := sIdxs[ixName]
		dix, ok := dIdxs[ixName]
		if !ok {
			createStmt, lock, outsideTx := buildAddIndexSQL(dialect, dstSchema, tbl, six.Name, six)
			dropStmt, dOutside := buildDropIndexSQL(dialect, dstSchema, tbl, six.Name)
			addEntry(SchemaDiffEntry{
				ObjectKind:    "index",
				ObjectName:    tbl + "." + six.Name,
				TableName:     tbl,
				Action:        "add",
				Summary:       i18n.TLocale(loc, "dba.sdiff_sum_add_idx", tbl, six.Name, strings.Join(six.Columns, ", ")),
				SourceDDL:     formatIndexSummary(six),
				ForwardSteps:  []DiffPlanStep{{Phase: 40, Title: i18n.TLocale(loc, "dba.sdiff_step_create_idx", tbl, six.Name), Statement: createStmt, Lock: lock, OutsideTx: outsideTx}},
				RollbackSteps: []DiffPlanStep{{Phase: 10, Title: i18n.TLocale(loc, "dba.sdiff_step_rbk_drop_idx", tbl, six.Name), Statement: dropStmt, Lock: LockNone, OutsideTx: dOutside}},
			})
			continue
		}
		if strings.Join(six.Columns, ",") != strings.Join(dix.Columns, ",") || six.Unique != dix.Unique || strings.TrimSpace(six.PartialWhere) != strings.TrimSpace(dix.PartialWhere) {
			fwdCreate, lock, fOut := buildAddIndexSQL(dialect, dstSchema, tbl, six.Name, six)
			fwdDrop, dOut := buildDropIndexSQL(dialect, dstSchema, tbl, six.Name)
			rbkCreate, rLock, rOut := buildAddIndexSQL(dialect, dstSchema, tbl, dix.Name, dix)
			addEntry(SchemaDiffEntry{
				ObjectKind: "index",
				ObjectName: tbl + "." + six.Name,
				TableName:  tbl,
				Action:     "modify",
				Summary:    i18n.TLocale(loc, "dba.sdiff_sum_mod_idx", tbl, six.Name),
				SourceDDL:  formatIndexSummary(six),
				TargetDDL:  formatIndexSummary(dix),
				ForwardSteps: []DiffPlanStep{
					{Phase: 10, Title: i18n.TLocale(loc, "dba.sdiff_step_remove_old_idx", tbl, six.Name), Statement: fwdDrop, Lock: LockNone, OutsideTx: dOut},
					{Phase: 40, Title: i18n.TLocale(loc, "dba.sdiff_step_recreate_idx", tbl, six.Name), Statement: fwdCreate, Lock: lock, OutsideTx: fOut},
				},
				RollbackSteps: []DiffPlanStep{
					{Phase: 10, Title: i18n.TLocale(loc, "dba.sdiff_step_rbk_remove_idx", tbl, dix.Name), Statement: fwdDrop, Lock: LockNone, OutsideTx: dOut},
					{Phase: 40, Title: i18n.TLocale(loc, "dba.sdiff_step_rbk_restore_idx", tbl, dix.Name), Statement: rbkCreate, Lock: rLock, OutsideTx: rOut},
				},
			})
		}
	}

	for _, ixName := range sortedIdxKeys(dIdxs) {
		if _, ok := sIdxs[ixName]; !ok {
			dix := dIdxs[ixName]
			dropStmt, dOut := buildDropIndexSQL(dialect, dstSchema, tbl, dix.Name)
			createStmt, lock, fOut := buildAddIndexSQL(dialect, dstSchema, tbl, dix.Name, dix)
			addEntry(SchemaDiffEntry{
				ObjectKind:    "index",
				ObjectName:    tbl + "." + dix.Name,
				TableName:     tbl,
				Action:        "drop",
				Summary:       i18n.TLocale(loc, "dba.sdiff_sum_drop_idx", tbl, dix.Name),
				TargetDDL:     formatIndexSummary(dix),
				ForwardSteps:  []DiffPlanStep{{Phase: 10, Title: i18n.TLocale(loc, "dba.sdiff_step_drop_idx", tbl, dix.Name), Statement: dropStmt, Lock: LockNone, OutsideTx: dOut}},
				RollbackSteps: []DiffPlanStep{{Phase: 40, Title: i18n.TLocale(loc, "dba.sdiff_step_rbk_recover_idx", tbl, dix.Name), Statement: createStmt, Lock: lock, OutsideTx: fOut}},
			})
		}
	}
}

func columnsDiffer(dialect driver.Dialect, a, b driver.ColumnMeta, ignore SchemaDiffIgnore) bool {
	if NormalizeTypeForDiff(dialect, a.Type) != NormalizeTypeForDiff(dialect, b.Type) {
		return true
	}
	if a.Nullable != b.Nullable {
		return true
	}
	aHasDef := a.HasDefault || a.DefaultVal != ""
	bHasDef := b.HasDefault || b.DefaultVal != ""
	if aHasDef != bHasDef || NormalizeDefaultForDiff(dialect, a.DefaultVal) != NormalizeDefaultForDiff(dialect, b.DefaultVal) {
		return true
	}
	if dialect.IsMySQLFamily() {
		if a.AutoIncrement != b.AutoIncrement {
			return true
		}
		if a.Generated != b.Generated || strings.TrimSpace(a.GenerationExpr) != strings.TrimSpace(b.GenerationExpr) {
			return true
		}
		if extractMySQLOnUpdate(a.Extra) != extractMySQLOnUpdate(b.Extra) {
			return true
		}
		if !ignore.Collation && strings.ToLower(strings.TrimSpace(a.Collation)) != strings.ToLower(strings.TrimSpace(b.Collation)) {
			return true
		}
	}
	if !ignore.Comments && strings.TrimSpace(a.Comment) != strings.TrimSpace(b.Comment) {
		return true
	}
	return false
}

// BuildSchemaDiffPlan compiles selected forward or rollback entries into dependency-ordered single-statement steps.
func BuildSchemaDiffPlan(targetDrv driver.DBDriver, rep *SchemaDiffReport, selectedIDs []string, direction string) (*ChangePlan, error) {
	return BuildSchemaDiffPlanWithLocale(targetDrv, rep, selectedIDs, direction, i18n.LocaleEN)
}

// BuildSchemaDiffPlanWithLocale compiles selected forward or rollback entries localized in loc.
func BuildSchemaDiffPlanWithLocale(targetDrv driver.DBDriver, rep *SchemaDiffReport, selectedIDs []string, direction string, loc i18n.Locale) (*ChangePlan, error) {
	if direction != "rollback" {
		direction = "forward"
	}
	selectedSet := map[string]bool{}
	for _, id := range selectedIDs {
		if strings.TrimSpace(id) != "" {
			selectedSet[strings.TrimSpace(id)] = true
		}
	}
	useExplicit := len(selectedSet) > 0

	var picked []DiffPlanStep
	hasDestructive := false
	for _, e := range rep.Entries {
		include := e.DefaultSelected
		if useExplicit {
			include = selectedSet[e.ID]
		}
		if !include {
			continue
		}
		if direction == "forward" && e.Destructive {
			hasDestructive = true
		}
		if direction == "rollback" && e.Action == "add" && e.ObjectKind == "table" {
			hasDestructive = true
		}
		srcSteps := e.ForwardSteps
		if direction == "rollback" {
			srcSteps = e.RollbackSteps
		}
		picked = append(picked, srcSteps...)
	}
	if len(picked) == 0 {
		return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.sdiff_no_selected_items"))
	}

	// Dependency order: Phase 10 (drop triggers/views/indexes) -> 20 (create tables) -> 30 (alter tables) -> 40 (create indexes) -> 50 (create views/triggers) -> 60 (drop tables)
	sort.SliceStable(picked, func(i, j int) bool {
		return picked[i].Phase < picked[j].Phase
	})

	steps := make([]PlanStep, len(picked))
	var scriptLines []string
	for i, st := range picked {
		stmt := ensureSemi(st.Statement)
		steps[i] = PlanStep{
			Index:     i + 1,
			Title:     st.Title,
			Statement: stmt,
			Lock:      st.Lock,
			OutsideTx: st.OutsideTx,
		}
		scriptLines = append(scriptLines, fmt.Sprintf("-- Step %d [%s]: %s\n%s", i+1, st.Lock, st.Title, stmt))
	}

	risk := RiskHigh
	if hasDestructive {
		risk = RiskDestructive
	}
	env := rep.TargetEnv
	connID := rep.TargetConnID
	if targetDrv != nil {
		env = targetDrv.Profile().Env
		connID = targetDrv.Profile().ID
	}

	dirLabel := i18n.TLocale(loc, "dba.sdiff_dir_forward")
	if direction == "rollback" {
		dirLabel = i18n.TLocale(loc, "dba.sdiff_dir_rollback")
	}

	var warnings []string
	if hasDestructive {
		warnings = append(warnings, i18n.TLocale(loc, "dba.sdiff_destructive_warn"))
	}

	planSchema := rep.TargetSchema
	if strings.TrimSpace(rep.TargetScope) != "" {
		planSchema = strings.TrimSpace(rep.TargetScope)
	}

	return &ChangePlan{
		ConnID:         connID,
		Kind:           "schema_diff_" + direction,
		Schema:         planSchema,
		Engine:         rep.Engine,
		Env:            env,
		Title:          i18n.TLocale(loc, "dba.sdiff_plan_title", dirLabel, rep.SourceSchema, rep.TargetSchema, len(steps)),
		TargetObject:   rep.TargetSchema,
		Risk:           risk,
		ConfirmMode:    ConfirmModeFor(env, risk),
		Warnings:       warnings,
		Steps:          steps,
		CombinedScript: strings.Join(scriptLines, "\n\n"),
	}, nil
}

func buildCreateTableForwardSteps(dialect driver.Dialect, dstSchema string, snap tableSnapshot) []DiffPlanStep {
	return buildCreateTableForwardStepsWithLocale(i18n.LocaleEN, dialect, dstSchema, snap)
}

func buildCreateTableForwardStepsWithLocale(loc i18n.Locale, dialect driver.Dialect, dstSchema string, snap tableSnapshot) []DiffPlanStep {
	var steps []DiffPlanStep
	stmt := ""
	switch {
	case dialect == driver.DialectPostgres && snap.detail != nil:
		stmt = synthesizeGenericCreateTable(dialect, dstSchema, snap.detail)
	case dialect.IsMySQLFamily() && strings.TrimSpace(snap.createTableSQL) != "" && snap.detail != nil:
		stmt = reMySQLCreateTable.ReplaceAllString(snap.createTableSQL, "CREATE TABLE "+qualifyForDiff(dialect, dstSchema, snap.detail.Table))
		if snap.detail.Schema != "" && dstSchema != "" && snap.detail.Schema != dstSchema {
			stmt = rewriteSchemaQualifier(stmt, dialect, snap.detail.Schema, dstSchema)
		}
	case dialect == driver.DialectSQLite && strings.TrimSpace(snap.createTableSQL) != "" && snap.detail != nil:
		stmt = snap.createTableSQL
		if dstSchema != "" && dstSchema != "main" {
			stmt = rewriteSQLiteCreateHeader(stmt, "TABLE", dstSchema, snap.detail.Table)
		}
	default:
		stmt = snap.createTableSQL
		if stmt == "" && snap.detail != nil {
			stmt = synthesizeGenericCreateTable(dialect, dstSchema, snap.detail)
		}
	}
	if strings.TrimSpace(stmt) != "" {
		steps = append(steps, DiffPlanStep{
			Phase:     20,
			Title:     i18n.TLocale(loc, "dba.sdiff_step_create_tbl", snap.detail.Table),
			Statement: ensureSemi(stmt),
			Lock:      LockMetadata,
		})
	}
	if dialect == driver.DialectPostgres || dialect == driver.DialectSQLite {
		for _, ix := range snap.detail.Indexes {
			if !isSecondaryDiffIndex(ix) {
				continue
			}
			idxStmt, lock, outTx := buildAddIndexSQL(dialect, dstSchema, snap.detail.Table, ix.Name, ix)
			steps = append(steps, DiffPlanStep{
				Phase:     40,
				Title:     i18n.TLocale(loc, "dba.sdiff_step_create_idx", snap.detail.Table, ix.Name),
				Statement: idxStmt,
				Lock:      lock,
				OutsideTx: outTx,
			})
		}
	}
	return steps
}

func synthesizeGenericCreateTable(dialect driver.Dialect, schema string, det *driver.TableDetail) string {
	tblIdent := qualifyForDiff(dialect, schema, det.Table)
	var b strings.Builder
	fmt.Fprintf(&b, "CREATE TABLE %s (\n", tblIdent)
	var lines []string
	for _, c := range det.Columns {
		t := c.Type
		if t == "" {
			t = "TEXT"
		}
		l := fmt.Sprintf("  %s %s", quoteIdentFor(dialect, c.Name), t)
		if !c.Nullable {
			l += " NOT NULL"
		}
		if dialect.IsMySQLFamily() {
			l += formatMySQLColumnDefault(c)
		} else if c.HasDefault || c.DefaultVal != "" {
			l += " DEFAULT " + c.DefaultVal
		}
		lines = append(lines, l)
	}
	if len(det.PrimaryKeys) > 0 {
		pks := make([]string, len(det.PrimaryKeys))
		for i, k := range det.PrimaryKeys {
			pks[i] = quoteIdentFor(dialect, k)
		}
		lines = append(lines, fmt.Sprintf("  PRIMARY KEY (%s)", strings.Join(pks, ", ")))
	}
	b.WriteString(strings.Join(lines, ",\n"))
	b.WriteString("\n);")
	return b.String()
}

func buildDropColumnSQL(dialect driver.Dialect, schema, table, col string) string {
	tbl := qualifyForDiff(dialect, schema, table)
	return fmt.Sprintf("ALTER TABLE %s DROP COLUMN %s;", tbl, quoteIdentFor(dialect, col))
}

func buildModifyColumnSQL(dialect driver.Dialect, schema, table string, col driver.ColumnMeta) string {
	return buildModifyColumnSQLWithLocale(i18n.LocaleEN, dialect, schema, table, col)
}

func buildModifyColumnSQLWithLocale(loc i18n.Locale, dialect driver.Dialect, schema, table string, col driver.ColumnMeta) string {
	tbl := qualifyForDiff(dialect, schema, table)
	qCol := quoteIdentFor(dialect, col.Name)
	t := col.Type
	if t == "" {
		t = "TEXT"
	}
	if dialect.IsMySQLFamily() {
		return fmt.Sprintf("ALTER TABLE %s MODIFY COLUMN %s %s;", tbl, qCol, buildMySQLColumnDefinition(col, true))
	}
	if dialect == driver.DialectPostgres {
		return fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s TYPE %s;", tbl, qCol, t)
	}
	return i18n.TLocale(loc, "dba.sdiff_sqlite_modify_col_comment", table, col.Name, t)
}

func buildPGModifyColumnSQL(schema, table string, targetCol, currentCol driver.ColumnMeta) string {
	tbl := qualifyForDiff(driver.DialectPostgres, schema, table)
	qCol := quoteIdentFor(driver.DialectPostgres, targetCol.Name)
	t := strings.TrimSpace(targetCol.Type)
	if t == "" {
		t = "TEXT"
	}
	var actions []string
	if NormalizeTypeForDiff(driver.DialectPostgres, t) != NormalizeTypeForDiff(driver.DialectPostgres, currentCol.Type) {
		actions = append(actions, fmt.Sprintf("ALTER COLUMN %s TYPE %s", qCol, t))
	}
	if targetCol.Nullable != currentCol.Nullable {
		if targetCol.Nullable {
			actions = append(actions, fmt.Sprintf("ALTER COLUMN %s DROP NOT NULL", qCol))
		} else {
			actions = append(actions, fmt.Sprintf("ALTER COLUMN %s SET NOT NULL", qCol))
		}
	}
	tHasDef := targetCol.HasDefault || targetCol.DefaultVal != ""
	cHasDef := currentCol.HasDefault || currentCol.DefaultVal != ""
	if tHasDef != cHasDef || NormalizeDefaultForDiff(driver.DialectPostgres, targetCol.DefaultVal) != NormalizeDefaultForDiff(driver.DialectPostgres, currentCol.DefaultVal) {
		if !tHasDef {
			actions = append(actions, fmt.Sprintf("ALTER COLUMN %s DROP DEFAULT", qCol))
		} else {
			actions = append(actions, fmt.Sprintf("ALTER COLUMN %s SET DEFAULT %s", qCol, targetCol.DefaultVal))
		}
	}
	if len(actions) == 0 {
		actions = append(actions, fmt.Sprintf("ALTER COLUMN %s TYPE %s", qCol, t))
	}
	return fmt.Sprintf("ALTER TABLE %s %s;", tbl, strings.Join(actions, ", "))
}

func escapeMySQLString(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return strings.ReplaceAll(s, `'`, `''`)
}

func extractMySQLOnUpdate(extra string) string {
	m := reMySQLOnUpdate.FindString(extra)
	if m == "" {
		return ""
	}
	return strings.ToUpper(strings.Join(strings.Fields(m), " "))
}

func isMySQLNumericType(colType string) bool {
	u := strings.ToUpper(strings.TrimSpace(colType))
	for _, kw := range []string{"INT", "INTEGER", "TINYINT", "SMALLINT", "MEDIUMINT", "BIGINT", "DECIMAL", "NUMERIC", "FLOAT", "DOUBLE", "REAL", "YEAR", "BOOL", "BOOLEAN"} {
		if strings.HasPrefix(u, kw) {
			return true
		}
	}
	return false
}

func isMySQLTemporalType(colType string) bool {
	u := strings.ToUpper(strings.TrimSpace(colType))
	return strings.HasPrefix(u, "TIMESTAMP") || strings.HasPrefix(u, "DATETIME")
}

func isMySQLStringType(colType string) bool {
	u := strings.ToUpper(strings.TrimSpace(colType))
	for _, kw := range []string{"CHAR", "VARCHAR", "TEXT", "TINYTEXT", "MEDIUMTEXT", "LONGTEXT", "ENUM", "SET", "BINARY", "VARBINARY", "BLOB"} {
		if strings.Contains(u, kw) {
			return true
		}
	}
	return false
}

func formatMySQLColumnDefault(col driver.ColumnMeta) string {
	if col.AutoIncrement || strings.Contains(strings.ToLower(col.Extra), "auto_increment") || col.Generated {
		return ""
	}
	if !col.HasDefault && col.DefaultVal == "" {
		return ""
	}
	upperExtra := strings.ToUpper(col.Extra)
	v := col.DefaultVal
	trimV := strings.TrimSpace(v)
	if strings.Contains(upperExtra, "DEFAULT_GENERATED") {
		if reTemporalFunc.MatchString(trimV) {
			return " DEFAULT " + trimV
		}
		if strings.HasPrefix(trimV, "(") && strings.HasSuffix(trimV, ")") {
			return " DEFAULT " + trimV
		}
		return " DEFAULT (" + trimV + ")"
	}
	if col.HasDefault && v == "" {
		return " DEFAULT ''"
	}
	if len(v) >= 2 && strings.HasPrefix(v, "'") && strings.HasSuffix(v, "'") {
		return " DEFAULT " + v
	}
	if isMySQLTemporalType(col.Type) && reTemporalFunc.MatchString(trimV) {
		return " DEFAULT " + trimV
	}
	if strings.EqualFold(trimV, "NULL") && col.Nullable && !isMySQLStringType(col.Type) {
		return " DEFAULT NULL"
	}
	if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(col.Type)), "BIT") && reBitLiteral.MatchString(trimV) {
		return " DEFAULT " + trimV
	}
	if isMySQLNumericType(col.Type) && reNumericLiteral.MatchString(trimV) {
		return " DEFAULT " + trimV
	}
	return " DEFAULT '" + escapeMySQLString(v) + "'"
}

func buildMySQLColumnDefinition(col driver.ColumnMeta, explicitNull bool) string {
	t := strings.TrimSpace(col.Type)
	if t == "" {
		t = "TEXT"
	}
	var parts []string
	parts = append(parts, t)
	if strings.TrimSpace(col.CharSet) != "" {
		parts = append(parts, "CHARACTER SET "+strings.TrimSpace(col.CharSet))
	}
	if strings.TrimSpace(col.Collation) != "" {
		parts = append(parts, "COLLATE "+strings.TrimSpace(col.Collation))
	}
	if col.Generated && strings.TrimSpace(col.GenerationExpr) != "" {
		storage := "VIRTUAL"
		if strings.Contains(strings.ToUpper(col.Extra), "STORED") {
			storage = "STORED"
		}
		parts = append(parts, fmt.Sprintf("GENERATED ALWAYS AS (%s) %s", strings.TrimSpace(col.GenerationExpr), storage))
		if !col.Nullable {
			parts = append(parts, "NOT NULL")
		} else if explicitNull {
			parts = append(parts, "NULL")
		}
		if col.Comment != "" {
			parts = append(parts, fmt.Sprintf("COMMENT '%s'", escapeMySQLString(col.Comment)))
		}
		return strings.Join(parts, " ")
	}
	if !col.Nullable {
		parts = append(parts, "NOT NULL")
	} else if explicitNull {
		parts = append(parts, "NULL")
	}
	if def := strings.TrimSpace(formatMySQLColumnDefault(col)); def != "" {
		parts = append(parts, def)
	}
	if col.AutoIncrement || strings.Contains(strings.ToLower(col.Extra), "auto_increment") {
		parts = append(parts, "AUTO_INCREMENT")
	}
	if onUpd := extractMySQLOnUpdate(col.Extra); onUpd != "" {
		parts = append(parts, onUpd)
	}
	if col.Comment != "" {
		parts = append(parts, fmt.Sprintf("COMMENT '%s'", escapeMySQLString(col.Comment)))
	}
	return strings.Join(parts, " ")
}

func buildDropIndexSQL(dialect driver.Dialect, schema, table, idxName string) (string, bool) {
	if dialect.IsMySQLFamily() {
		return fmt.Sprintf("ALTER TABLE %s DROP INDEX %s, ALGORITHM=INPLACE, LOCK=NONE;", qualifyForDiff(dialect, schema, table), quoteIdentFor(dialect, idxName)), false
	}
	if dialect == driver.DialectPostgres {
		return fmt.Sprintf("DROP INDEX CONCURRENTLY IF EXISTS %s;", qualifyIdent(dialect, schema, idxName)), true
	}
	if schema != "" && schema != "main" {
		return fmt.Sprintf("DROP INDEX IF EXISTS %s.%s;", quoteIdentFor(dialect, schema), quoteIdentFor(dialect, idxName)), false
	}
	return fmt.Sprintf("DROP INDEX IF EXISTS %s;", quoteIdentFor(dialect, idxName)), false
}

func qualifyForDiff(dialect driver.Dialect, schema, name string) string {
	if dialect == driver.DialectSQLite && (schema == "" || schema == "main") {
		return quoteIdentFor(dialect, name)
	}
	return qualifyIdent(dialect, schema, name)
}

func isSecondaryDiffIndex(ix driver.IndexMeta) bool {
	return !strings.EqualFold(ix.Name, "PRIMARY") && ix.Origin != "pk" && !strings.HasPrefix(ix.Name, "sqlite_autoindex_")
}

func normalizeDiffSchema(dialect driver.Dialect, reqSchema, profDB string) string {
	if dialect == driver.DialectPostgres {
		return driver.PostgresNamespace(reqSchema)
	}
	if strings.TrimSpace(reqSchema) != "" {
		return strings.TrimSpace(reqSchema)
	}
	if dialect == driver.DialectSQLite {
		return "main"
	}
	return profDB
}

func triggerDiffKey(dialect driver.Dialect, table, name string) string {
	if dialect == driver.DialectPostgres {
		return table + "\x00" + name
	}
	return name
}

func isIdentCharByte(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_' || b == '$'
}

func rewriteSQLiteCreateHeader(rawSQL, kind, targetSchema, objName string) string {
	loc := reSQLiteCreateHeader.FindStringIndex(rawSQL)
	if loc == nil {
		return rawSQL
	}
	return fmt.Sprintf("CREATE %s %s.%s", strings.ToUpper(kind), quoteIdentFor(driver.DialectSQLite, targetSchema), quoteIdentFor(driver.DialectSQLite, objName)) + rawSQL[loc[1]:]
}

// rewriteSchemaQualifier replaces schema qualifiers matching fromSchema. with quoteIdentFor(dialect, toSchema).
// outside strings, dollar-quoted literals, and comments.
func rewriteSchemaQualifier(sqlText string, dialect driver.Dialect, fromSchema, toSchema string) string {
	if fromSchema == "" || toSchema == "" || fromSchema == toSchema || sqlText == "" {
		return sqlText
	}
	var out strings.Builder
	out.Grow(len(sqlText) + 16)
	n := len(sqlText)
	i := 0
	targetPrefix := quoteIdentFor(dialect, toSchema) + "."

	for i < n {
		c := sqlText[i]
		// Skip single-quoted string literals.
		if c == '\'' {
			start := i
			i++
			for i < n {
				if dialect.IsMySQLFamily() && sqlText[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if sqlText[i] == '\'' {
					i++
					if i < n && sqlText[i] == '\'' {
						i++
						continue
					}
					break
				}
				i++
			}
			out.WriteString(sqlText[start:i])
			continue
		}
		// Skip PG dollar-quoted strings.
		if dialect == driver.DialectPostgres && c == '$' {
			j := i + 1
			for j < n && (isIdentCharByte(sqlText[j])) {
				j++
			}
			if j < n && sqlText[j] == '$' {
				tag := sqlText[i : j+1]
				if end := strings.Index(sqlText[j+1:], tag); end >= 0 {
					endPos := j + 1 + end + len(tag)
					out.WriteString(sqlText[i:endPos])
					i = endPos
					continue
				}
			}
		}
		// Skip -- line comments.
		if c == '-' && i+1 < n && sqlText[i+1] == '-' {
			start := i
			nl := strings.IndexByte(sqlText[i:], '\n')
			if nl < 0 {
				i = n
			} else {
				i += nl + 1
			}
			out.WriteString(sqlText[start:i])
			continue
		}
		// Skip # line comments in MySQL.
		if c == '#' && dialect.IsMySQLFamily() {
			start := i
			nl := strings.IndexByte(sqlText[i:], '\n')
			if nl < 0 {
				i = n
			} else {
				i += nl + 1
			}
			out.WriteString(sqlText[start:i])
			continue
		}
		// Skip /* ... */ block comments.
		if c == '/' && i+1 < n && sqlText[i+1] == '*' {
			start := i
			end := strings.Index(sqlText[i+2:], "*/")
			if end < 0 {
				i = n
			} else {
				i += 2 + end + 2
			}
			out.WriteString(sqlText[start:i])
			continue
		}
		// Quoted identifier (`...` or "...").
		if (dialect.IsMySQLFamily() && c == '`') || (!dialect.IsMySQLFamily() && c == '"') {
			q := c
			start := i
			i++
			var identBuf strings.Builder
			for i < n {
				if sqlText[i] == q {
					if i+1 < n && sqlText[i+1] == q {
						identBuf.WriteByte(q)
						i += 2
						continue
					}
					i++
					break
				}
				identBuf.WriteByte(sqlText[i])
				i++
			}
			k := i
			for k < n && (sqlText[k] == ' ' || sqlText[k] == '\t' || sqlText[k] == '\r' || sqlText[k] == '\n') {
				k++
			}
			if k < n && sqlText[k] == '.' && identBuf.String() == fromSchema {
				out.WriteString(targetPrefix)
				i = k + 1
				continue
			}
			out.WriteString(sqlText[start:i])
			continue
		}
		// Unquoted identifier at identifier boundary.
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_' {
			prevIdent := i > 0 && (isIdentCharByte(sqlText[i-1]) || sqlText[i-1] == '.')
			start := i
			i++
			for i < n && isIdentCharByte(sqlText[i]) {
				i++
			}
			ident := sqlText[start:i]
			k := i
			for k < n && (sqlText[k] == ' ' || sqlText[k] == '\t' || sqlText[k] == '\r' || sqlText[k] == '\n') {
				k++
			}
			if !prevIdent && k < n && sqlText[k] == '.' && ident == fromSchema {
				out.WriteString(targetPrefix)
				i = k + 1
				continue
			}
			out.WriteString(ident)
			continue
		}
		out.WriteByte(c)
		i++
	}
	return out.String()
}

func renderViewCreateSQL(dialect driver.Dialect, targetSchema string, v viewSnapshot) string {
	switch dialect {
	case driver.DialectMySQL, driver.DialectMariaDB:
		body := rewriteSchemaQualifier(v.body, dialect, v.schema, targetSchema)
		return fmt.Sprintf("CREATE OR REPLACE VIEW %s AS %s;", qualifyForDiff(dialect, targetSchema, v.name), body)
	case driver.DialectPostgres:
		body := rewriteSchemaQualifier(v.body, dialect, v.schema, targetSchema)
		return fmt.Sprintf("CREATE OR REPLACE VIEW %s AS\n%s;", qualifyForDiff(driver.DialectPostgres, targetSchema, v.name), strings.TrimRight(strings.TrimSpace(body), ";"))
	case driver.DialectSQLite:
		if targetSchema != "" && targetSchema != "main" {
			return rewriteSQLiteCreateHeader(v.rawSQL, "VIEW", targetSchema, v.name)
		}
		return v.rawSQL
	default:
		return v.rawSQL
	}
}

func rewritePGTriggerOnTarget(rawSQL, targetSchema, table string) string {
	n := len(rawSQL)
	i := 0
	for i < n {
		c := rawSQL[i]
		if c == '\'' {
			i++
			for i < n {
				if rawSQL[i] == '\'' {
					i++
					if i < n && rawSQL[i] == '\'' {
						i++
						continue
					}
					break
				}
				i++
			}
			continue
		}
		if c == '"' {
			i++
			for i < n {
				if rawSQL[i] == '"' {
					i++
					if i < n && rawSQL[i] == '"' {
						i++
						continue
					}
					break
				}
				i++
			}
			continue
		}
		if c == '-' && i+1 < n && rawSQL[i+1] == '-' {
			nl := strings.IndexByte(rawSQL[i:], '\n')
			if nl < 0 {
				break
			}
			i += nl + 1
			continue
		}
		if (c == 'O' || c == 'o') && i+1 < n && (rawSQL[i+1] == 'N' || rawSQL[i+1] == 'n') {
			prevOK := i == 0 || !isIdentCharByte(rawSQL[i-1])
			nextOK := i+2 < n && (rawSQL[i+2] == ' ' || rawSQL[i+2] == '\t' || rawSQL[i+2] == '\r' || rawSQL[i+2] == '\n')
			if prevOK && nextOK {
				j := i + 2
				for j < n && (rawSQL[j] == ' ' || rawSQL[j] == '\t' || rawSQL[j] == '\r' || rawSQL[j] == '\n') {
					j++
				}
				skipPGIdent := func(pos int) int {
					if pos >= n {
						return pos
					}
					if rawSQL[pos] == '"' {
						pos++
						for pos < n {
							if rawSQL[pos] == '"' {
								pos++
								if pos < n && rawSQL[pos] == '"' {
									pos++
									continue
								}
								break
							}
							pos++
						}
						return pos
					}
					for pos < n && isIdentCharByte(rawSQL[pos]) {
						pos++
					}
					return pos
				}
				end := skipPGIdent(j)
				k := end
				for k < n && (rawSQL[k] == ' ' || rawSQL[k] == '\t') {
					k++
				}
				if k < n && rawSQL[k] == '.' {
					k++
					for k < n && (rawSQL[k] == ' ' || rawSQL[k] == '\t') {
						k++
					}
					end = skipPGIdent(k)
				}
				return rawSQL[:i+2] + " " + qualifyForDiff(driver.DialectPostgres, targetSchema, table) + rawSQL[end:]
			}
		}
		i++
	}
	return rawSQL
}

func renderTriggerCreateSQL(dialect driver.Dialect, targetSchema string, tr triggerSnapshot) string {
	switch dialect {
	case driver.DialectMySQL, driver.DialectMariaDB:
		body := rewriteSchemaQualifier(tr.body, dialect, tr.schema, targetSchema)
		return fmt.Sprintf("CREATE TRIGGER %s %s %s ON %s FOR EACH ROW %s",
			qualifyForDiff(dialect, targetSchema, tr.name),
			tr.timing,
			tr.event,
			qualifyForDiff(dialect, targetSchema, tr.table),
			body,
		)
	case driver.DialectPostgres:
		rewritten := rewritePGTriggerOnTarget(tr.rawSQL, targetSchema, tr.table)
		return rewriteSchemaQualifier(rewritten, dialect, tr.schema, targetSchema)
	case driver.DialectSQLite:
		if targetSchema != "" && targetSchema != "main" {
			return rewriteSQLiteCreateHeader(tr.rawSQL, "TRIGGER", targetSchema, tr.name)
		}
		return tr.rawSQL
	default:
		return tr.rawSQL
	}
}

func loadSchemaObjectModel(ctx context.Context, drv driver.DBDriver, schema string, rules []sharding.Rule, req SchemaDiffRequest) (*schemaObjectModel, error) {
	mod := &schemaObjectModel{
		tables:   map[string]tableSnapshot{},
		views:    map[string]viewSnapshot{},
		triggers: map[string]triggerSnapshot{},
	}

	db := drv.RawDB()
	switch drv.Dialect() {
	case driver.DialectSQLite:
		qSchema := quoteSQLiteIdent(schema)
		if rows, rerr := db.QueryContext(ctx, fmt.Sprintf(`SELECT name, COALESCE(sql, '') FROM %s.sqlite_schema WHERE type = 'view' AND sql IS NOT NULL ORDER BY name ASC`, qSchema)); rerr == nil {
			for rows.Next() {
				var n, s string
				if rows.Scan(&n, &s) == nil {
					mod.views[n] = viewSnapshot{name: n, schema: schema, rawSQL: s}
				}
			}
			rows.Close()
		}
		if rows, rerr := db.QueryContext(ctx, fmt.Sprintf(`SELECT name, tbl_name, COALESCE(sql, '') FROM %s.sqlite_schema WHERE type = 'trigger' AND sql IS NOT NULL ORDER BY name ASC`, qSchema)); rerr == nil {
			for rows.Next() {
				var n, tbl, s string
				if rows.Scan(&n, &tbl, &s) == nil {
					k := triggerDiffKey(driver.DialectSQLite, tbl, n)
					mod.triggers[k] = triggerSnapshot{key: k, name: n, table: tbl, schema: schema, rawSQL: s}
				}
			}
			rows.Close()
		}

	case driver.DialectMySQL, driver.DialectMariaDB:
		if rows, rerr := db.QueryContext(ctx, `SELECT TABLE_NAME, COALESCE(VIEW_DEFINITION, '') FROM information_schema.VIEWS WHERE TABLE_SCHEMA = ?`, schema); rerr == nil {
			for rows.Next() {
				var n, def string
				if rows.Scan(&n, &def) == nil {
					mod.views[n] = viewSnapshot{name: n, schema: schema, body: def}
				}
			}
			rows.Close()
		}
		if rows, rerr := db.QueryContext(ctx, `
			SELECT TRIGGER_NAME, EVENT_OBJECT_TABLE, ACTION_TIMING, EVENT_MANIPULATION, ACTION_STATEMENT
			FROM information_schema.TRIGGERS
			WHERE EVENT_OBJECT_SCHEMA = ?
			ORDER BY TRIGGER_NAME ASC
		`, schema); rerr == nil {
			for rows.Next() {
				var n, tbl, tm, ev, body string
				if rows.Scan(&n, &tbl, &tm, &ev, &body) == nil {
					k := triggerDiffKey(drv.Dialect(), tbl, n)
					mod.triggers[k] = triggerSnapshot{
						key:    k,
						name:   n,
						table:  tbl,
						schema: schema,
						timing: tm,
						event:  ev,
						body:   body,
					}
				}
			}
			rows.Close()
		}

	case driver.DialectPostgres:
		if rows, rerr := db.QueryContext(ctx, `
			SELECT c.relname, pg_catalog.pg_get_viewdef(c.oid, true)
			FROM pg_catalog.pg_class c
			JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = $1 AND c.relkind = 'v'
		`, schema); rerr == nil {
			for rows.Next() {
				var n, def string
				if rows.Scan(&n, &def) == nil {
					mod.views[n] = viewSnapshot{name: n, schema: schema, body: def}
				}
			}
			rows.Close()
		}
		if rows, rerr := db.QueryContext(ctx, `
			SELECT tg.tgname, c.relname, pg_catalog.pg_get_triggerdef(tg.oid, true)
			FROM pg_catalog.pg_trigger tg
			JOIN pg_catalog.pg_class c ON c.oid = tg.tgrelid
			JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = $1 AND NOT tg.tgisinternal
			ORDER BY c.relname ASC, tg.tgname ASC
		`, schema); rerr == nil {
			for rows.Next() {
				var n, tbl, def string
				if rows.Scan(&n, &tbl, &def) == nil {
					k := triggerDiffKey(driver.DialectPostgres, tbl, n)
					mod.triggers[k] = triggerSnapshot{key: k, name: n, table: tbl, schema: schema, rawSQL: def}
				}
			}
			rows.Close()
		}
	}

	tbls, err := drv.ListTables(ctx, schema)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(tbls))
	for _, t := range tbls {
		// Exclude views from the physical table map (SQLite PRAGMA table_list includes views).
		if _, isView := mod.views[t.Name]; isView {
			continue
		}
		names = append(names, t.Name)
	}

	targetTables := names
	if req.Ignore.FoldShards && len(names) > 0 {
		groups := metadata.FoldTableNames(names, rules, 1)
		targetTables = make([]string, 0, len(groups))
		for _, g := range groups {
			if req.ScopeGroup != "" && g.Key != req.ScopeGroup && g.TemplateName != req.ScopeGroup {
				continue
			}
			targetTables = append(targetTables, g.TemplateName)
		}
	} else if req.ScopeGroup != "" {
		targetTables = nil
		for _, n := range names {
			if n == req.ScopeGroup {
				targetTables = append(targetTables, n)
			}
		}
	}

	for _, tblName := range targetTables {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		det, err := drv.DescribeTable(ctx, schema, tblName)
		if err != nil {
			return nil, err
		}
		var createSQL string
		switch drv.Dialect() {
		case driver.DialectSQLite:
			_ = drv.RawDB().QueryRowContext(ctx,
				fmt.Sprintf(`SELECT COALESCE(sql, '') FROM %s.sqlite_schema WHERE type = 'table' AND name = ?`, quoteSQLiteIdent(schema)),
				tblName,
			).Scan(&createSQL)
		case driver.DialectMySQL, driver.DialectMariaDB:
			if s, serr := ScriptObject(ctx, drv, driver.CatalogPath{Catalog: schema, Namespace: schema, Kind: driver.NodeTable, Name: tblName}); serr == nil {
				if req.Ignore.AutoIncrement {
					s = reMySQLAutoIncOpt.ReplaceAllString(s, "")
				}
				if req.Ignore.Comments {
					s = reMySQLCommentOpt.ReplaceAllString(s, "")
				}
				createSQL = s
			}
		case driver.DialectPostgres:
			createSQL = synthesizeGenericCreateTable(driver.DialectPostgres, schema, det)
		case driver.DialectMongoDB:
			createSQL, _ = scriptMongoObject(ctx, drv, driver.CatalogPath{Catalog: schema, Name: tblName})
		}
		mod.tables[tblName] = tableSnapshot{detail: det, createTableSQL: createSQL}
	}

	return mod, nil
}

func normalizeDDLText(s string) string {
	return strings.TrimSpace(reMultiSpace.ReplaceAllString(strings.TrimSuffix(strings.TrimSpace(s), ";"), " "))
}

func sortedMapKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sortedIdxKeys(m map[string]driver.IndexMeta) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// suppress unused sql import if any linter flags
var _ = sql.ErrNoRows
