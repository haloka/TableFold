package monitor

import (
	"testing"

	"github.com/haloka/TableFold/internal/sharding"
)

func TestBuildLockTree_CascadeFoldingAndCycle(t *testing.T) {
	sessions := map[int64]SessionInfo{
		10: {ID: 10, User: "root", Command: "Sleep", State: "idle in tx", TxAgeSec: 120, SQL: "BEGIN"},
		20: {ID: 20, User: "ddl", Command: "Query", State: "Waiting for MDL", DurationSec: 45, SQL: "ALTER TABLE orders ADD INDEX i1(c)"},
	}
	edges := []LockEdge{
		{WaiterPID: 20, BlockerPID: 10, LockKind: "MDL", LockMode: "SHARED_UPGRADABLE", LockObject: "prod.orders", WaitSec: 45},
	}
	// Attach 7 downstream waiters behind PID 20 so folding > 5 triggers.
	for i := int64(31); i <= 37; i++ {
		sessions[i] = SessionInfo{ID: i, User: "app", Command: "Query", DurationSec: float64(40 - (i - 30)), SQL: "SELECT * FROM orders WHERE id=1"}
		edges = append(edges, LockEdge{WaiterPID: i, BlockerPID: 20, LockKind: "MDL", LockMode: "SHARED_READ", LockObject: "prod.orders", WaitSec: float64(40 - (i - 30))})
	}

	roots, cyc := BuildLockTree(sessions, edges)
	if cyc {
		t.Fatalf("unexpected cycle in acyclic tree")
	}
	if len(roots) != 1 || roots[0].Session.ID != 10 {
		t.Fatalf("expected root session 10, got %+v", roots)
	}
	if roots[0].BlockedCount != 8 {
		t.Fatalf("expected 8 transitive blocked sessions, got %d", roots[0].BlockedCount)
	}
	if len(roots[0].Children) != 1 || roots[0].Children[0].Session.ID != 20 {
		t.Fatalf("expected PID 20 under root, got %+v", roots[0].Children)
	}
	if roots[0].Children[0].FoldedCount != 2 {
		t.Fatalf("expected FoldedCount=2 (7-5), got %d", roots[0].Children[0].FoldedCount)
	}

	// Cycle termination guard test (200 <-> 201)
	cycSessions := map[int64]SessionInfo{
		200: {ID: 200, User: "u1"},
		201: {ID: 201, User: "u2"},
	}
	cycEdges := []LockEdge{
		{WaiterPID: 200, BlockerPID: 201, LockKind: "ROW", LockMode: "X,REC_NOT_GAP", WaitSec: 5},
		{WaiterPID: 201, BlockerPID: 200, LockKind: "ROW", LockMode: "X,REC_NOT_GAP", WaitSec: 4},
	}
	cRoots, cycFlag := BuildLockTree(cycSessions, cycEdges)
	if !cycFlag || len(cRoots) == 0 {
		t.Fatalf("expected cycleDetected=true and broken root, got cyc=%v roots=%d", cycFlag, len(cRoots))
	}
}

func TestDiffTopSQLSamples_DigestResetNeverNegative(t *testing.T) {
	prev := []RawDigestSample{
		{Key: "db:aaa", DigestID: "aaa", DigestText: "SELECT * FROM t WHERE id = ?", Calls: 100, TotalMs: 500, RowsExamined: 1000, FirstSeen: "2026-12-08 09:00:00"},
		{Key: "db:bbb", DigestID: "bbb", DigestText: "UPDATE t SET x = ?", Calls: 500, TotalMs: 2500, RowsExamined: 500, FirstSeen: "2026-12-08 08:00:00"},
		{Key: "db:ccc", DigestID: "ccc", DigestText: "SELECT NOW()", Calls: 20, TotalMs: 10, FirstSeen: "2026-12-08 09:00:00"},
	}
	curr := []RawDigestSample{
		// Normal increment (+25 calls, +150ms)
		{Key: "db:aaa", DigestID: "aaa", DigestText: "SELECT * FROM t WHERE id = ?", Calls: 125, TotalMs: 650, RowsExamined: 1250, FirstSeen: "2026-12-08 09:00:00"},
		// Digest table truncated/reset: Calls dropped from 500 -> 12
		{Key: "db:bbb", DigestID: "bbb", DigestText: "UPDATE t SET x = ?", Calls: 12, TotalMs: 42, RowsExamined: 12, FirstSeen: "2026-12-08 10:00:00"},
		// Unchanged calls: should be excluded from window diff
		{Key: "db:ccc", DigestID: "ccc", DigestText: "SELECT NOW()", Calls: 20, TotalMs: 10, FirstSeen: "2026-12-08 09:00:00"},
	}

	diff := DiffTopSQLSamples(prev, curr)
	if len(diff) != 2 {
		t.Fatalf("expected 2 active rows, got %d (%+v)", len(diff), diff)
	}
	if diff[0].Calls != 25 || diff[0].TotalMs != 150 || diff[0].RowsExamined != 250 {
		t.Fatalf("unexpected normal diff: %+v", diff[0])
	}
	if diff[1].Calls != 12 || diff[1].TotalMs != 42 {
		t.Fatalf("reset digest must return positive curr sample (never negative), got %+v", diff[1])
	}
}

func TestFoldTopSQLByShardingRules(t *testing.T) {
	rules := []sharding.Rule{
		{ID: "orders", LogicalTable: "orders", GroupPattern: `^orders_[0-9]{4}$`},
	}
	rows := []TopSQLRow{
		{Key: "1", Schema: "prod", DigestID: "d1", DigestText: "SELECT * FROM `orders_0001` WHERE user_id = ?", Calls: 100, TotalMs: 400, RowsExamined: 1000},
		{Key: "2", Schema: "prod", DigestID: "d2", DigestText: "SELECT * FROM `orders_0094` WHERE user_id = ?", Calls: 200, TotalMs: 900, RowsExamined: 2000},
		{Key: "3", Schema: "prod", DigestID: "d3", DigestText: "SELECT * FROM `orders_0512` WHERE user_id = ?", Calls: 50, TotalMs: 200, RowsExamined: 500},
		{Key: "4", Schema: "prod", DigestID: "d4", DigestText: "SELECT id FROM users WHERE id = ?", Calls: 10, TotalMs: 20},
	}

	folded := FoldTopSQLByShardingRules(rows, rules)
	if len(folded) != 2 {
		t.Fatalf("expected 2 folded rows (@orders + users), got %d (%+v)", len(folded), folded)
	}
	if folded[0].DigestText != "SELECT * FROM @orders WHERE user_id = ?" {
		t.Fatalf("expected normalized @orders digest, got %q", folded[0].DigestText)
	}
	if folded[0].MergedShards != 3 || len(folded[0].ShardChildren) != 3 {
		t.Fatalf("expected MergedShards=3, got %d", folded[0].MergedShards)
	}
	if folded[0].Calls != 350 || folded[0].TotalMs != 1500 {
		t.Fatalf("expected summed Calls=350 TotalMs=1500, got %+v", folded[0])
	}
}
