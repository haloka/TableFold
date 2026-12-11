package dba

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/store"
)

func openTestSQLiteEnv(t *testing.T, seedSQL string) (*store.Store, driver.DBDriver, string) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "target.db")
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open memory store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	drv, err := driver.OpenSQLiteTarget(driver.ConnectionProfile{
		ID:      "sqlite-test",
		Name:    "sqlite-test",
		Dialect: driver.DialectSQLite,
		Env:     driver.EnvDev,
		SQLite:  &driver.SQLiteConfig{FilePath: dbPath, Mode: "rw"},
	})
	if err != nil {
		t.Fatalf("open target sqlite: %v", err)
	}
	t.Cleanup(func() { _ = drv.Close() })

	if _, err := drv.RawDB().ExecContext(ctx, seedSQL); err != nil {
		t.Fatalf("seed target sqlite: %v", err)
	}
	return st, drv, dir
}

func TestSQLite12StepRebuildSuccessAndZeroSchemaDiff(t *testing.T) {
	ctx := context.Background()
	st, drv, _ := openTestSQLiteEnv(t, `
		CREATE TABLE categories (id INTEGER PRIMARY KEY, title TEXT NOT NULL);
		INSERT INTO categories VALUES (1, 'books'), (2, 'games');

		CREATE TABLE products (
			id INTEGER PRIMARY KEY,
			cat_id INTEGER NOT NULL REFERENCES categories(id),
			sku TEXT NOT NULL,
			price TEXT NOT NULL
		);
		INSERT INTO products VALUES (10, 1, 'BK-01', '99'), (11, 2, 'GM-02', '199');

		CREATE UNIQUE INDEX idx_products_sku ON products(sku);
		CREATE TABLE audit_events (msg TEXT);
		CREATE TRIGGER tr_products_insert AFTER INSERT ON products BEGIN
			INSERT INTO audit_events VALUES ('inserted:' || NEW.id);
		END;
		CREATE VIEW v_product_summary AS SELECT p.id, p.sku, c.title AS cat FROM products p JOIN categories c ON c.id = p.cat_id;
	`)

	plan, err := PlanSQLiteRebuild(ctx, drv, RebuildRequest{
		Schema: "main",
		Table:  "products",
		Strict: true,
		Columns: []RebuildColumnSpec{
			{Name: "id", SourceColumn: "id", Type: "INTEGER", NotNull: true, PrimaryKey: 1},
			{Name: "cat_id", SourceColumn: "cat_id", Type: "INTEGER", NotNull: true},
			{Name: "sku", SourceColumn: "sku", Type: "TEXT", NotNull: true},
			{Name: "price", SourceColumn: "price", Type: "INTEGER", NotNull: true, CastMode: "cast"},
		},
		ForeignKeys: []driver.ForeignKeyMeta{
			{ID: 0, Columns: []string{"cat_id"}, RefTable: "categories", RefColumns: []string{"id"}},
		},
	})
	if err != nil {
		t.Fatalf("PlanSQLiteRebuild: %v", err)
	}
	if len(plan.Steps) != 12 {
		t.Fatalf("expected 12 rebuild steps, got %d", len(plan.Steps))
	}
	// Dependent view v_product_summary must be detected & dropped in Step 5 before Step 9 RENAME!
	if !strings.Contains(plan.Steps[4].Statement, "v_product_summary") {
		t.Fatalf("expected Step 5 DROP VIEW for dependent view, got: %s", plan.Steps[4].Statement)
	}

	if _, err := ApplyPlan(ctx, st, drv, plan, "", "", nil); err != nil {
		t.Fatalf("ApplyPlan rebuild failed: %v", err)
	}

	// Verify STRICT enabled, price converted to integer storage class, index/trigger/view all preserved, and foreign_keys=ON restored!
	det, err := drv.DescribeTable(ctx, "main", "products")
	if err != nil {
		t.Fatalf("DescribeTable after rebuild: %v", err)
	}
	if !det.Strict {
		t.Fatalf("expected STRICT flag after rebuild")
	}
	if len(det.Triggers) != 1 || det.Triggers[0].Name != "tr_products_insert" {
		t.Fatalf("expected trigger restored cleanly, got %+v", det.Triggers)
	}
	var hasSKUIdx bool
	for _, ix := range det.Indexes {
		if ix.Name == "idx_products_sku" && ix.Unique {
			hasSKUIdx = true
		}
	}
	if !hasSKUIdx {
		t.Fatalf("expected idx_products_sku restored, got %+v", det.Indexes)
	}
	var typeofPrice string
	var priceVal int64
	if err := drv.RawDB().QueryRowContext(ctx, `SELECT typeof(price), price FROM products WHERE id = 10`).Scan(&typeofPrice, &priceVal); err != nil {
		t.Fatalf("query rebuilt row: %v", err)
	}
	if typeofPrice != "integer" || priceVal != 99 {
		t.Fatalf("expected integer 99 after cast rebuild, got typeof=%s val=%d", typeofPrice, priceVal)
	}
	var viewCnt int
	if err := drv.RawDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM v_product_summary`).Scan(&viewCnt); err != nil || viewCnt != 2 {
		t.Fatalf("expected dependent view restored & queryable with 2 rows, got cnt=%d err=%v", viewCnt, err)
	}
	var fkEnabled int
	if err := drv.RawDB().QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&fkEnabled); err != nil || fkEnabled != 1 {
		t.Fatalf("expected PRAGMA foreign_keys restored to ON (1), got %d err=%v", fkEnabled, err)
	}
}

func TestSQLite12StepRebuildRollsBackOnFKViolation(t *testing.T) {
	ctx := context.Background()
	st, drv, _ := openTestSQLiteEnv(t, `
		CREATE TABLE parents (id INTEGER PRIMARY KEY);
		INSERT INTO parents VALUES (1);
		CREATE TABLE children (id INTEGER PRIMARY KEY, parent_id INTEGER NOT NULL);
		INSERT INTO children VALUES (10, 999); -- invalid parent_id before FK added!
	`)

	plan, err := PlanSQLiteRebuild(ctx, drv, RebuildRequest{
		Schema: "main",
		Table:  "children",
		Columns: []RebuildColumnSpec{
			{Name: "id", SourceColumn: "id", Type: "INTEGER", NotNull: true, PrimaryKey: 1},
			{Name: "parent_id", SourceColumn: "parent_id", Type: "INTEGER", NotNull: true},
		},
		ForeignKeys: []driver.ForeignKeyMeta{
			{ID: 0, Columns: []string{"parent_id"}, RefTable: "parents", RefColumns: []string{"id"}},
		},
	})
	if err != nil {
		t.Fatalf("PlanSQLiteRebuild: %v", err)
	}

	if _, err := ApplyPlan(ctx, st, drv, plan, "", "", nil); err == nil || !strings.Contains(err.Error(), "ROLLBACK") {
		t.Fatalf("expected Step 11 foreign_key_check failure & ROLLBACK, got err=%v", err)
	}

	// Original table and row must remain completely intact and no _tf_new_children leftover.
	var pid int64
	if err := drv.RawDB().QueryRowContext(ctx, `SELECT parent_id FROM children WHERE id = 10`).Scan(&pid); err != nil || pid != 999 {
		t.Fatalf("expected original data intact after rollback, got pid=%d err=%v", pid, err)
	}
	var leftover int
	_ = drv.RawDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_schema WHERE name = '_tf_new_children'`).Scan(&leftover)
	if leftover != 0 {
		t.Fatalf("expected zero leftover temp table after rollback, got %d", leftover)
	}
}

