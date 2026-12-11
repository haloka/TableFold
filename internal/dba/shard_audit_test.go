package dba

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/store"
)

func TestShardAudit_SQLiteEndToEnd_3MissingIndexesAndFixApply(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "shards40.db")

	prof := driver.ConnectionProfile{
		ID:      "sqlite-shards",
		Name:    "Shards40",
		Dialect: driver.DialectSQLite,
		Env:     driver.EnvDev,
		SQLite:  &driver.SQLiteConfig{FilePath: dbPath, Mode: "rw"},
	}
	drv, err := driver.OpenSQLiteTarget(prof)
	if err != nil {
		t.Fatal(err)
	}
	defer drv.Close()

	ctx := context.Background()
	raw := drv.RawDB()
	shards := make([]string, 0, 40)
	missingSet := map[string]bool{"orders_0005": true, "orders_0019": true, "orders_0033": true}
	for i := 0; i < 40; i++ {
		tbl := fmt.Sprintf("orders_%04d", i)
		shards = append(shards, tbl)
		if _, err := raw.ExecContext(ctx, fmt.Sprintf(`CREATE TABLE "%s" (id INTEGER PRIMARY KEY, user_id INTEGER NOT NULL, created_at TEXT NOT NULL);`, tbl)); err != nil {
			t.Fatal(err)
		}
		if !missingSet[tbl] {
			if _, err := raw.ExecContext(ctx, fmt.Sprintf(`CREATE INDEX "idx_%s_created" ON "%s"(created_at);`, tbl, tbl)); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Give one extra-column drift on orders_0010 to verify extra columns are reported ONLY (never dropped).
	if _, err := raw.ExecContext(ctx, `ALTER TABLE "orders_0010" ADD COLUMN debug_note TEXT;`); err != nil {
		t.Fatal(err)
	}

	rep, err := RunShardAudit(ctx, drv, ShardAuditRequest{
		ConnID:      prof.ID,
		Schema:      "main",
		GroupKey:    "@orders",
		Baseline:    "majority",
		Concurrency: 4,
		BatchSize:   10,
	}, shards, nil, nil)
	if err != nil {
		t.Fatalf("RunShardAudit err: %v", err)
	}

	if rep.TotalShards != 40 || rep.ConsistentShards != 36 || rep.AnomalousShards != 4 || rep.FixableShards != 3 {
		t.Fatalf("unexpected counts: total=%d consistent=%d anomalous=%d fixable=%d", rep.TotalShards, rep.ConsistentShards, rep.AnomalousShards, rep.FixableShards)
	}

	// Verify FixPlan creates index ONLY for the 3 missing shards and NEVER drops debug_note.
	plan, err := BuildShardAuditFixPlan(ctx, drv, rep, nil)
	if err != nil {
		t.Fatalf("BuildShardAuditFixPlan err: %v", err)
	}
	if len(plan.Steps) != 3 {
		t.Fatalf("expected exactly 3 fix steps (for the 3 missing-index shards), got %d: %+v", len(plan.Steps), plan.Steps)
	}
	for _, st := range plan.Steps {
		if strings.Contains(strings.ToUpper(st.Statement), "DROP") {
			t.Fatalf("fix plan must never emit DROP statement: %s", st.Statement)
		}
	}

	st, err := store.Open(filepath.Join(dir, "meta.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := ApplyPlan(ctx, st, drv, plan, "", "test", nil); err != nil {
		t.Fatalf("ApplyPlan failed: %v", err)
	}

	rep2, err := RunShardAudit(ctx, drv, ShardAuditRequest{
		ConnID:      prof.ID,
		Schema:      "main",
		GroupKey:    "@orders",
		Baseline:    "majority",
		Concurrency: 4,
	}, shards, &rep.AnomalousShards, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Now only orders_0010 (extra column report-only) remains anomalous; the 3 shards match baseline!
	if rep2.ConsistentShards != 39 || rep2.AnomalousShards != 1 || rep2.FixableShards != 0 {
		t.Fatalf("expected 39 consistent and 1 report-only after fix, got %+v", rep2)
	}
}

func TestShardAudit_60kShardsConcurrency4MemoryUnder200MB(t *testing.T) {
	const total = 60_000
	shards := make([]string, total)
	missing := map[string]bool{
		"orders_00412": true,
		"orders_29104": true,
		"orders_58991": true,
	}
	for i := 0; i < total; i++ {
		shards[i] = fmt.Sprintf("orders_%05d", i)
	}

	baseDetail := &driver.TableDetail{
		Schema: "prod_orders",
		Table:  "orders_00000",
		Columns: []driver.ColumnMeta{
			{Name: "id", Type: "bigint", PrimaryKey: true},
			{Name: "user_id", Type: "bigint"},
			{Name: "created_at", Type: "datetime"},
		},
		Indexes: []driver.IndexMeta{
			{Name: "PRIMARY", Columns: []string{"id"}, Unique: true},
			{Name: "idx_created_at", Columns: []string{"created_at"}},
		},
	}
	driftDetail := &driver.TableDetail{
		Schema:  "prod_orders",
		Table:   "orders_00412",
		Columns: baseDetail.Columns,
		Indexes: []driver.IndexMeta{
			{Name: "PRIMARY", Columns: []string{"id"}, Unique: true},
		},
	}

	fetcher := func(ctx context.Context, batch []string) (map[string][2]string, error) {
		m := make(map[string][2]string, len(batch))
		for _, tbl := range batch {
			if missing[tbl] {
				m[tbl] = [2]string{"colfp_v1", "idxfp_missing_idx"}
			} else {
				m[tbl] = [2]string{"colfp_v1", "idxfp_v1"}
			}
		}
		return m, nil
	}
	detailer := func(ctx context.Context, table string) (*driver.TableDetail, error) {
		if missing[table] {
			return driftDetail, nil
		}
		return baseDetail, nil
	}

	runtime.GC()
	var mBefore, mAfter runtime.MemStats
	runtime.ReadMemStats(&mBefore)

	rep, err := RunShardAuditWithFetchers(
		context.Background(),
		driver.DialectMySQL,
		"prod_orders",
		ShardAuditRequest{ConnID: "prod-mysql", Schema: "prod_orders", GroupKey: "@orders", Baseline: "majority", Concurrency: 4, BatchSize: 500},
		shards,
		nil,
		fetcher,
		detailer,
		nil,
	)
	if err != nil {
		t.Fatalf("60k RunShardAuditWithFetchers err: %v", err)
	}

	runtime.ReadMemStats(&mAfter)
	var heapDelta uint64
	if mAfter.HeapAlloc > mBefore.HeapAlloc {
		heapDelta = mAfter.HeapAlloc - mBefore.HeapAlloc
	}
	const limit200MB = 200 * 1024 * 1024
	if heapDelta >= limit200MB {
		t.Fatalf("memory delta exceeded 200 MB: %d bytes", heapDelta)
	}
	t.Logf("60k shards concurrency=4 audit finished in %d ms; heap delta = %.2f MB", rep.DurationMs, float64(heapDelta)/(1024*1024))

	if rep.TotalShards != 60_000 || rep.ConsistentShards != 59_997 || rep.AnomalousShards != 3 || rep.FixableShards != 3 {
		t.Fatalf("unexpected 60k stats: consistent=%d anomalous=%d fixable=%d", rep.ConsistentShards, rep.AnomalousShards, rep.FixableShards)
	}

	plan, err := BuildShardAuditFixPlan(context.Background(), nil, rep, nil)
	if err != nil {
		t.Fatalf("BuildShardAuditFixPlan err: %v", err)
	}
	if len(plan.Steps) != 3 {
		t.Fatalf("expected 3 targeted steps, got %d", len(plan.Steps))
	}
	for _, s := range plan.Steps {
		if !strings.Contains(s.Statement, "ALGORITHM=INPLACE, LOCK=NONE") {
			t.Fatalf("MySQL fix plan step missing online DDL clause: %s", s.Statement)
		}
	}
}
