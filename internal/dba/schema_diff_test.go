package dba

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/store"
)

func TestNormalizeTypeForDiff_MySQLAndPostgres(t *testing.T) {
	if NormalizeTypeForDiff(driver.DialectMySQL, "int(11)") != NormalizeTypeForDiff(driver.DialectMySQL, "integer") {
		t.Fatalf("expected int(11) == integer")
	}
	if NormalizeTypeForDiff(driver.DialectMySQL, "tinyint(1)") == NormalizeTypeForDiff(driver.DialectMySQL, "tinyint(4)") {
		t.Fatalf("tinyint(1) bool hint must stay distinct from tinyint(4)")
	}
	if NormalizeTypeForDiff(driver.DialectPostgres, "character varying(120)") != NormalizeTypeForDiff(driver.DialectPostgres, "varchar(120)") {
		t.Fatalf("expected character varying(120) == varchar(120)")
	}
	if NormalizeDefaultForDiff(driver.DialectPostgres, "'active'::character varying") != "'active'" {
		t.Fatalf("expected PG type-cast default normalized")
	}
}

func TestSchemaDiff_StagingToProdForwardZeroDiffAndRollbackRestores(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()

	seedDB := func(path, id, name string, env driver.EnvTag, stmts []string) driver.DBDriver {
		d, err := driver.OpenSQLiteTarget(driver.ConnectionProfile{
			ID:      id,
			Name:    name,
			Dialect: driver.DialectSQLite,
			Env:     env,
			SQLite:  &driver.SQLiteConfig{FilePath: path, Mode: "rw"},
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range stmts {
			if _, err := d.RawDB().ExecContext(ctx, q); err != nil {
				t.Fatalf("seed %s (%q): %v", name, q, err)
			}
		}
		return d
	}

	stagingStmts := []string{
		`CREATE TABLE accounts (id INTEGER PRIMARY KEY, email TEXT NOT NULL, tier TEXT NOT NULL DEFAULT 'free');`,
		`CREATE INDEX idx_accounts_email ON accounts(email);`,
		`CREATE TABLE audit_events (id INTEGER PRIMARY KEY, kind TEXT NOT NULL);`,
		`CREATE INDEX idx_audit_kind ON audit_events(kind);`,
		`CREATE VIEW v_accounts AS SELECT id, email, tier FROM accounts;`,
		`CREATE TRIGGER tr_accounts_ai AFTER INSERT ON accounts BEGIN INSERT INTO audit_events(kind) VALUES ('acct_new'); END;`,
	}

	prodInitialStmts := []string{
		`CREATE TABLE accounts (id INTEGER PRIMARY KEY, email TEXT NOT NULL, legacy_code TEXT);`,
		`CREATE INDEX idx_accounts_legacy ON accounts(legacy_code);`,
		`CREATE TABLE legacy_temp (id INTEGER PRIMARY KEY, note TEXT);`,
		`CREATE VIEW v_accounts AS SELECT id, email, legacy_code FROM accounts;`,
	}

	stagingDrv := seedDB(filepath.Join(dir, "staging.db"), "stg", "STAGING-DB", driver.EnvStaging, stagingStmts)
	defer stagingDrv.Close()
	prodDrv := seedDB(filepath.Join(dir, "prod.db"), "prd", "PROD-DB", driver.EnvProd, prodInitialStmts)
	defer prodDrv.Close()
	prodOrigSnap := seedDB(filepath.Join(dir, "prod_orig.db"), "prd-orig", "PROD-ORIG", driver.EnvDev, prodInitialStmts)
	defer prodOrigSnap.Close()

	st, err := store.Open(filepath.Join(dir, "meta.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	rep, err := RunSchemaDiff(ctx, stagingDrv, prodDrv, nil, nil, SchemaDiffRequest{
		SourceConnID: "stg",
		SourceSchema: "main",
		TargetConnID: "prd",
		TargetSchema: "main",
	}, nil)
	if err != nil {
		t.Fatalf("RunSchemaDiff err: %v", err)
	}
	if len(rep.Entries) == 0 || rep.DestructiveCount == 0 {
		t.Fatalf("expected non-empty diff with destructive items, got %+v", rep)
	}

	// Guardrail check: on PROD target, destructive entries MUST have DefaultSelected = false!
	var allIDs []string
	for _, e := range rep.Entries {
		allIDs = append(allIDs, e.ID)
		if e.Destructive && e.DefaultSelected {
			t.Fatalf("PROD guardrail violated: destructive entry %s had DefaultSelected=true", e.ObjectName)
		}
	}

	// 1. Apply Forward synchronization (including all entries) -> PROD should reach ZERO diff vs STAGING.
	fwdPlan, err := BuildSchemaDiffPlan(prodDrv, rep, allIDs, "forward")
	if err != nil {
		t.Fatalf("BuildSchemaDiffPlan forward err: %v", err)
	}
	confirmText := prodDrv.Profile().Name + "/" + fwdPlan.TargetObject
	if _, err := ApplyPlan(ctx, st, prodDrv, fwdPlan, confirmText, "test", nil); err != nil {
		t.Fatalf("ApplyPlan forward failed: %v\nScript:\n%s", err, fwdPlan.CombinedScript)
	}

	afterFwd, err := RunSchemaDiff(ctx, stagingDrv, prodDrv, nil, nil, SchemaDiffRequest{
		SourceConnID: "stg", SourceSchema: "main", TargetConnID: "prd", TargetSchema: "main",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(afterFwd.Entries) != 0 {
		t.Fatalf("expected ZERO diff after forward apply, still found %d entries: %+v", len(afterFwd.Entries), afterFwd.Entries)
	}

	// 2. Apply Rollback plan -> PROD should be restored to exact pre-forward state (zero diff vs prodOrigSnap).
	rbkPlan, err := BuildSchemaDiffPlan(prodDrv, rep, allIDs, "rollback")
	if err != nil {
		t.Fatalf("BuildSchemaDiffPlan rollback err: %v", err)
	}
	if _, err := ApplyPlan(ctx, st, prodDrv, rbkPlan, confirmText, "test", nil); err != nil {
		t.Fatalf("ApplyPlan rollback failed: %v\nScript:\n%s", err, rbkPlan.CombinedScript)
	}

	afterRollback, err := RunSchemaDiff(ctx, prodOrigSnap, prodDrv, nil, nil, SchemaDiffRequest{
		SourceConnID: "prd-orig", SourceSchema: "main", TargetConnID: "prd", TargetSchema: "main",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(afterRollback.Entries) != 0 {
		t.Fatalf("expected ZERO diff vs original snapshot after rollback, still found %d entries: %+v", len(afterRollback.Entries), afterRollback.Entries)
	}
}

func TestSchemaDiff_TargetSchemaRewrite_MySQLColumnAttrs_PGTriggersAndColumns(t *testing.T) {
	// 1. Cross-schema view, trigger, and new-table DDL rewriting (MySQL, Postgres, SQLite ATTACHed)
	mysqlView := viewSnapshot{
		name:   "v_active_orders",
		schema: "staging_db",
		body:   "select `staging_db`.`orders`.`id` AS `id` from `staging_db`.`orders` where (`staging_db`.`orders`.`note` = 'staging_db.keep')",
	}
	renderedMyView := renderViewCreateSQL(driver.DialectMySQL, "prod_db", mysqlView)
	if !strings.Contains(renderedMyView, "CREATE OR REPLACE VIEW `prod_db`.`v_active_orders`") ||
		!strings.Contains(renderedMyView, "from `prod_db`.`orders`") ||
		strings.Contains(renderedMyView, "`staging_db`.") ||
		!strings.Contains(renderedMyView, "'staging_db.keep'") {
		t.Fatalf("unexpected MySQL view target rewrite: %s", renderedMyView)
	}

	mysqlTrig := triggerSnapshot{
		name:   "trg_orders_audit",
		table:  "orders",
		schema: "staging_db",
		timing: "AFTER",
		event:  "INSERT",
		body:   "BEGIN INSERT INTO staging_db.audit_log(id) VALUES (NEW.id); END",
	}
	renderedMyTrig := renderTriggerCreateSQL(driver.DialectMySQL, "prod_db", mysqlTrig)
	if !strings.Contains(renderedMyTrig, "CREATE TRIGGER `prod_db`.`trg_orders_audit`") ||
		!strings.Contains(renderedMyTrig, "ON `prod_db`.`orders`") ||
		!strings.Contains(renderedMyTrig, "INTO `prod_db`.audit_log") {
		t.Fatalf("unexpected MySQL trigger target rewrite: %s", renderedMyTrig)
	}

	pgTrig := triggerSnapshot{
		name:   "trg_updated_at",
		table:  "orders",
		schema: "stg_schema",
		rawSQL: `CREATE TRIGGER trg_updated_at BEFORE UPDATE ON stg_schema.orders FOR EACH ROW EXECUTE FUNCTION stg_schema.set_updated_at()`,
	}
	renderedPGTrig := renderTriggerCreateSQL(driver.DialectPostgres, "prod_schema", pgTrig)
	if !strings.Contains(renderedPGTrig, `ON "prod_schema"."orders"`) ||
		!strings.Contains(renderedPGTrig, `EXECUTE FUNCTION "prod_schema".set_updated_at()`) ||
		strings.Contains(renderedPGTrig, "stg_schema") {
		t.Fatalf("unexpected PG trigger target rewrite: %s", renderedPGTrig)
	}

	pgNewTblSteps := buildCreateTableForwardSteps(driver.DialectPostgres, "prod_schema", tableSnapshot{
		detail: &driver.TableDetail{
			Schema: "stg_schema",
			Table:  "new_tbl",
			Columns: []driver.ColumnMeta{
				{Name: "id", Type: "bigint", Nullable: false},
			},
			PrimaryKeys: []string{"id"},
		},
		createTableSQL: `CREATE TABLE "stg_schema"."new_tbl" ("id" bigint NOT NULL);`,
	})
	if len(pgNewTblSteps) == 0 || !strings.Contains(pgNewTblSteps[0].Statement, `CREATE TABLE "prod_schema"."new_tbl"`) {
		t.Fatalf("unexpected PG new table target schema: %+v", pgNewTblSteps)
	}

	sqliteTrig := triggerSnapshot{
		name:   "trg_items",
		table:  "items",
		schema: "stg_aux",
		rawSQL: `CREATE TRIGGER trg_items AFTER INSERT ON items BEGIN SELECT 1; END`,
	}
	renderedSQLiteTrig := renderTriggerCreateSQL(driver.DialectSQLite, "prd_aux", sqliteTrig)
	if !strings.Contains(renderedSQLiteTrig, `CREATE TRIGGER "prd_aux"."trg_items"`) || !strings.Contains(renderedSQLiteTrig, `ON items`) {
		t.Fatalf("unexpected SQLite attached trigger rewrite: %s", renderedSQLiteTrig)
	}

	// 2. MySQL MODIFY COLUMN & ADD COLUMN preserve AUTO_INCREMENT, ON UPDATE, COMMENT and quote DEFAULTs properly
	autoCol := driver.ColumnMeta{
		Name:          "id",
		Type:          "bigint unsigned",
		Nullable:      false,
		AutoIncrement: true,
		Extra:         "auto_increment",
		Comment:       "primary id",
	}
	modAuto := buildModifyColumnSQL(driver.DialectMySQL, "prod_db", "orders", autoCol)
	if !strings.Contains(modAuto, "AUTO_INCREMENT") || !strings.Contains(modAuto, "COMMENT 'primary id'") {
		t.Fatalf("MODIFY COLUMN lost AUTO_INCREMENT or COMMENT: %s", modAuto)
	}

	strDefCol := driver.ColumnMeta{
		Name:       "status",
		Type:       "varchar(32)",
		Nullable:   false,
		HasDefault: true,
		DefaultVal: "pending's",
	}
	modStr := buildModifyColumnSQL(driver.DialectMySQL, "prod_db", "orders", strDefCol)
	if !strings.Contains(modStr, "DEFAULT 'pending''s'") {
		t.Fatalf("MODIFY COLUMN did not quote string default: %s", modStr)
	}

	emptyStrCol := driver.ColumnMeta{
		Name:       "remark",
		Type:       "varchar(64)",
		Nullable:   false,
		HasDefault: true,
		DefaultVal: "",
	}
	addEmpty := buildAddColumnSQL(driver.DialectMySQL, "prod_db", "orders", emptyStrCol)
	if !strings.Contains(addEmpty, "DEFAULT ''") {
		t.Fatalf("ADD COLUMN lost empty string default: %s", addEmpty)
	}

	numCol := driver.ColumnMeta{
		Name:       "retry_cnt",
		Type:       "int",
		Nullable:   false,
		HasDefault: true,
		DefaultVal: "0",
	}
	modNum := buildModifyColumnSQL(driver.DialectMySQL, "prod_db", "orders", numCol)
	if !strings.Contains(modNum, "DEFAULT 0") || strings.Contains(modNum, "DEFAULT '0'") {
		t.Fatalf("numeric default should remain unquoted: %s", modNum)
	}

	tsCol := driver.ColumnMeta{
		Name:       "updated_at",
		Type:       "datetime",
		Nullable:   false,
		HasDefault: true,
		DefaultVal: "CURRENT_TIMESTAMP",
		Extra:      "DEFAULT_GENERATED on update CURRENT_TIMESTAMP",
	}
	modTS := buildModifyColumnSQL(driver.DialectMySQL, "prod_db", "orders", tsCol)
	if !strings.Contains(modTS, "DEFAULT CURRENT_TIMESTAMP") || !strings.Contains(modTS, "ON UPDATE CURRENT_TIMESTAMP") {
		t.Fatalf("temporal default/on-update malformed: %s", modTS)
	}

	// 3. PG MODIFY COLUMN emits TYPE, SET/DROP NOT NULL, and SET/DROP DEFAULT
	pgMod := buildPGModifyColumnSQL("public", "orders",
		driver.ColumnMeta{Name: "status", Type: "varchar(64)", Nullable: false, HasDefault: true, DefaultVal: "'open'::character varying"},
		driver.ColumnMeta{Name: "status", Type: "varchar(32)", Nullable: true, HasDefault: false, DefaultVal: ""},
	)
	if !strings.Contains(pgMod, "ALTER COLUMN \"status\" TYPE varchar(64)") ||
		!strings.Contains(pgMod, "ALTER COLUMN \"status\" SET NOT NULL") ||
		!strings.Contains(pgMod, "ALTER COLUMN \"status\" SET DEFAULT 'open'::character varying") {
		t.Fatalf("unexpected PG ALTER COLUMN statement: %s", pgMod)
	}

	// 4. PG trigger composite keys prevent same-named triggers on different tables from colliding
	k1 := triggerDiffKey(driver.DialectPostgres, "users", "trg_updated_at")
	k2 := triggerDiffKey(driver.DialectPostgres, "orders", "trg_updated_at")
	if k1 == k2 {
		t.Fatalf("expected distinct PG trigger keys for different tables, both got %q", k1)
	}
}