func TestSQLiteWithoutRowIDOrphanLocatorAndDBAUtilities(t *testing.T) {
	ctx := context.Background()
	st, drv, dir := openTestSQLiteEnv(t, `
		PRAGMA foreign_keys = OFF;
		CREATE TABLE tenants (tenant_id TEXT PRIMARY KEY);
		INSERT INTO tenants VALUES ('t1');
		CREATE TABLE members (
			tenant_id TEXT NOT NULL REFERENCES tenants(tenant_id),
			user_id TEXT NOT NULL,
			amount INT,
			PRIMARY KEY (tenant_id, user_id)
		) WITHOUT ROWID;
		INSERT INTO members VALUES ('t1', 'u1', 100), ('missing_tenant', 'u2', 'bad-int');
		PRAGMA foreign_keys = ON;
	`)

	// 1. Health check must detect WITHOUT ROWID orphan and produce working LEFT JOIN locator SQL.
	hr, err := RunHealthCheck(ctx, drv, "main", []string{"quick_check", "integrity_check", "foreign_key_check"}, nil)
	if err != nil {
		t.Fatalf("RunHealthCheck: %v", err)
	}
	if len(hr.FKViolations) != 1 {
		t.Fatalf("expected 1 FK violation, got %+v", hr.FKViolations)
	}
	viol := hr.FKViolations[0]
	if !viol.WithoutRowID || !strings.Contains(viol.JumpSQL, "LEFT JOIN") {
		t.Fatalf("expected WITHOUT ROWID LEFT JOIN locator SQL, got %+v", viol)
	}
	// Run the generated JumpSQL to verify it returns the exact orphan row ('missing_tenant', 'u2').
	var tid, uid string
	var amt any
	if err := drv.RawDB().QueryRowContext(ctx, viol.JumpSQL).Scan(&tid, &uid, &amt); err != nil {
		t.Fatalf("generated orphan JumpSQL failed (%s): %v", viol.JumpSQL, err)
	}
	if tid != "missing_tenant" || uid != "u2" {
		t.Fatalf("unexpected orphan row from JumpSQL: %q %q", tid, uid)
	}

	// 2. AffinityScan must flag column 'amount' (1 drifted TEXT row).
	af, err := RunAffinityScan(ctx, drv, "main", "members", "full", nil)
	if err != nil {
		t.Fatalf("RunAffinityScan: %v", err)
	}
	var foundDrift bool
	for _, c := range af.Columns {
		if c.Column == "amount" && c.Affinity == "INTEGER" && c.DriftCount == 1 {
			foundDrift = true
		}
	}
	if !foundDrift {
		t.Fatalf("expected 1 drift row on members.amount, got %+v", af.Columns)
	}

	// 3. Dbstat + FileStatus + Checkpoint + VACUUM INTO + quick_check.
	rows, err := RunSQLiteDbstat(ctx, drv, "main", nil)
	if err != nil || len(rows) == 0 {
		t.Fatalf("RunSQLiteDbstat failed: len=%d err=%v", len(rows), err)
	}
	fs, err := SQLiteFileStatus(ctx, drv, "main")
	if err != nil || fs.PageSize <= 0 {
		t.Fatalf("SQLiteFileStatus failed: %+v err=%v", fs, err)
	}
	cp, err := SQLiteCheckpoint(ctx, st, drv, "main", "PASSIVE", "")
	if err != nil || cp.Mode != "PASSIVE" {
		t.Fatalf("SQLiteCheckpoint failed: %+v err=%v", cp, err)
	}
	backupPath := filepath.Join(dir, "backup_clean.db")
	vRes, err := SQLiteVacuumInto(ctx, st, drv, "main", backupPath, dir, "", nil)
	if err != nil || vRes["quickCheck"] != "ok" {
		t.Fatalf("SQLiteVacuumInto failed: %+v err=%v", vRes, err)
	}
}

