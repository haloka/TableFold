package dba

import (
	"context"
	"fmt"
	"strings"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/i18n"
)

// DesignerColumnSpec describes a column row in the visual table designer (D25).
type DesignerColumnSpec struct {
	ID            string `json:"id"`
	OrigName      string `json:"origName,omitempty"`
	Name          string `json:"name"`
	Type          string `json:"type"`
	Nullable      bool   `json:"nullable"`
	HasDefault    bool   `json:"hasDefault,omitempty"`
	DefaultExpr   string `json:"defaultExpr,omitempty"`
	AutoIncrement bool   `json:"autoIncrement,omitempty"`
	PrimaryKey    bool   `json:"primaryKey,omitempty"`
	Comment       string `json:"comment,omitempty"`
	Collation     string `json:"collation,omitempty"`
}

// DesignerIndexSpec describes an index row in the visual table designer.
type DesignerIndexSpec struct {
	ID           string   `json:"id"`
	OrigName     string   `json:"origName,omitempty"`
	Name         string   `json:"name"`
	Columns      []string `json:"columns"`
	Unique       bool     `json:"unique,omitempty"`
	Method       string   `json:"method,omitempty"`
	PartialWhere string   `json:"partialWhere,omitempty"`
	Comment      string   `json:"comment,omitempty"`
}

// TableDesignState is loaded into the designer when editing an existing table.
type TableDesignState struct {
	ConnID       string               `json:"connId"`
	Engine       driver.Dialect       `json:"engine"`
	Schema       string               `json:"schema"`
	Table        string               `json:"table"`
	Columns      []DesignerColumnSpec `json:"columns"`
	Indexes      []DesignerIndexSpec  `json:"indexes"`
	TableComment string               `json:"tableComment,omitempty"`
	EngineName   string               `json:"engineName,omitempty"`
	Collation    string               `json:"collation,omitempty"`
}

// TableDesignRequest carries create or alter table definitions from the UI.
type TableDesignRequest struct {
	ConnID       string               `json:"connId"`
	Schema       string               `json:"schema"`
	Mode         string               `json:"mode"` // "create" | "alter"
	Table        string               `json:"table"`
	GroupKey     string               `json:"groupKey,omitempty"`
	BatchGroup   bool                 `json:"batchGroup,omitempty"`
	ShardTables  []string             `json:"-"` // Populated by service when BatchGroup is true
	Columns      []DesignerColumnSpec `json:"columns"`
	Indexes      []DesignerIndexSpec  `json:"indexes"`
	TableComment string               `json:"tableComment,omitempty"`
	EngineName   string               `json:"engineName,omitempty"`
	Collation    string               `json:"collation,omitempty"`
}

// DesignerDiffItem describes one DDL mutation plus real-time lock & Online DDL classification.
type DesignerDiffItem struct {
	Target       string    `json:"target"` // "column" | "index" | "table"
	Action       string    `json:"action"` // "create" | "add" | "modify" | "rename" | "drop"
	Name         string    `json:"name"`
	Statement    string    `json:"statement"`
	RollbackSQL  string    `json:"rollbackSql,omitempty"`
	Algorithm    string    `json:"algorithm"` // "INSTANT" | "INPLACE" | "COPY" | "CONCURRENTLY" | "METADATA_ONLY" | "TABLE_REWRITE"
	Lock         LockLevel `json:"lock"`
	Risk         RiskLevel `json:"risk"`
	OutsideTx    bool      `json:"outsideTx,omitempty"`
	ProdBlocked  bool      `json:"prodBlocked,omitempty"`
	Reason       string    `json:"reason,omitempty"`
	GhostCommand string    `json:"ghostCommand,omitempty"`
	PtOscCommand string    `json:"ptOscCommand,omitempty"`
}

// TableDesignPreview bundles live lock-cost analysis for every pending change in the designer.
type TableDesignPreview struct {
	Schema         string             `json:"schema"`
	Table          string             `json:"table"`
	Mode           string             `json:"mode"`
	TargetTables   []string           `json:"targetTables"`
	Items          []DesignerDiffItem `json:"items"`
	OverallRisk    RiskLevel          `json:"overallRisk"`
	ProdBlocked    bool               `json:"prodBlocked,omitempty"`
	Warnings       []string           `json:"warnings,omitempty"`
	CombinedScript string             `json:"combinedScript"`
	RollbackScript string             `json:"rollbackScript,omitempty"`
}

func validateDesignerDialect(dialect driver.Dialect, loc i18n.Locale) error {
	if dialect.IsMySQLFamily() || dialect == driver.DialectPostgres {
		return nil
	}
	if dialect == driver.DialectSQLite {
		return driver.ErrNotSupported{
			Feature: driver.FeatInspectorRebuild,
			Reason:  i18n.TLocale(loc, "dba.designer_sqlite_reason"),
			Fix:     i18n.TLocale(loc, "dba.designer_sqlite_fix"),
			Locale:  loc,
		}
	}
	return driver.ErrNotSupported{
		Feature: driver.FeatInspectorSchemaProfile,
		Reason:  i18n.TLocale(loc, "dba.designer_mongo_reason"),
		Fix:     i18n.TLocale(loc, "dba.designer_mongo_fix"),
		Locale:  loc,
	}
}

