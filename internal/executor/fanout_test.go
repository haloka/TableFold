package executor

import (
	"strings"
	"testing"
)

func TestTwoPhaseAggMerge_CountSumAvgMinMaxGroupBy(t *testing.T) {
	sql := `/*+ SHARD(channel_id=101, start_date=20261201, end_date=20261202) */
SELECT status, COUNT(*) AS cnt, SUM(amount) AS total_amt, AVG(amount) AS avg_amt, MIN(amount) AS min_amt, MAX(amount) AS max_amt
FROM @biz_detail_log
GROUP BY status
ORDER BY total_amt DESC
LIMIT 10;`

	meta := AnalyzeStatement(sql)
	plan, reason := TryBuildAggPlan(sql, meta)
	if reason != "" || plan == nil {
		t.Fatalf("expected valid AggPlan, got plan=%v reason=%q", plan, reason)
	}

	// Simulate partial aggregates from 2 shards:
	// shard 1: pending (cnt=2, sum=30.00, min=10, max=20), settled (cnt=1, sum=100.00, min=100, max=100)
	// shard 2: pending (cnt=3, sum=45.00, min=5, max=25)
	// Expected merged pending: cnt=5, sum=75, avg=15, min=5, max=25
	shardRows := []map[string]any{
		{"status": "pending", "cnt": int64(2), "total_amt": "30.00", "__tf_sum_3": "30.00", "__tf_cnt_3": int64(2), "min_amt": "10.00", "max_amt": "20.00"},
		{"status": "settled", "cnt": int64(1), "total_amt": "100.00", "__tf_sum_3": "100.00", "__tf_cnt_3": int64(1), "min_amt": "100.00", "max_amt": "100.00"},
		{"status": "pending", "cnt": int64(3), "total_amt": "45.00", "__tf_sum_3": "45.00", "__tf_cnt_3": int64(3), "min_amt": "5.00", "max_amt": "25.00"},
	}

	_, merged := MergeAggRows(plan, shardRows)
	if len(merged) != 2 {
		t.Fatalf("expected 2 merged groups, got %d: %+v", len(merged), merged)
	}
	// Ordered by total_amt DESC: settled (100) first, pending (75) second
	if merged[0]["status"] != "settled" || merged[0]["total_amt"] != "100" {
		t.Fatalf("unexpected first group: %+v", merged[0])
	}
	p := merged[1]
	if p["status"] != "pending" || p["cnt"] != int64(5) || p["total_amt"] != "75" || p["avg_amt"] != "15" || p["min_amt"] != "5.00" || p["max_amt"] != "25.00" {
		t.Fatalf("unexpected merged pending row: %+v", p)
	}
}

func TestTwoPhaseAggRejectsCountDistinct(t *testing.T) {
	sql := `SELECT COUNT(DISTINCT user_id) FROM @biz_detail_log;`
	meta := AnalyzeStatement(sql)
	plan, reason := TryBuildAggPlan(sql, meta)
	if plan != nil || reason == "" {
		t.Fatalf("expected COUNT(DISTINCT) to be rejected with UNION ALL guidance, got plan=%+v reason=%q", plan, reason)
	}
}

func TestTwoPhaseAggWithLeadingCommentsAndCreditLimitColumn(t *testing.T) {
	sql := `-- compute total rows per bucket
# second comment
SELECT status, COUNT(*) AS cnt, MAX(credit_limit) AS max_limit
FROM @accounts
GROUP BY status
ORDER BY max_limit DESC
LIMIT 20;`
	meta := AnalyzeStatement(sql)
	plan, reason := TryBuildAggPlan(sql, meta)
	if reason != "" || plan == nil {
		t.Fatalf("expected leading comment aggregate to succeed, got plan=%v reason=%q", plan, reason)
	}
	if !strings.Contains(plan.PushSQL, "credit_limit") {
		t.Fatalf("expected credit_limit column preserved in PushSQL, got %q", plan.PushSQL)
	}
}
