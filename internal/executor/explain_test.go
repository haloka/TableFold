package executor

import (
	"context"
	"testing"

	"github.com/haloka/TableFold/internal/i18n"
)

func TestParseMySQLTreePlan(t *testing.T) {
	sample := `-> Limit: 200 row(s)  (cost=1234.5 rows=200) (actual time=12.10..12.40 rows=200 loops=1)
    -> Sort: biz_detail_log_101.id DESC, limit input to 200 row(s) per chunk  (cost=1234.5 rows=5000) (actual time=12.00..12.30 rows=200 loops=1)
        -> Filter: (biz_detail_log_101.status = 'pending')  (cost=900.0 rows=500) (actual time=0.20..9.80 rows=3200 loops=1)
            -> Table scan on biz_detail_log_101  (cost=900.0 rows=50000) (actual time=0.10..8.10 rows=50000 loops=1)`

	root, totalMs := ParseMySQLTreePlan(sample, true)
	if totalMs == nil || *totalMs != 12.4 {
		t.Fatalf("unexpected totalMs: %v", totalMs)
	}
	if root.Op != "Limit" || len(root.Children) != 1 || root.Children[0].Op != "Sort" {
		t.Fatalf("unexpected MySQL tree structure: %+v", root)
	}
	filterNode := root.Children[0].Children[0]
	if filterNode.Misestimate < 4 {
		t.Fatalf("expected misestimate >= 4 on Filter (3200 vs 500), got %+v", filterNode)
	}
	scanNode := filterNode.Children[0]
	if scanNode.Tag != "Full Table Scan" || scanNode.TagKind != "full_scan" || scanNode.SelfMs == nil || *scanNode.SelfMs != 8.1 {
		t.Fatalf("unexpected Table scan node: %+v", scanNode)
	}

	rootZh, _ := ParseMySQLTreePlanContext(i18n.WithLocale(context.Background(), i18n.LocaleZhCN), sample, true)
	scanZh := rootZh.Children[0].Children[0].Children[0]
	if scanZh.Tag != "全表扫描" || scanZh.TagKind != "full_scan" {
		t.Fatalf("unexpected zh-CN Table scan node: %+v", scanZh)
	}
}

func TestParsePostgresJSONPlan(t *testing.T) {
	sample := `[{
		"Plan": {
			"Node Type": "Limit",
			"Plan Rows": 200,
			"Actual Rows": 200,
			"Actual Loops": 1,
			"Actual Total Time": 14.5,
			"Plans": [{
				"Node Type": "Seq Scan",
				"Relation Name": "orders_001",
				"Filter": "(status = 'pending'::text)",
				"Plan Rows": 1000,
				"Actual Rows": 9500,
				"Actual Loops": 1,
				"Actual Total Time": 13.8
			}]
		},
		"Execution Time": 14.9
	}]`

	root, totalMs, err := ParsePostgresJSONPlan(sample, true)
	if err != nil {
		t.Fatalf("ParsePostgresJSONPlan failed: %v", err)
	}
	if totalMs == nil || *totalMs != 14.9 {
		t.Fatalf("unexpected execution time: %v", totalMs)
	}
	if len(root.Children) != 1 || root.Children[0].Tag != "Full Table Scan" || root.Children[0].TagKind != "full_scan" || root.Children[0].Misestimate != 10 {
		t.Fatalf("unexpected PG Seq Scan node: %+v", root.Children)
	}
	rootZh, _, err := ParsePostgresJSONPlanContext(i18n.WithLocale(context.Background(), i18n.LocaleZhCN), sample, true)
	if err != nil {
		t.Fatalf("ParsePostgresJSONPlanContext(zh-CN) failed: %v", err)
	}
	if len(rootZh.Children) != 1 || rootZh.Children[0].Tag != "全表扫描" || rootZh.Children[0].TagKind != "full_scan" {
		t.Fatalf("unexpected zh-CN PG Seq Scan node: %+v", rootZh.Children)
	}
}