func TestSQLite12StepRebuild_PreservesDateBooleanDecimalAndAny(t *testing.T) {
	ctx := context.Background()
	st, drv, _ := openTestSQLiteEnv(t, `
		CREATE TABLE events (
			id INTEGER PRIMARY KEY,
			d DATE,
			dt DATETIME,
			active BOOLEAN,
			amount DECIMAL(10,2)
		);
		INSERT INTO events VALUES
			(1, '2026-12-09', '2026-12-09 09:30:00', 'true', '19.95'),
			(2, '2026-01-15', '2026-01-15 00:00:00', 'false', 'bad_num'),
			(3, '2026-02-20', '2026-02-20 12:00:00', 'invalid_bool', '-42.5');

		CREATE TABLE strict_events (
			id INTEGER PRIMARY KEY,
			payload ANY
		) STRICT;
		INSERT INTO strict_events VALUES (1, '2026-12-09'), (2, 123);
	`)

	// 1. Rebuild non-strict table with CastMode='cast' on DATE/DATETIME/BOOLEAN/DECIMAL.
	planCast, err := PlanSQLiteRebuild(ctx, drv, RebuildRequest{
		Schema: "main",
		Table:  "events",
		Columns: []RebuildColumnSpec{
			{Name: "id", SourceColumn: "id", Type: "INTEGER", NotNull: true, PrimaryKey: 1},
			{Name: "d", SourceColumn: "d", Type: "DATE", CastMode: "cast"},
			{Name: "dt", SourceColumn: "dt", Type: "DATETIME", CastMode: "cast"},
			{Name: "active", SourceColumn: "active", Type: "BOOLEAN", CastMode: "cast"},
			{Name: "amount", SourceColumn: "amount", Type: "DECIMAL(10,2)", CastMode: "cast"},
		},
	})
	if err != nil {
		t.Fatalf("PlanSQLiteRebuild cast: %v", err)
	}
	if _, err := ApplyPlan(ctx, st, drv, planCast, "", "", nil); err != nil {
		t.Fatalf("ApplyPlan cast: %v\nScript:\n%s", err, planCast.CombinedScript)
	}

	var dType, dtType, d1, dt1, amt2 string
	var act1, act2 int
	var act3 string
	var amt1, amt3 float64
	if err := drv.RawDB().QueryRowContext(ctx, `SELECT typeof(d), d || '', typeof(dt), dt || '', active, amount FROM events WHERE id = 1`).Scan(&dType, &d1, &dtType, &dt1, &act1, &amt1); err != nil {
		t.Fatalf("query row 1: %v", err)
	}
	if dType != "text" || d1 != "2026-12-09" || dtType != "text" || dt1 != "2026-12-09 09:30:00" || act1 != 1 || amt1 != 19.95 {
		t.Fatalf("row 1 corrupted by rebuild cast: d=(%s)%q dt=(%s)%q active=%d amount=%v", dType, d1, dtType, dt1, act1, amt1)
	}
	if err := drv.RawDB().QueryRowContext(ctx, `SELECT active, amount FROM events WHERE id = 2`).Scan(&act2, &amt2); err != nil {
		t.Fatalf("query row 2: %v", err)
	}
	if act2 != 0 || amt2 != "bad_num" {
		t.Fatalf("row 2 corrupted by rebuild cast: active=%d amount=%q", act2, amt2)
	}
	if err := drv.RawDB().QueryRowContext(ctx, `SELECT active, amount FROM events WHERE id = 3`).Scan(&act3, &amt3); err != nil {
		t.Fatalf("query row 3: %v", err)
	}
	if act3 != "invalid_bool" || amt3 != -42.5 {
		t.Fatalf("row 3 unexpected: active=%q amount=%v", act3, amt3)
	}

	// 2. Rebuild again with CastMode='null_on_fail': dates MUST still be preserved, invalid bool/decimal become NULL.
	planNull, err := PlanSQLiteRebuild(ctx, drv, RebuildRequest{
		Schema: "main",
		Table:  "events",
		Columns: []RebuildColumnSpec{
			{Name: "id", SourceColumn: "id", Type: "INTEGER", NotNull: true, PrimaryKey: 1},
			{Name: "d", SourceColumn: "d", Type: "DATE", CastMode: "null_on_fail"},
			{Name: "dt", SourceColumn: "dt", Type: "DATETIME", CastMode: "null_on_fail"},
			{Name: "active", SourceColumn: "active", Type: "BOOLEAN", CastMode: "null_on_fail"},
			{Name: "amount", SourceColumn: "amount", Type: "DECIMAL(10,2)", CastMode: "null_on_fail"},
		},
	})
	if err != nil {
		t.Fatalf("PlanSQLiteRebuild null_on_fail: %v", err)
	}
	if _, err := ApplyPlan(ctx, st, drv, planNull, "", "", nil); err != nil {
		t.Fatalf("ApplyPlan null_on_fail: %v", err)
	}
	var dNullCheck string
	var act3Null, amt2Null any
	if err := drv.RawDB().QueryRowContext(ctx, `SELECT d || '' FROM events WHERE id = 1`).Scan(&dNullCheck); err != nil || dNullCheck != "2026-12-09" {
		t.Fatalf("null_on_fail corrupted DATE: d=%q err=%v", dNullCheck, err)
	}
	if err := drv.RawDB().QueryRowContext(ctx, `SELECT amount FROM events WHERE id = 2`).Scan(&amt2Null); err != nil || amt2Null != nil {
		t.Fatalf("expected invalid decimal converted to NULL under null_on_fail, got %v err=%v", amt2Null, err)
	}
	if err := drv.RawDB().QueryRowContext(ctx, `SELECT active FROM events WHERE id = 3`).Scan(&act3Null); err != nil || act3Null != nil {
		t.Fatalf("expected invalid boolean converted to NULL under null_on_fail, got %v err=%v", act3Null, err)
	}

	// 3. STRICT ANY column with CastMode='cast' must not be CAST(... AS NUMERIC).
	planAny, err := PlanSQLiteRebuild(ctx, drv, RebuildRequest{
		Schema: "main",
		Table:  "strict_events",
		Strict: true,
		Columns: []RebuildColumnSpec{
			{Name: "id", SourceColumn: "id", Type: "INTEGER", NotNull: true, PrimaryKey: 1},
			{Name: "payload", SourceColumn: "payload", Type: "ANY", CastMode: "cast"},
		},
	})
	if err != nil {
		t.Fatalf("PlanSQLiteRebuild STRICT ANY: %v", err)
	}
	if _, err := ApplyPlan(ctx, st, drv, planAny, "", "", nil); err != nil {
		t.Fatalf("ApplyPlan STRICT ANY: %v", err)
	}
	var p1 string
	if err := drv.RawDB().QueryRowContext(ctx, `SELECT payload FROM strict_events WHERE id = 1`).Scan(&p1); err != nil || p1 != "2026-12-09" {
		t.Fatalf("STRICT ANY date string corrupted: %q err=%v", p1, err)
	}
}