func normalizeDesignerSchema(dialect driver.Dialect, schema, fallbackDB string) string {
	if dialect == driver.DialectPostgres {
		return driver.PostgresNamespace(schema)
	}
	s := strings.TrimSpace(schema)
	if s != "" {
		return s
	}
	if strings.TrimSpace(fallbackDB) != "" {
		return strings.TrimSpace(fallbackDB)
	}
	return ""
}

// InspectTableForDesigner loads columns, secondary indexes, comments, and collation for editing.
func InspectTableForDesigner(ctx context.Context, drv driver.DBDriver, schema, table string) (*TableDesignState, error) {
	if err := validateDesignerDialect(drv.Dialect(), i18n.FromContext(ctx)); err != nil {
		return nil, err
	}
	sch := normalizeDesignerSchema(drv.Dialect(), schema, drv.Profile().Database)
	tbl := strings.TrimSpace(table)
	if tbl == "" {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.designer_table_empty"))
	}

	det, err := drv.DescribeTable(ctx, sch, tbl)
	if err != nil {
		return nil, err
	}

	state := &TableDesignState{
		ConnID:  drv.Profile().ID,
		Engine:  drv.Dialect(),
		Schema:  sch,
		Table:   tbl,
		Columns: make([]DesignerColumnSpec, 0, len(det.Columns)),
		Indexes: make([]DesignerIndexSpec, 0),
	}

	for idx, c := range det.Columns {
		hasDef := c.HasDefault || strings.TrimSpace(c.DefaultVal) != ""
		state.Columns = append(state.Columns, DesignerColumnSpec{
			ID:            fmt.Sprintf("col-%d", idx+1),
			OrigName:      c.Name,
			Name:          c.Name,
			Type:          c.Type,
			Nullable:      c.Nullable,
			HasDefault:    hasDef,
			DefaultExpr:   c.DefaultVal,
			AutoIncrement: c.AutoIncrement,
			PrimaryKey:    c.PrimaryKey,
			Comment:       c.Comment,
			Collation:     c.Collation,
		})
	}

	ixSeq := 0
	for _, ix := range det.Indexes {
		if !isSecondaryDiffIndex(ix) {
			continue
		}
		ixSeq++
		method := "BTREE"
		if strings.TrimSpace(ix.Origin) != "" {
			method = strings.ToUpper(strings.TrimSpace(ix.Origin))
		}
		state.Indexes = append(state.Indexes, DesignerIndexSpec{
			ID:           fmt.Sprintf("idx-%d", ixSeq),
			OrigName:     ix.Name,
			Name:         ix.Name,
			Columns:      append([]string{}, ix.Columns...),
			Unique:       ix.Unique,
			Method:       method,
			PartialWhere: ix.PartialWhere,
		})
	}

	if drv.Dialect().IsMySQLFamily() && drv.RawDB() != nil {
		var tblComment, eng, coll string
		_ = drv.RawDB().QueryRowContext(ctx, `
			SELECT COALESCE(TABLE_COMMENT, ''), COALESCE(ENGINE, ''), COALESCE(TABLE_COLLATION, '')
			FROM information_schema.TABLES
			WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?
		`, sch, tbl).Scan(&tblComment, &eng, &coll)
		state.TableComment = tblComment
		state.EngineName = eng
		state.Collation = coll
	}

	return state, nil
}

