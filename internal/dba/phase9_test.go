package dba

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/haloka/TableFold/internal/audit"
	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/store"
)

func TestPhase9_LogicalBackupRestoreZeroSchemaDiffAndLosslessData(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()

	srcPath := filepath.Join(dir, "src.db")
	dstPath := filepath.Join(dir, "empty_restore.db")
	storePath := filepath.Join(dir, "meta.db")

	st, err := store.Open(storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	srcDrv, err := driver.OpenSQLiteTarget(driver.ConnectionProfile{
		ID:      "sqlite-src",
		Name:    "sqlite-src",
		Dialect: driver.DialectSQLite,
		Env:     driver.EnvDev,
		SQLite:  &driver.SQLiteConfig{FilePath: srcPath, Mode: "rw"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srcDrv.Close()

	dstDrv, err := driver.OpenSQLiteTarget(driver.ConnectionProfile{
		ID:      "sqlite-dst",
		Name:    "sqlite-dst",
		Dialect: driver.DialectSQLite,
		Env:     driver.EnvStaging,
		SQLite:  &driver.SQLiteConfig{FilePath: dstPath, Mode: "rw"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer dstDrv.Close()

	seedStmts := []string{
		`CREATE TABLE customers (
			id INTEGER PRIMARY KEY,
			ext_id INTEGER NOT NULL,
			name TEXT NOT NULL,
			tier TEXT NOT NULL DEFAULT 'free'
		) STRICT;`,
		`CREATE UNIQUE INDEX uk_customers_ext ON customers(ext_id);`,
		`CREATE TABLE orders (
			id INTEGER PRIMARY KEY,
			customer_id INTEGER NOT NULL REFERENCES customers(id),
			amount REAL NOT NULL,
			note TEXT,
			raw_blob BLOB
		);`,
		`CREATE INDEX idx_orders_cust ON orders(customer_id);`,
		`CREATE VIEW v_active_orders AS SELECT o.id, o.amount, c.name AS customer_name FROM orders o JOIN customers c ON c.id = o.customer_id;`,
		`CREATE TRIGGER tr_orders_ai AFTER INSERT ON orders BEGIN UPDATE customers SET tier = 'vip' WHERE id = NEW.customer_id AND NEW.amount >= 500; END;`,
		`INSERT INTO customers (id, ext_id, name, tier) VALUES (1, 9007199254740993, 'Alice', 'free');`,
		`INSERT INTO orders (id, customer_id, amount, note, raw_blob) VALUES (10, 1, 199.5, NULL, X'CAFEBABE');`,
	}
	for _, q := range seedStmts {
		if _, err := srcDrv.RawDB().ExecContext(ctx, q); err != nil {
			t.Fatalf("seed src (%q): %v", q, err)
		}
	}

	bundle, err := CreateLogicalBackup(ctx, srcDrv, LogicalBackupRequest{
		ConnID: "sqlite-src",
		Schema: "main",
	}, nil)
	if err != nil {
		t.Fatalf("CreateLogicalBackup: %v", err)
	}
	if len(bundle.Tables) != 2 || len(bundle.Views) != 1 || len(bundle.Triggers) != 1 || bundle.RowCount != 2 {
		t.Fatalf("unexpected bundle counts: tables=%d views=%d triggers=%d rows=%d",
			len(bundle.Tables), len(bundle.Views), len(bundle.Triggers), bundle.RowCount)
	}

	rawJSON, err := MarshalBackupJSON(bundle)
	if err != nil {
		t.Fatalf("MarshalBackupJSON: %v", err)
	}
	parsedBundle, err := UnmarshalBackupJSON(rawJSON)
	if err != nil {
		t.Fatalf("UnmarshalBackupJSON: %v", err)
	}

	auditCtx := audit.WithClientAddr(ctx, "198.51.100.99")
	res, err := RestoreLogicalBackup(auditCtx, st, dstDrv, parsedBundle, "main", false, "198.51.100.99", nil)
	if err != nil {
		t.Fatalf("RestoreLogicalBackup: %v", err)
	}
	if res.RestoredTables != 2 || res.RestoredViews != 1 || res.RestoredTriggers != 1 || res.RestoredRows != 2 {
		t.Fatalf("unexpected restore result: %+v", res)
	}

	// Verify Schema Diff between source and restored empty DB has ZERO entries.
	diffRep, err := RunSchemaDiff(ctx, srcDrv, dstDrv, nil, nil, SchemaDiffRequest{
		SourceConnID: "sqlite-src",
		SourceSchema: "main",
		TargetConnID: "sqlite-dst",
		TargetSchema: "main",
	}, nil)
	if err != nil {
		t.Fatalf("RunSchemaDiff after restore: %v", err)
	}
	if len(diffRep.Entries) != 0 {
		t.Fatalf("expected ZERO schema diff after backup->restore, got %d entries: %+v", len(diffRep.Entries), diffRep.Entries)
	}

	// Verify 64-bit integer > 2^53-1 and NULL / BLOB preserved cleanly.
	var extID int64
	if err := dstDrv.RawDB().QueryRowContext(ctx, `SELECT ext_id FROM customers WHERE id = 1`).Scan(&extID); err != nil {
		t.Fatal(err)
	}
	if extID != 9007199254740993 {
		t.Fatalf("expected lossless 64-bit int 9007199254740993, got %d", extID)
	}
	var noteNil sqlNullCheck
	var blobBytes []byte
	if err := dstDrv.RawDB().QueryRowContext(ctx, `SELECT note, raw_blob FROM orders WHERE id = 10`).Scan(&noteNil.val, &blobBytes); err != nil {
		t.Fatal(err)
	}
	if noteNil.val != nil {
		t.Fatalf("expected NULL note, got %v", noteNil.val)
	}
	if len(blobBytes) != 4 || blobBytes[0] != 0xCA || blobBytes[3] != 0xBE {
		t.Fatalf("expected CAFEBABE blob, got %x", blobBytes)
	}

	// Verify restore recorded in audit_log with client IP.
	logs, err := st.ListAuditLogs(ctx, store.AuditFilter{Action: "restore"})
	if err != nil || len(logs) == 0 {
		t.Fatalf("expected audit log entry for restore, got len=%d err=%v", len(logs), err)
	}
	if logs[0].ClientAddr != "198.51.100.99" || logs[0].Result != "ok" {
		t.Fatalf("unexpected audit record: %+v", logs[0])
	}
}

type sqlNullCheck struct{ val any }

func TestPhase9_PrivilegePlanRedactsPasswordsAndAuditRecordsAllHighRiskActions(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	secretPwd := "Sup3rS3cret!2026"

	mysqlMockDrv := &mockProfileOnlyDriver{
		profile: driver.ConnectionProfile{
			ID:      "prod-mysql-1",
			Name:    "prod-mysql-1",
			Dialect: driver.DialectMySQL,
			Env:     driver.EnvProd,
		},
	}
	planCreate, err := PlanPrivilegeChange(mysqlMockDrv, PrivilegeEditRequest{
		ConnID:     "prod-mysql-1",
		Operation:  "create_user",
		Username:   "app_writer",
		Host:       "192.0.2.%",
		Password:   secretPwd,
		Database:   "app_core",
		Privileges: []string{"SELECT", "INSERT", "UPDATE"},
	})
	if err != nil {
		t.Fatalf("PlanPrivilegeChange MySQL create_user: %v", err)
	}
	if planCreate.ConfirmMode != "conn_name" || planCreate.Risk != RiskHigh {
		t.Fatalf("expected high risk & conn_name on PROD, got risk=%s confirm=%s", planCreate.Risk, planCreate.ConfirmMode)
	}
	planBytes, _ := json.Marshal(planCreate)
	if strings.Contains(string(planBytes), secretPwd) {
		t.Fatalf("plaintext password leaked in serialized ChangePlan JSON: %s", string(planBytes))
	}
	if planCreate.Steps[0].RawStatement == "" || !strings.Contains(planCreate.Steps[0].RawStatement, secretPwd) {
		t.Fatalf("expected RawStatement to retain executable password")
	}
	if !strings.Contains(planCreate.Steps[0].Statement, "IDENTIFIED BY '***'") {
		t.Fatalf("expected masked Statement, got %q", planCreate.Steps[0].Statement)
	}

	// Verify read-only block inside ApplyPlan records rejected audit entry without leaking password.
	roDrv := &mockProfileOnlyDriver{
		profile: driver.ConnectionProfile{
			ID:       "prod-mysql-ro",
			Name:     "prod-mysql-ro",
			Dialect:  driver.DialectMySQL,
			Env:      driver.EnvProd,
			ReadOnly: true,
		},
	}
	ctx := audit.WithClientAddr(context.Background(), "203.0.113.12")
	_, _ = ApplyPlan(ctx, st, roDrv, planCreate, "prod-mysql-ro", "203.0.113.12", nil)

	rejectedLogs, err := st.ListAuditLogs(ctx, store.AuditFilter{Result: "rejected", Risk: "high_plus"})
	if err != nil || len(rejectedLogs) == 0 {
		t.Fatalf("expected rejected audit record, got len=%d err=%v", len(rejectedLogs), err)
	}
	if strings.Contains(rejectedLogs[0].Statement, secretPwd) {
		t.Fatalf("plaintext password leaked in audit_log: %s", rejectedLogs[0].Statement)
	}
	if rejectedLogs[0].ClientAddr != "203.0.113.12" {
		t.Fatalf("expected client addr 203.0.113.12, got %q", rejectedLogs[0].ClientAddr)
	}

	// MongoDB changeUserPassword / createUser must also mask pwd
	mongoDrv := &mockProfileOnlyDriver{
		profile: driver.ConnectionProfile{
			ID:      "prod-mongo-1",
			Name:    "prod-mongo-1",
			Dialect: driver.DialectMongoDB,
			Env:     driver.EnvProd,
		},
	}
	mongoPlan, err := PlanPrivilegeChange(mongoDrv, PrivilegeEditRequest{
		ConnID:     "prod-mongo-1",
		Operation:  "create_user",
		Username:   "analytics",
		Host:       "admin",
		Password:   secretPwd,
		Database:   "shop",
		Privileges: []string{"read"},
	})
	if err != nil {
		t.Fatalf("PlanPrivilegeChange Mongo: %v", err)
	}
	mBytes, _ := json.Marshal(mongoPlan)
	if strings.Contains(string(mBytes), secretPwd) {
		t.Fatalf("Mongo password leaked in ChangePlan JSON: %s", string(mBytes))
	}

	// Destructive drop_user requires conn_and_object on PROD
	dropPlan, err := PlanPrivilegeChange(mysqlMockDrv, PrivilegeEditRequest{
		ConnID:    "prod-mysql-1",
		Operation: "drop_user",
		Username:  "legacy_app",
		Host:      "%",
	})
	if err != nil {
		t.Fatal(err)
	}
	if dropPlan.Risk != RiskDestructive || dropPlan.ConfirmMode != "conn_and_object" {
		t.Fatalf("expected destructive + conn_and_object for drop_user on PROD, got %s/%s", dropPlan.Risk, dropPlan.ConfirmMode)
	}
}

func TestPhase9_TableDesignerLockBadgesAndPreviewImportDryRunAndBackupCLI(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()

	// 1. MySQL DDL classification via designer helper
	meta := AlterTableMetadata{
		ServerVersion: "8.0.36",
		Env:           driver.EnvProd,
		Host:          "192.0.2.41",
		Port:          3306,
		User:          "dba",
		TableBytes:    2 * (int64(1) << 30), // 2 GB -> triggers PROD COPY block & gh-ost command
		HasPrimaryKey: true,
		BinlogFormat:  "ROW",
	}
	mysqlDrv := &mockProfileOnlyDriver{
		profile: driver.ConnectionProfile{
			ID:      "prod-mysql",
			Name:    "prod-mysql",
			Dialect: driver.DialectMySQL,
			Env:     driver.EnvProd,
		},
	}

	addItem := buildAddColumnDesignerItem(ctx, mysqlDrv, driver.DialectMySQL, "app_core", "orders", DesignerColumnSpec{
		Name: "coupon_code", Type: "varchar(32)", Nullable: true,
	}, meta)
	if addItem.Algorithm != "INSTANT" || addItem.Lock != LockNone {
		t.Fatalf("expected ADD COLUMN nullable to be INSTANT/NONE, got %s/%s", addItem.Algorithm, addItem.Lock)
	}

	meta.Columns = map[string]driver.ColumnMeta{
		"remark": {Name: "remark", Type: "varchar(40)", Nullable: true},
	}
	modItem := buildModifyColumnDesignerItem(ctx, mysqlDrv, driver.DialectMySQL, "app_core", "orders", "remark",
		DesignerColumnSpec{Name: "remark", Type: "varchar(40)", Nullable: true},
		DesignerColumnSpec{Name: "remark", Type: "varchar(500)", Nullable: true},
		meta,
	)
	if modItem.Algorithm != "COPY" || !modItem.ProdBlocked || !strings.Contains(modItem.GhostCommand, "--ask-pass") {
		t.Fatalf("expected COPY + ProdBlocked + sanitized gh-ost command, got algo=%s blocked=%v ghost=%q",
			modItem.Algorithm, modItem.ProdBlocked, modItem.GhostCommand)
	}

	// PG CONCURRENTLY index item
	pgDrv := &mockProfileOnlyDriver{
		profile: driver.ConnectionProfile{
			ID:      "stg-pg",
			Name:    "stg-pg",
			Dialect: driver.DialectPostgres,
			Env:     driver.EnvStaging,
		},
	}
	pgIdxItem := buildAddIndexDesignerItem(ctx, pgDrv, driver.DialectPostgres, "public", "orders", DesignerIndexSpec{
		Name: "idx_orders_uid", Columns: []string{"user_id"},
	}, AlterTableMetadata{})
	if pgIdxItem.Algorithm != "CONCURRENTLY" || !pgIdxItem.OutsideTx {
		t.Fatalf("expected PG index CONCURRENTLY OutsideTx=true, got algo=%s outTx=%v", pgIdxItem.Algorithm, pgIdxItem.OutsideTx)
	}

	// 2. Dry-Run 50-row import & transactional batch import on real SQLite DB
	impDBPath := filepath.Join(dir, "import.db")
	impDrv, err := driver.OpenSQLiteTarget(driver.ConnectionProfile{
		ID:      "sqlite-imp",
		Name:    "sqlite-imp",
		Dialect: driver.DialectSQLite,
		Env:     driver.EnvDev,
		SQLite:  &driver.SQLiteConfig{FilePath: impDBPath, Mode: "rw"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer impDrv.Close()
	if _, err := impDrv.RawDB().ExecContext(ctx, `CREATE TABLE imp_orders (id INTEGER PRIMARY KEY, amount NUMERIC NOT NULL);`); err != nil {
		t.Fatal(err)
	}

	csvData := "id,amount\n1,99.50\n2,N/A\n3,150.00\n"
	preview, err := PreviewImport(ctx, impDrv, ImportRequest{
		ConnID:  "sqlite-imp",
		Schema:  "main",
		Table:   "imp_orders",
		Format:  "csv",
		Content: csvData,
	}, "")
	if err != nil {
		t.Fatalf("PreviewImport: %v", err)
	}
	if preview.SampledRows != 3 || preview.ValidRows != 2 || preview.DirtyRows != 1 {
		t.Fatalf("unexpected import preview counts: %+v", preview)
	}
	if !strings.Contains(preview.DirtyRowsExport, "N/A") {
		t.Fatalf("expected dirty row in DirtyRowsExport: %q", preview.DirtyRowsExport)
	}

	// Import with isolate policy -> 2 inserted, 1 dirty
	st, err := store.Open(filepath.Join(dir, "imp_meta.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	impRes, err := RunImportJob(ctx, st, impDrv, ImportRequest{
		ConnID:      "sqlite-imp",
		Schema:      "main",
		Table:       "imp_orders",
		Format:      "csv",
		Content:     csvData,
		DirtyPolicy: "isolate",
	}, "", "local", nil)
	if err != nil {
		t.Fatalf("RunImportJob: %v", err)
	}
	if impRes.InsertedRows != 2 || impRes.DirtyRows != 1 {
		t.Fatalf("unexpected import job result: %+v", impRes)
	}

	// 3. BuildBackupCommand zero plaintext password guarantee across all engines
	mongoURIWithPass := driver.ConnectionProfile{
		ID:      "m1",
		Dialect: driver.DialectMongoDB,
		User:    "dba",
		Host:    "mongo-rs0",
		Port:    27017,
		Mongo:   &driver.MongoConfig{URI: "mongodb://dba:PlaintextPass!@mongo-rs0:27017/app?replicaSet=rs0"},
	}
	cmdRes, err := BuildBackupCommand(mongoURIWithPass, BackupCommandRequest{ConnID: "m1", Schema: "app", WithOplog: true})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(cmdRes.BackupCommand, "PlaintextPass!") || strings.Contains(cmdRes.RestoreCommand, "PlaintextPass!") {
		t.Fatalf("BuildBackupCommand leaked plaintext password in CLI command: %+v", cmdRes)
	}
	if !strings.Contains(cmdRes.BackupCommand, "--oplog") {
		t.Fatalf("expected --oplog in mongodump command: %s", cmdRes.BackupCommand)
	}
}

type mockProfileOnlyDriver struct {
	driver.DBDriver
	profile driver.ConnectionProfile
}

func (m *mockProfileOnlyDriver) Dialect() driver.Dialect           { return m.profile.Dialect }
func (m *mockProfileOnlyDriver) Profile() driver.ConnectionProfile { return m.profile }
func (m *mockProfileOnlyDriver) RawDB() *sql.DB                    { return nil }

func TestPhase9_ReviewFixes_PrivilegeFixRiskAndPGShardIndexAndBackupCLI(t *testing.T) {
	mysqlDrv := &mockProfileOnlyDriver{
		profile: driver.ConnectionProfile{
			ID:      "prod-mysql",
			Name:    "prod-mysql",
			Dialect: driver.DialectMySQL,
			Env:     driver.EnvProd,
		},
	}

	// 1. fix_risk with leading comment before DROP USER must classify RiskDestructive + strip comments.
	dropRiskPlan, err := PlanPrivilegeChange(mysqlDrv, PrivilegeEditRequest{
		ConnID:    "prod-mysql",
		Operation: "fix_risk",
		Username:  "'app'@'%'",
		RawFixSQL: "-- revoke wildcard host account\nDROP USER 'app'@'%';",
	})
	if err != nil {
		t.Fatalf("PlanPrivilegeChange fix_risk drop: %v", err)
	}
	if dropRiskPlan.Risk != RiskDestructive || dropRiskPlan.ConfirmMode != "conn_and_object" {
		t.Fatalf("expected RiskDestructive + conn_and_object, got %s/%s", dropRiskPlan.Risk, dropRiskPlan.ConfirmMode)
	}
	if strings.HasPrefix(dropRiskPlan.Steps[0].RawStatement, "--") {
		t.Fatalf("leading comment must be stripped so executor does not skip step: %q", dropRiskPlan.Steps[0].RawStatement)
	}

	// 2. Multi-statement MySQL GRANT split into separate PlanSteps (compatible with MultiStatements=false).
	multiGrantPlan, err := PlanPrivilegeChange(mysqlDrv, PrivilegeEditRequest{
		ConnID:    "prod-mysql",
		Operation: "fix_risk",
		Username:  "app",
		RawFixSQL: "GRANT SELECT ON performance_schema.* TO 'app'@'%'; GRANT SELECT ON sys.* TO 'app'@'%';",
	})
	if err != nil {
		t.Fatalf("PlanPrivilegeChange fix_risk multi GRANT: %v", err)
	}
	if len(multiGrantPlan.Steps) != 2 {
		t.Fatalf("expected 2 PlanSteps for MySQL multi GRANT, got %d", len(multiGrantPlan.Steps))
	}

	// 3. Reject placeholder password and non-privilege SQL in fix_risk.
	if _, err := PlanPrivilegeChange(mysqlDrv, PrivilegeEditRequest{
		ConnID:    "prod-mysql",
		Operation: "fix_risk",
		RawFixSQL: "ALTER USER 'app'@'%' IDENTIFIED WITH caching_sha2_password BY '<new_strong_password>';",
	}); err == nil {
		t.Fatal("expected rejection of <new_strong_password> placeholder")
	}
	if _, err := PlanPrivilegeChange(mysqlDrv, PrivilegeEditRequest{
		ConnID:    "prod-mysql",
		Operation: "fix_risk",
		RawFixSQL: "DELETE FROM mysql.user WHERE User = 'app';",
	}); err == nil {
		t.Fatal("expected rejection of non-privilege SQL in fix_risk")
	}

	// 4. PG shard batch index rewrite: distinct schema-unique index names per shard, columns untouched.
	pgDrv := &mockProfileOnlyDriver{
		profile: driver.ConnectionProfile{
			ID:      "stg-pg",
			Name:    "stg-pg",
			Dialect: driver.DialectPostgres,
			Env:     driver.EnvStaging,
		},
	}
	idxItem := buildAddIndexDesignerItem(context.Background(), pgDrv, driver.DialectPostgres, "audit", "orders_001", DesignerIndexSpec{
		Name:    "idx_uid",
		Columns: []string{"orders_001"}, // edge case: column happens to share template table name
	}, AlterTableMetadata{})
	s1, rb1 := rewriteDesignerStepForTarget(driver.DialectPostgres, "audit", "orders_001", "orders_001", idxItem)
	s2, rb2 := rewriteDesignerStepForTarget(driver.DialectPostgres, "audit", "orders_001", "orders_002", idxItem)
	if !strings.Contains(s1, `"idx_uid"`) || !strings.Contains(s2, `"idx_uid_orders_002"`) {
		t.Fatalf("expected distinct per-shard PG index names, got:\ns1=%s\ns2=%s", s1, s2)
	}
	if !strings.Contains(s2, `ON "audit"."orders_002" ("orders_001")`) {
		t.Fatalf("column name sharing template name must not be rewritten, got:\n%s", s2)
	}
	if !strings.Contains(rb1, `"audit"."idx_uid"`) || !strings.Contains(rb2, `"audit"."idx_uid_orders_002"`) {
		t.Fatalf("expected distinct PG rollback DROP INDEX names, got:\nrb1=%s\nrb2=%s", rb1, rb2)
	}

	// 5. BuildBackupCommand honors SingleTx=false and Gzip=false without || true leaks.
	myCmd, err := BuildBackupCommand(driver.ConnectionProfile{
		Dialect: driver.DialectMySQL, Host: "127.0.0.1", Port: 3306, User: "root",
	}, BackupCommandRequest{Schema: "app_db", SingleTx: false})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(myCmd.BackupCommand, "--single-transaction") {
		t.Fatalf("SingleTx=false must omit --single-transaction, got %s", myCmd.BackupCommand)
	}
	mgCmd, err := BuildBackupCommand(driver.ConnectionProfile{
		Dialect: driver.DialectMongoDB, Host: "127.0.0.1", Port: 27017,
	}, BackupCommandRequest{Schema: "app", Gzip: false})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(mgCmd.BackupCommand, "--gzip") || strings.Contains(mgCmd.RestoreCommand, "--gzip") {
		t.Fatalf("Gzip=false must omit --gzip, got backup=%q restore=%q", mgCmd.BackupCommand, mgCmd.RestoreCommand)
	}
}

type mockDesignerDriver struct {
	*mockProfileOnlyDriver
	detail *driver.TableDetail
}

func (m *mockDesignerDriver) DescribeTable(_ context.Context, _, _ string) (*driver.TableDetail, error) {
	return m.detail, nil
}

func (m *mockDesignerDriver) ServerInfo(_ context.Context) (driver.ServerInfo, error) {
	return driver.ServerInfo{Engine: m.profile.Dialect, Version: "8.0.36"}, nil
}

func TestPhase9_TableDesignerNonNullSlicesJSON(t *testing.T) {
	mysqlDrv := &mockDesignerDriver{
		mockProfileOnlyDriver: &mockProfileOnlyDriver{
			profile: driver.ConnectionProfile{
				ID:      "dev-mysql",
				Name:    "dev-mysql",
				Dialect: driver.DialectMySQL,
				Env:     driver.EnvDev,
			},
		},
		detail: &driver.TableDetail{
			Schema: "app",
			Table:  "orders",
			Columns: []driver.ColumnMeta{
				{Name: "id", Type: "bigint", Nullable: false, PrimaryKey: true},
			},
			Indexes: []driver.IndexMeta{
				{Name: "PRIMARY", Columns: []string{"id"}, Unique: true, Origin: "PRIMARY"},
			},
		},
	}

	state, err := InspectTableForDesigner(context.Background(), mysqlDrv, "app", "orders")
	if err != nil {
		t.Fatalf("InspectTableForDesigner: %v", err)
	}
	rawState, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("marshal TableDesignState: %v", err)
	}
	stateJSON := string(rawState)
	if !strings.Contains(stateJSON, `"indexes":[]`) || strings.Contains(stateJSON, `:null`) {
		t.Fatalf("expected non-null indexes and no null arrays in TableDesignState JSON, got: %s", stateJSON)
	}

	// Zero-diff alter preview reproduces the exact crash scenario from TableDesignerView:
	// preview.Items had 0 elements and previously marshaled as `"items":null`.
	preview, err := PreviewTableDesign(context.Background(), mysqlDrv, TableDesignRequest{
		ConnID:  "dev-mysql",
		Schema:  "app",
		Mode:    "alter",
		Table:   "orders",
		Columns: state.Columns,
		Indexes: state.Indexes,
	})
	if err != nil {
		t.Fatalf("PreviewTableDesign alter zero-diff: %v", err)
	}
	rawPreview, err := json.Marshal(preview)
	if err != nil {
		t.Fatalf("marshal TableDesignPreview: %v", err)
	}
	previewJSON := string(rawPreview)
	if !strings.Contains(previewJSON, `"items":[]`) || !strings.Contains(previewJSON, `"targetTables":["orders"]`) {
		t.Fatalf("expected non-null empty items and targetTables in preview JSON, got: %s", previewJSON)
	}

	// Empty-column index must also marshal columns as [] rather than null.
	emptyColIdxState := TableDesignState{
		ConnID:  "dev-mysql",
		Engine:  driver.DialectMySQL,
		Schema:  "app",
		Table:   "orders",
		Columns: []DesignerColumnSpec{},
		Indexes: []DesignerIndexSpec{{ID: "idx-1", Name: "idx_empty", Columns: []string{}}},
	}
	rawEmptyCol, err := json.Marshal(emptyColIdxState)
	if err != nil {
		t.Fatalf("marshal emptyColIdxState: %v", err)
	}
	if strings.Contains(string(rawEmptyCol), `:null`) {
		t.Fatalf("expected no null arrays in emptyColIdxState JSON, got: %s", string(rawEmptyCol))
	}
}
