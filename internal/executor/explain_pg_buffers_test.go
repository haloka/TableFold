package executor

import (
	"context"
	"strings"
	"testing"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/i18n"
)

func TestParsePostgresJSONPlan_BuffersExclusiveAndDiagnostics(t *testing.T) {
	rawJSON := `[
	  {
	    "Execution Time": 48.62,
	    "Plan": {
	      "Node Type": "Sort",
	      "Sort Key": ["created_at DESC"],
	      "Sort Method": "external merge",
	      "Sort Space Used": 20480,
	      "Sort Space Type": "Disk",
	      "Plan Rows": 1000,
	      "Actual Rows": 500,
	      "Actual Loops": 1,
	      "Actual Total Time": 48.20,
	      "Shared Hit Blocks": 1250,
	      "Shared Read Blocks": 420,
	      "Temp Read Blocks": 2560,
	      "Temp Written Blocks": 2565,
	      "Plans": [
	        {
	          "Node Type": "Nested Loop",
	          "Plan Rows": 1000,
	          "Actual Rows": 500,
	          "Actual Loops": 1,
	          "Actual Total Time": 32.10,
	          "Shared Hit Blocks": 1245,
	          "Shared Read Blocks": 420,
	          "Temp Read Blocks": 0,
	          "Temp Written Blocks": 0,
	          "Plans": [
	            {
	              "Node Type": "Index Only Scan",
	              "Schema": "public",
	              "Relation Name": "orders",
	              "Index Name": "idx_orders_tenant_created",
	              "Plan Rows": 100,
	              "Actual Rows": 500,
	              "Actual Loops": 1,
	              "Actual Total Time": 12.00,
	              "Shared Hit Blocks": 600,
	              "Shared Read Blocks": 120,
	              "Heap Fetches": 180
	            },
	            {
	              "Node Type": "Index Scan",
	              "Schema": "public",
	              "Relation Name": "customers",
	              "Index Name": "customers_pkey",
	              "Plan Rows": 1,
	              "Actual Rows": 1,
	              "Actual Loops": 500,
	              "Actual Total Time": 0.03,
	              "Shared Hit Blocks": 640,
	              "Shared Read Blocks": 300
	            }
	          ]
	        }
	      ]
	    }
	  }
	]`

	root, totalMs, err := ParsePostgresJSONPlan(rawJSON, true)
	if err != nil {
		t.Fatalf("ParsePostgresJSONPlan error: %v", err)
	}
	if totalMs == nil || *totalMs != 48.62 {
		t.Fatalf("expected totalMs=48.62, got %v", totalMs)
	}

	// Sort node inclusive hit=1250, child Nested Loop hit=1245 => self hit = 5; read=420-420=0; tempWritten=2565.
	if root.SharedHitBlocks == nil || *root.SharedHitBlocks != 5 {
		t.Fatalf("expected Sort exclusive SharedHitBlocks=5, got %v", root.SharedHitBlocks)
	}
	if root.SharedReadBlocks == nil || *root.SharedReadBlocks != 0 {
		t.Fatalf("expected Sort exclusive SharedReadBlocks=0, got %v", root.SharedReadBlocks)
	}
	if root.TempWrittenBlocks == nil || *root.TempWrittenBlocks != 2565 {
		t.Fatalf("expected Sort TempWrittenBlocks=2565, got %v", root.TempWrittenBlocks)
	}
	if root.SortSpaceType != "Disk" || root.SortMethod != "external merge" {
		t.Fatalf("expected Disk sort metadata, got %q / %q", root.SortMethod, root.SortSpaceType)
	}

	nl := root.Children[0]
	// Nested Loop inclusive hit=1245, children = 600 + 640 = 1240 => self hit = 5.
	if nl.SharedHitBlocks == nil || *nl.SharedHitBlocks != 5 {
		t.Fatalf("expected Nested Loop exclusive SharedHitBlocks=5, got %v", nl.SharedHitBlocks)
	}

	ios := nl.Children[0]
	if ios.HeapFetches == nil || *ios.HeapFetches != 180 {
		t.Fatalf("expected Index Only Scan HeapFetches=180, got %v", ios.HeapFetches)
	}

	cust := nl.Children[1]
	// ActualRows=1 * ActualLoops=500 => 500
	if cust.Rows == nil || *cust.Rows != 500 {
		t.Fatalf("expected Index Scan actual rows * loops = 500, got %v", cust.Rows)
	}

	diags := buildPlanDiagnostics(context.Background(), &root, "orders", 1, nil, driver.DialectPostgres)
	var hasHeapDiag, hasDiskDiag bool
	for _, d := range diags {
		if strings.Contains(d.Title, "Heap Fetches") && strings.Contains(d.SQL, `VACUUM (VERBOSE, ANALYZE) "public"."orders"`) {
			hasHeapDiag = true
		}
		if d.Code == "external_sort" && strings.Contains(d.Title, "External disk sort") && strings.Contains(d.SQL, "work_mem") {
			hasDiskDiag = true
		}
	}
	if !hasHeapDiag {
		t.Fatalf("expected Heap Fetches VACUUM diagnostic, got %+v", diags)
	}
	if !hasDiskDiag {
		t.Fatalf("expected Disk sort diagnostic, got %+v", diags)
	}

	diagsZh := buildPlanDiagnostics(i18n.WithLocale(context.Background(), i18n.LocaleZhCN), &root, "orders", 1, nil, driver.DialectPostgres)
	hasDiskDiagZh := false
	for _, d := range diagsZh {
		if strings.Contains(d.Title, "外部磁盘排序") && strings.Contains(d.SQL, "work_mem") {
			hasDiskDiagZh = true
		}
	}
	if !hasDiskDiagZh {
		t.Fatalf("expected zh-CN Disk sort diagnostic, got %+v", diagsZh)
	}
}