// PreviewTableDesign computes exact DDL, rollback DDL, lock cost badges, and gh-ost/pt-osc alternatives.
func PreviewTableDesign(ctx context.Context, drv driver.DBDriver, req TableDesignRequest) (*TableDesignPreview, error) {
	if err := validateDesignerDialect(drv.Dialect(), i18n.FromContext(ctx)); err != nil {
		return nil, err
	}
	dialect := drv.Dialect()
	sch := normalizeDesignerSchema(dialect, req.Schema, drv.Profile().Database)
	tbl := strings.TrimSpace(req.Table)
	if tbl == "" {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.designer_table_empty"))
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode != "create" {
		mode = "alter"
	}

	targets := []string{tbl}
	var batchWarnings []string
	if mode == "alter" && req.BatchGroup && len(req.ShardTables) > 0 {
		targets = append([]string(nil), req.ShardTables...)
		if len(targets) > 1000 {
			batchWarnings = append(batchWarnings, i18n.T(ctx, "dba.designer_batch_warn", len(targets)))
		}
	}

	preview := &TableDesignPreview{
		Schema:       sch,
		Table:        tbl,
		Mode:         mode,
		TargetTables: targets,
		Items:        []DesignerDiffItem{},
		OverallRisk:  RiskRead,
		Warnings:     batchWarnings,
	}

	if mode == "create" {
		if err := buildCreatePreview(ctx, dialect, sch, tbl, req, preview); err != nil {
			return nil, err
		}
		finalizeDesignerPreview(ctx, preview)
		return preview, nil
	}

	cur, err := InspectTableForDesigner(ctx, drv, sch, tbl)
	if err != nil {
		return nil, err
	}

	var alterMeta AlterTableMetadata
	if dialect.IsMySQLFamily() {
		alterMeta = collectMySQLAlterMetadataForDesigner(ctx, drv, sch, tbl, cur)
	}

	curColsByOrig := make(map[string]DesignerColumnSpec, len(cur.Columns))
	for _, c := range cur.Columns {
		curColsByOrig[strings.ToLower(c.Name)] = c
	}

	keptOrigCols := map[string]bool{}
	for _, wanted := range req.Columns {
		origKey := strings.ToLower(strings.TrimSpace(wanted.OrigName))
		if origKey == "" {
			// New column
			colName := strings.TrimSpace(wanted.Name)
			if colName == "" {
				continue
			}
			item := buildAddColumnDesignerItem(ctx, drv, dialect, sch, tbl, wanted, alterMeta)
			preview.Items = append(preview.Items, item)
			continue
		}
		keptOrigCols[origKey] = true
		existing, ok := curColsByOrig[origKey]
		if !ok {
			colName := strings.TrimSpace(wanted.Name)
			if colName == "" {
				continue
			}
			preview.Items = append(preview.Items, buildAddColumnDesignerItem(ctx, drv, dialect, sch, tbl, wanted, alterMeta))
			continue
		}

		curColName := existing.Name
		if strings.TrimSpace(wanted.Name) != "" && wanted.Name != existing.Name {
			renameItem := buildRenameColumnDesignerItem(ctx, drv, dialect, sch, tbl, existing.Name, wanted.Name, alterMeta)
			preview.Items = append(preview.Items, renameItem)
			curColName = wanted.Name
		}

		// Compare structural properties (ignoring pure rename just handled)
		a := toDriverColumnMeta(existing, dialect)
		b := toDriverColumnMeta(wanted, dialect)
		b.Name = curColName
		a.Name = curColName
		ignore := SchemaDiffIgnore{Comments: false, Collation: !dialect.IsMySQLFamily()}
		if columnsDiffer(dialect, b, a, ignore) {
			modItem := buildModifyColumnDesignerItem(ctx, drv, dialect, sch, tbl, curColName, existing, wanted, alterMeta)
			preview.Items = append(preview.Items, modItem)
		}
	}

	for _, existing := range cur.Columns {
		if !keptOrigCols[strings.ToLower(existing.Name)] {
			dropItem := buildDropColumnDesignerItem(ctx, drv, dialect, sch, tbl, existing, alterMeta)
			preview.Items = append(preview.Items, dropItem)
		}
	}

	// Compare secondary indexes
	curIdxByOrig := make(map[string]DesignerIndexSpec, len(cur.Indexes))
	for _, ix := range cur.Indexes {
		curIdxByOrig[strings.ToLower(ix.Name)] = ix
	}
	keptOrigIdx := map[string]bool{}
	for _, wanted := range req.Indexes {
		idxName := strings.TrimSpace(wanted.Name)
		if idxName == "" || len(wanted.Columns) == 0 {
			continue
		}
		origKey := strings.ToLower(strings.TrimSpace(wanted.OrigName))
		if origKey == "" {
			preview.Items = append(preview.Items, buildAddIndexDesignerItem(ctx, drv, dialect, sch, tbl, wanted, alterMeta))
			continue
		}
		keptOrigIdx[origKey] = true
		existing, ok := curIdxByOrig[origKey]
		if !ok {
			preview.Items = append(preview.Items, buildAddIndexDesignerItem(ctx, drv, dialect, sch, tbl, wanted, alterMeta))
			continue
		}
		if designerIndexesDiffer(existing, wanted) {
			preview.Items = append(preview.Items, buildDropIndexDesignerItem(ctx, drv, dialect, sch, tbl, existing, alterMeta))
			preview.Items = append(preview.Items, buildAddIndexDesignerItem(ctx, drv, dialect, sch, tbl, wanted, alterMeta))
		}
	}
	for _, existing := range cur.Indexes {
		if !keptOrigIdx[strings.ToLower(existing.Name)] {
			preview.Items = append(preview.Items, buildDropIndexDesignerItem(ctx, drv, dialect, sch, tbl, existing, alterMeta))
		}
	}

	// Compare MySQL table comment if modified
	if dialect.IsMySQLFamily() && strings.TrimSpace(req.TableComment) != strings.TrimSpace(cur.TableComment) {
		tblIdent := qualifyForDiff(dialect, sch, tbl)
		stmt := fmt.Sprintf("ALTER TABLE %s COMMENT = '%s', ALGORITHM=INPLACE, LOCK=NONE;", tblIdent, escapeMySQLString(req.TableComment))
		rb := fmt.Sprintf("ALTER TABLE %s COMMENT = '%s';", tblIdent, escapeMySQLString(cur.TableComment))
		preview.Items = append(preview.Items, DesignerDiffItem{
			Target:      "table",
			Action:      "modify",
			Name:        "COMMENT",
			Statement:   stmt,
			RollbackSQL: rb,
			Algorithm:   "INPLACE",
			Lock:        LockNone,
			Risk:        RiskLow,
			Reason:      i18n.T(ctx, "dba.designer_alter_comment_reason"),
		})
	}

	finalizeDesignerPreview(ctx, preview)
	return preview, nil
}

// BuildTableDesignPlan generates an executable, auditable ChangePlan from TableDesignRequest.
func BuildTableDesignPlan(ctx context.Context, drv driver.DBDriver, req TableDesignRequest) (*ChangePlan, error) {
	preview, err := PreviewTableDesign(ctx, drv, req)
	if err != nil {
		return nil, err
	}
	if len(preview.Items) == 0 {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.designer_no_changes"))
	}

	profile := drv.Profile()
	if preview.ProdBlocked {
		var altCmds []string
		for _, it := range preview.Items {
			if it.GhostCommand != "" {
				altCmds = append(altCmds, it.GhostCommand)
			} else if it.PtOscCommand != "" {
				altCmds = append(altCmds, it.PtOscCommand)
			}
		}
		hint := ""
		if len(altCmds) > 0 {
			hint = "\n" + i18n.T(ctx, "dba.designer_recommended_lockfree") + "\n" + strings.Join(altCmds, "\n")
		}
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.designer_prod_blocked_err", hint))
	}

	targets := preview.TargetTables
	if len(targets) == 0 {
		targets = []string{preview.Table}
	}

	var steps []PlanStep
	var rbStmts []string
	stepIdx := 0
	for _, targetTbl := range targets {
		for _, it := range preview.Items {
			stepIdx++
			stmt, rb := rewriteDesignerStepForTarget(profile.Dialect, preview.Schema, preview.Table, targetTbl, it)
			note := it.Reason
			if it.Algorithm != "" {
				note = fmt.Sprintf("[%s] %s", it.Algorithm, note)
			}
			steps = append(steps, PlanStep{
				Index:     stepIdx,
				Title:     fmt.Sprintf("%s · %s %s", targetTbl, strings.ToUpper(it.Action), it.Name),
				Statement: stmt,
				Lock:      it.Lock,
				Note:      strings.TrimSpace(note),
				OutsideTx: it.OutsideTx,
			})
			if strings.TrimSpace(rb) != "" {
				rbStmts = append(rbStmts, rb)
			}
		}
	}

	title := i18n.T(ctx, "dba.designer_plan_alter_title", preview.Table)
	if preview.Mode == "create" {
		title = i18n.T(ctx, "dba.designer_plan_create_title", preview.Table)
	} else if len(targets) > 1 {
		title = i18n.T(ctx, "dba.designer_plan_batch_title", preview.Table, len(targets))
	}

	targetObj := preview.Table
	if req.BatchGroup && strings.TrimSpace(req.GroupKey) != "" {
		targetObj = req.GroupKey
	}

	risk := preview.OverallRisk
	if risk == RiskRead {
		risk = RiskHigh
	}

	return &ChangePlan{
		ConnID:         profile.ID,
		Kind:           "table_design",
		Schema:         preview.Schema,
		Engine:         profile.Dialect,
		Env:            profile.Env,
		Title:          title,
		TargetObject:   targetObj,
		Risk:           risk,
		ConfirmMode:    ConfirmModeFor(profile.Env, risk),
		Warnings:       preview.Warnings,
		Steps:          steps,
		RollbackScript: strings.Join(rbStmts, "\n"),
	}, nil
}

func buildCreatePreview(ctx context.Context, dialect driver.Dialect, schema, table string, req TableDesignRequest, preview *TableDesignPreview) error {
	var cleanCols []DesignerColumnSpec
	for _, c := range req.Columns {
		if strings.TrimSpace(c.Name) != "" {
			cleanCols = append(cleanCols, c)
		}
	}
	if len(cleanCols) == 0 {
		return fmt.Errorf("%s", i18n.T(ctx, "dba.designer_min_one_col"))
	}

	det := &driver.TableDetail{
		Schema: schema,
		Table:  table,
	}
	for _, c := range cleanCols {
		cm := toDriverColumnMeta(c, dialect)
		det.Columns = append(det.Columns, cm)
		if c.PrimaryKey {
			det.PrimaryKeys = append(det.PrimaryKeys, c.Name)
		}
	}

	tblIdent := qualifyForDiff(dialect, schema, table)
	createSQL := synthesizeCreateTableForDesigner(dialect, schema, det, req)
	preview.Items = append(preview.Items, DesignerDiffItem{
		Target:      "table",
		Action:      "create",
		Name:        table,
		Statement:   createSQL,
		RollbackSQL: fmt.Sprintf("DROP TABLE IF EXISTS %s;", tblIdent),
		Algorithm:   "METADATA_ONLY",
		Lock:        LockMetadata,
		Risk:        RiskHigh,
		Reason:      i18n.T(ctx, "dba.designer_create_tbl_reason"),
	})

	for _, ix := range req.Indexes {
		if strings.TrimSpace(ix.Name) == "" || len(ix.Columns) == 0 {
			continue
		}
		dix := toDriverIndexMeta(ix)
		idxStmt, lock, outTx := buildAddIndexSQL(dialect, schema, table, dix.Name, dix)
		dropStmt, _ := buildDropIndexSQL(dialect, schema, table, dix.Name)
		algo := "INPLACE"
		if dialect == driver.DialectPostgres {
			algo = "CONCURRENTLY"
		}
		preview.Items = append(preview.Items, DesignerDiffItem{
			Target:      "index",
			Action:      "add",
			Name:        ix.Name,
			Statement:   idxStmt,
			RollbackSQL: dropStmt,
			Algorithm:   algo,
			Lock:        lock,
			Risk:        RiskLow,
			OutsideTx:   outTx,
			Reason:      i18n.T(ctx, "dba.designer_create_sec_idx_reason"),
		})
	}
	return nil
}

func synthesizeCreateTableForDesigner(dialect driver.Dialect, schema string, det *driver.TableDetail, req TableDesignRequest) string {
	tblIdent := qualifyForDiff(dialect, schema, det.Table)
	var b strings.Builder
	fmt.Fprintf(&b, "CREATE TABLE %s (\n", tblIdent)
	var lines []string
	for _, c := range det.Columns {
		if dialect.IsMySQLFamily() {
			lines = append(lines, fmt.Sprintf("  %s %s", quoteIdentFor(dialect, c.Name), buildMySQLColumnDefinition(c, true)))
			continue
		}
		t := strings.TrimSpace(c.Type)
		if t == "" {
			t = "TEXT"
		}
		if c.AutoIncrement && (strings.EqualFold(t, "INT") || strings.EqualFold(t, "INTEGER")) {
			t = "SERIAL"
		} else if c.AutoIncrement && strings.EqualFold(t, "BIGINT") {
			t = "BIGSERIAL"
		}
		l := fmt.Sprintf("  %s %s", quoteIdentFor(dialect, c.Name), t)
		if !c.Nullable {
			l += " NOT NULL"
		}
		if !c.AutoIncrement && (c.HasDefault || strings.TrimSpace(c.DefaultVal) != "") {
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
	b.WriteString("\n)")
	if dialect.IsMySQLFamily() {
		if eng := strings.TrimSpace(req.EngineName); eng != "" {
			fmt.Fprintf(&b, " ENGINE=%s", eng)
		} else {
			b.WriteString(" ENGINE=InnoDB")
		}
		if cmt := strings.TrimSpace(req.TableComment); cmt != "" {
			fmt.Fprintf(&b, " COMMENT='%s'", escapeMySQLString(cmt))
		}
	}
	b.WriteString(";")
	return b.String()
}

func collectMySQLAlterMetadataForDesigner(ctx context.Context, drv driver.DBDriver, schema, table string, cur *TableDesignState) AlterTableMetadata {
	meta := AlterTableMetadata{
		Env:        drv.Profile().Env,
		Host:       drv.Profile().Host,
		Port:       drv.Profile().Port,
		User:       drv.Profile().User,
		BinlogFormat: "ROW",
		Columns:    map[string]driver.ColumnMeta{},
	}
	if info, err := drv.ServerInfo(ctx); err == nil {
		meta.ServerVersion = info.Version
	} else {
		meta.ServerVersion = "8.0.36"
	}
	for _, c := range cur.Columns {
		meta.Columns[strings.ToLower(c.Name)] = toDriverColumnMeta(c, drv.Dialect())
		if c.PrimaryKey {
			meta.HasPrimaryKey = true
		}
	}
	if drv.RawDB() != nil {
		var dataLen, idxLen int64
		_ = drv.RawDB().QueryRowContext(ctx, `
			SELECT COALESCE(DATA_LENGTH, 0), COALESCE(INDEX_LENGTH, 0)
			FROM information_schema.TABLES WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?
		`, schema, table).Scan(&dataLen, &idxLen)
		meta.TableBytes = dataLen + idxLen
	}
	return meta
}

func runMySQLClausePrecheck(ctx context.Context, drv driver.DBDriver, schema, alterSQL string, meta AlterTableMetadata) *OnlineDDLPrecheck {
	if drv.RawDB() != nil {
		if p, err := PrecheckMySQLOnlineDDL(ctx, drv, schema, alterSQL); err == nil && p != nil {
			return p
		}
	}
	p, _ := AnalyzeMySQLAlterDDLWithLocale(schema, alterSQL, meta, i18n.FromContext(ctx))
	return p
}

func buildAddColumnDesignerItem(ctx context.Context, drv driver.DBDriver, dialect driver.Dialect, schema, table string, col DesignerColumnSpec, meta AlterTableMetadata) DesignerDiffItem {
	tblIdent := qualifyForDiff(dialect, schema, table)
	cm := toDriverColumnMeta(col, dialect)
	dropSQL := buildDropColumnSQL(dialect, schema, table, col.Name)
	if dialect.IsMySQLFamily() {
		rawAlter := fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s;", tblIdent, quoteIdentFor(dialect, col.Name), buildMySQLColumnDefinition(cm, true))
		pc := runMySQLClausePrecheck(ctx, drv, schema, rawAlter, meta)
		return designerItemFromMySQLPrecheck("column", "add", col.Name, rawAlter, dropSQL, pc, RiskHigh)
	}
	// PostgreSQL
	colType := strings.TrimSpace(cm.Type)
	if colType == "" {
		colType = "text"
	}
	stmt := fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", tblIdent, quoteIdentFor(dialect, col.Name), colType)
	if !cm.Nullable {
		stmt += " NOT NULL"
	}
	if cm.HasDefault || cm.DefaultVal != "" {
		stmt += " DEFAULT " + cm.DefaultVal
	}
	stmt += ";"
	return DesignerDiffItem{
		Target:      "column",
		Action:      "add",
		Name:        col.Name,
		Statement:   stmt,
		RollbackSQL: dropSQL,
		Algorithm:   "INSTANT",
		Lock:        LockMetadata,
		Risk:        RiskHigh,
		Reason:      i18n.T(ctx, "dba.designer_pg_add_col_reason"),
	}
}

func buildRenameColumnDesignerItem(ctx context.Context, drv driver.DBDriver, dialect driver.Dialect, schema, table, oldName, newName string, meta AlterTableMetadata) DesignerDiffItem {
	tblIdent := qualifyForDiff(dialect, schema, table)
	qOld := quoteIdentFor(dialect, oldName)
	qNew := quoteIdentFor(dialect, newName)
	stmt := fmt.Sprintf("ALTER TABLE %s RENAME COLUMN %s TO %s;", tblIdent, qOld, qNew)
	rb := fmt.Sprintf("ALTER TABLE %s RENAME COLUMN %s TO %s;", tblIdent, qNew, qOld)
	if dialect.IsMySQLFamily() {
		pc := runMySQLClausePrecheck(ctx, drv, schema, stmt, meta)
		return designerItemFromMySQLPrecheck("column", "rename", oldName+" → "+newName, stmt, rb, pc, RiskHigh)
	}
	return DesignerDiffItem{
		Target:      "column",
		Action:      "rename",
		Name:        oldName + " → " + newName,
		Statement:   stmt,
		RollbackSQL: rb,
		Algorithm:   "METADATA_ONLY",
		Lock:        LockMetadata,
		Risk:        RiskHigh,
		Reason:      i18n.T(ctx, "dba.designer_pg_rename_col_reason"),
	}
}

func buildModifyColumnDesignerItem(ctx context.Context, drv driver.DBDriver, dialect driver.Dialect, schema, table, colName string, cur, wanted DesignerColumnSpec, meta AlterTableMetadata) DesignerDiffItem {
	cmCur := toDriverColumnMeta(cur, dialect)
	cmWant := toDriverColumnMeta(wanted, dialect)
	cmWant.Name = colName
	cmCur.Name = colName
	if dialect.IsMySQLFamily() {
		tblIdent := qualifyForDiff(dialect, schema, table)
		stmt := fmt.Sprintf("ALTER TABLE %s MODIFY COLUMN %s %s;", tblIdent, quoteIdentFor(dialect, colName), buildMySQLColumnDefinition(cmWant, true))
		rb := fmt.Sprintf("ALTER TABLE %s MODIFY COLUMN %s %s;", tblIdent, quoteIdentFor(dialect, colName), buildMySQLColumnDefinition(cmCur, true))
		pc := runMySQLClausePrecheck(ctx, drv, schema, stmt, meta)
		return designerItemFromMySQLPrecheck("column", "modify", colName, stmt, rb, pc, RiskHigh)
	}
	stmt := buildPGModifyColumnSQL(schema, table, cmWant, cmCur)
	rb := buildPGModifyColumnSQL(schema, table, cmCur, cmWant)
	algo := "METADATA_ONLY"
	lock := LockMetadata
	reason := i18n.T(ctx, "dba.designer_pg_mod_meta_reason")
	if NormalizeTypeForDiff(dialect, cmWant.Type) != NormalizeTypeForDiff(dialect, cmCur.Type) && !isSafePGWiden(cmCur.Type, cmWant.Type) {
		algo = "TABLE_REWRITE"
		lock = LockExclusiveTable
		reason = i18n.T(ctx, "dba.designer_pg_mod_rewrite_reason")
	}
	return DesignerDiffItem{
		Target:      "column",
		Action:      "modify",
		Name:        colName,
		Statement:   stmt,
		RollbackSQL: rb,
		Algorithm:   algo,
		Lock:        lock,
		Risk:        RiskHigh,
		Reason:      reason,
	}
}

func buildDropColumnDesignerItem(ctx context.Context, drv driver.DBDriver, dialect driver.Dialect, schema, table string, cur DesignerColumnSpec, meta AlterTableMetadata) DesignerDiffItem {
	stmt := buildDropColumnSQL(dialect, schema, table, cur.Name)
	if dialect.IsMySQLFamily() {
		pc := runMySQLClausePrecheck(ctx, drv, schema, stmt, meta)
		item := designerItemFromMySQLPrecheck("column", "drop", cur.Name, stmt, "", pc, RiskDestructive)
		item.Risk = RiskDestructive
		return item
	}
	return DesignerDiffItem{
		Target:    "column",
		Action:    "drop",
		Name:      cur.Name,
		Statement: stmt,
		Algorithm: "METADATA_ONLY",
		Lock:      LockMetadata,
		Risk:      RiskDestructive,
		Reason:    i18n.T(ctx, "dba.designer_pg_drop_col_reason"),
	}
}

func buildAddIndexDesignerItem(ctx context.Context, drv driver.DBDriver, dialect driver.Dialect, schema, table string, ix DesignerIndexSpec, meta AlterTableMetadata) DesignerDiffItem {
	dix := toDriverIndexMeta(ix)
	dropSQL, dOut := buildDropIndexSQL(dialect, schema, table, dix.Name)
	_ = dOut
	if dialect.IsMySQLFamily() {
		tblIdent := qualifyForDiff(dialect, schema, table)
		cols := make([]string, len(dix.Columns))
		for i, c := range dix.Columns {
			cols[i] = quoteIdentFor(dialect, c)
		}
		kw := "INDEX"
		if dix.Unique {
			kw = "UNIQUE INDEX"
		}
		stmt := fmt.Sprintf("ALTER TABLE %s ADD %s %s (%s);", tblIdent, kw, quoteIdentFor(dialect, dix.Name), strings.Join(cols, ", "))
		pc := runMySQLClausePrecheck(ctx, drv, schema, stmt, meta)
		return designerItemFromMySQLPrecheck("index", "add", dix.Name, stmt, dropSQL, pc, RiskHigh)
	}
	stmt, lock, outTx := buildAddIndexSQL(dialect, schema, table, dix.Name, dix)
	return DesignerDiffItem{
		Target:      "index",
		Action:      "add",
		Name:        dix.Name,
		Statement:   stmt,
		RollbackSQL: dropSQL,
		Algorithm:   "CONCURRENTLY",
		Lock:        lock,
		Risk:        RiskLow,
		OutsideTx:   outTx,
		Reason:      i18n.T(ctx, "dba.designer_pg_add_idx_reason"),
	}
}

func buildDropIndexDesignerItem(ctx context.Context, drv driver.DBDriver, dialect driver.Dialect, schema, table string, ix DesignerIndexSpec, meta AlterTableMetadata) DesignerDiffItem {
	dix := toDriverIndexMeta(ix)
	dropSQL, dOut := buildDropIndexSQL(dialect, schema, table, dix.Name)
	createSQL, _, _ := buildAddIndexSQL(dialect, schema, table, dix.Name, dix)
	if dialect.IsMySQLFamily() {
		pc := runMySQLClausePrecheck(ctx, drv, schema, dropSQL, meta)
		item := designerItemFromMySQLPrecheck("index", "drop", dix.Name, dropSQL, createSQL, pc, RiskDestructive)
		item.Risk = RiskDestructive
		return item
	}
	return DesignerDiffItem{
		Target:      "index",
		Action:      "drop",
		Name:        dix.Name,
		Statement:   dropSQL,
		RollbackSQL: createSQL,
		Algorithm:   "CONCURRENTLY",
		Lock:        LockNone,
		Risk:        RiskDestructive,
		OutsideTx:   dOut,
		Reason:      i18n.T(ctx, "dba.designer_pg_drop_idx_reason"),
	}
}

func designerItemFromMySQLPrecheck(target, action, name, rawStmt, rollbackStmt string, pc *OnlineDDLPrecheck, defaultRisk RiskLevel) DesignerDiffItem {
	if pc == nil {
		return DesignerDiffItem{
			Target:      target,
			Action:      action,
			Name:        name,
			Statement:   rawStmt,
			RollbackSQL: rollbackStmt,
			Algorithm:   "INPLACE",
			Lock:        LockMetadata,
			Risk:        defaultRisk,
		}
	}
	lock := LockMetadata
	switch pc.OverallLock {
	case "NONE":
		lock = LockNone
	case "EXCLUSIVE", "SHARED":
		lock = LockExclusiveTable
	}
	stmt := pc.RecommendedSQL
	if stmt == "" || pc.OverallAlgorithm == "COPY" {
		stmt = rawStmt
	}
	reason := ""
	if len(pc.Clauses) > 0 {
		reason = pc.Clauses[0].Reason
	}
	return DesignerDiffItem{
		Target:       target,
		Action:       action,
		Name:         name,
		Statement:    stmt,
		RollbackSQL:  rollbackStmt,
		Algorithm:    pc.OverallAlgorithm,
		Lock:         lock,
		Risk:         defaultRisk,
		ProdBlocked:  pc.ProdBlocked,
		Reason:       reason,
		GhostCommand: pc.GhostCommand,
		PtOscCommand: pc.PtOscCommand,
	}
}

func finalizeDesignerPreview(ctx context.Context, p *TableDesignPreview) {
	var fwd, rb []string
	maxRisk := RiskRead
	rank := map[RiskLevel]int{RiskRead: 0, RiskLow: 1, RiskHigh: 2, RiskDestructive: 3}
	warnSeen := map[string]bool{}
	for _, it := range p.Items {
		if rank[it.Risk] > rank[maxRisk] {
			maxRisk = it.Risk
		}
		if it.ProdBlocked {
			p.ProdBlocked = true
			w := i18n.T(ctx, "dba.designer_warn_prod_blocked", p.Table, it.Name)
			if !warnSeen[w] {
				warnSeen[w] = true
				p.Warnings = append(p.Warnings, w)
			}
		} else if it.Algorithm == "COPY" || it.Algorithm == "TABLE_REWRITE" {
			w := i18n.T(ctx, "dba.designer_warn_table_rewrite", it.Name, it.Algorithm)
			if !warnSeen[w] {
				warnSeen[w] = true
				p.Warnings = append(p.Warnings, w)
			}
		}
		fwd = append(fwd, it.Statement)
		if strings.TrimSpace(it.RollbackSQL) != "" {
			rb = append(rb, it.RollbackSQL)
		}
	}
	p.OverallRisk = maxRisk
	p.CombinedScript = strings.Join(fwd, "\n\n")
	p.RollbackScript = strings.Join(rb, "\n\n")
}

func toDriverColumnMeta(c DesignerColumnSpec, dialect driver.Dialect) driver.ColumnMeta {
	def := strings.TrimSpace(c.DefaultExpr)
	return driver.ColumnMeta{
		Name:          strings.TrimSpace(c.Name),
		Type:          strings.TrimSpace(c.Type),
		Nullable:      c.Nullable,
		PrimaryKey:    c.PrimaryKey,
		AutoIncrement: c.AutoIncrement,
		HasDefault:    c.HasDefault || def != "",
		DefaultVal:    def,
		Comment:       c.Comment,
		Collation:     c.Collation,
	}
}

func toDriverIndexMeta(ix DesignerIndexSpec) driver.IndexMeta {
	return driver.IndexMeta{
		Name:         strings.TrimSpace(ix.Name),
		Columns:      append([]string(nil), ix.Columns...),
		Unique:       ix.Unique,
		Origin:       strings.TrimSpace(ix.Method),
		PartialWhere: strings.TrimSpace(ix.PartialWhere),
	}
}

func designerIndexesDiffer(a, b DesignerIndexSpec) bool {
	if a.Name != b.Name || a.Unique != b.Unique {
		return true
	}
	if strings.TrimSpace(a.PartialWhere) != strings.TrimSpace(b.PartialWhere) {
		return true
	}
	if len(a.Columns) != len(b.Columns) {
		return true
	}
	for i := range a.Columns {
		if !strings.EqualFold(strings.TrimSpace(a.Columns[i]), strings.TrimSpace(b.Columns[i])) {
			return true
		}
	}
	return false
}

func isSafePGWiden(oldType, newType string) bool {
	o := strings.ToLower(strings.TrimSpace(oldType))
	n := strings.ToLower(strings.TrimSpace(newType))
	if o == n {
		return true
	}
	if strings.HasPrefix(o, "varchar") || strings.HasPrefix(o, "character varying") {
		if n == "text" {
			return true
		}
	}
	return false
}

func perShardPGIndexName(baseIdx, templateTbl, targetTbl string) string {
	var cand string
	if templateTbl != "" && strings.Contains(baseIdx, templateTbl) {
		cand = strings.ReplaceAll(baseIdx, templateTbl, targetTbl)
	} else {
		cand = baseIdx + "_" + targetTbl
	}
	const maxPGIdentLen = 63
	if len(cand) <= maxPGIdentLen {
		return cand
	}
	suffix := "_" + targetTbl
	if len(suffix) >= maxPGIdentLen {
		return cand[len(cand)-maxPGIdentLen:]
	}
	prefix := baseIdx
	if len(prefix) > maxPGIdentLen-len(suffix) {
		prefix = prefix[:maxPGIdentLen-len(suffix)]
	}
	return strings.TrimRight(prefix, "_") + suffix
}

func rewriteDesignerStepForTarget(dialect driver.Dialect, schema, templateTbl, targetTbl string, it DesignerDiffItem) (string, string) {
	stmt := it.Statement
	rb := it.RollbackSQL
	if templateTbl == "" || targetTbl == "" || templateTbl == targetTbl {
		return stmt, rb
	}
	oldTblIdent := qualifyForDiff(dialect, schema, templateTbl)
	newTblIdent := qualifyForDiff(dialect, schema, targetTbl)
	stmt = strings.ReplaceAll(stmt, oldTblIdent, newTblIdent)
	rb = strings.ReplaceAll(rb, oldTblIdent, newTblIdent)

	if dialect == driver.DialectPostgres && it.Target == "index" && strings.TrimSpace(it.Name) != "" {
		shardIdx := perShardPGIndexName(it.Name, templateTbl, targetTbl)
		oldQualIdx := qualifyForDiff(dialect, schema, it.Name)
		newQualIdx := qualifyForDiff(dialect, schema, shardIdx)
		stmt = strings.ReplaceAll(stmt, oldQualIdx, newQualIdx)
		rb = strings.ReplaceAll(rb, oldQualIdx, newQualIdx)
		oldBareIdx := quoteIdentFor(dialect, it.Name)
		newBareIdx := quoteIdentFor(dialect, shardIdx)
		stmt = strings.ReplaceAll(stmt, oldBareIdx, newBareIdx)
		rb = strings.ReplaceAll(rb, oldBareIdx, newBareIdx)
	}
	return stmt, rb
}
