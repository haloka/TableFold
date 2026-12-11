package stats

import (
	"testing"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/sharding"
)

func TestBuildSnapshot_SkewAndDiagnostics(t *testing.T) {
	raw := []RawTableStat{
		{Schema: "app_db", Table: "orders_000", EstimatedRows: 100000, DataBytes: 200 * mb, IndexBytes: 50 * mb, FreeBytes: 120 * mb, Collation: "utf8mb4_0900_ai_ci", HasPK: true},
		{Schema: "app_db", Table: "orders_001", EstimatedRows: 120000, DataBytes: 210 * mb, IndexBytes: 40 * mb, FreeBytes: 10 * mb, Collation: "utf8mb4_0900_ai_ci", HasPK: true},
		{Schema: "app_db", Table: "orders_002", EstimatedRows: 2000000, DataBytes: 1600 * mb, IndexBytes: 200 * mb, FreeBytes: 50 * mb, Collation: "utf8mb4_0900_ai_ci", HasPK: true},
		{Schema: "app_db", Table: "audit_no_pk", EstimatedRows: 5000, DataBytes: 10 * mb, IndexBytes: 1 * mb, Collation: "utf8mb4_general_ci", HasPK: false},
	}

	rules := []sharding.Rule{
		{ID: "orders", LogicalTable: "orders", GroupPattern: `^orders_[0-9]{3}$`, Strategy: sharding.Strategy{Type: sharding.StrategyMod, Divisor: 128}},
	}

	snap := BuildSnapshot("c1", "app_db", driver.DialectMySQL, raw, rules, 512*mb, nil)
	if snap.TotalTables != 4 || snap.TotalGroups != 2 {
		t.Fatalf("unexpected totals: tables=%d groups=%d", snap.TotalTables, snap.TotalGroups)
	}
	if snap.Groups[0].GroupKey != "@orders" || snap.Groups[0].Skew == nil {
		t.Fatalf("expected @orders top group with skew: %+v", snap.Groups[0])
	}
	if snap.Groups[0].Skew.MaxTable != "orders_002" || snap.Groups[0].Skew.SkewRatio < 7.0 {
		t.Fatalf("unexpected skew calculation: %+v", snap.Groups[0].Skew)
	}
	if len(snap.ReclaimableTop) != 1 || snap.ReclaimableTop[0].Table != "orders_000" {
		t.Fatalf("expected orders_000 in reclaimable top: %+v", snap.ReclaimableTop)
	}
	if len(snap.Collations) != 2 {
		t.Fatalf("expected 2 collations detected, got %+v", snap.Collations)
	}
}
