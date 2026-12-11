package metadata

import (
	"fmt"
	"testing"

	"github.com/haloka/TableFold/internal/sharding"
)

func TestFoldTableNames(t *testing.T) {
	var tables []string
	// 128 mod-sharded tables
	for i := 0; i < 128; i++ {
		tables = append(tables, fmt.Sprintf("orders_%03d", i))
	}
	// Multi-tier tables
	for i := 0; i < 16; i++ {
		tables = append(tables, fmt.Sprintf("metric_rollup_5m_%03d", i))
	}
	// Date/period incremental tables
	for d := 20261201; d <= 20261207; d++ {
		tables = append(tables, fmt.Sprintf("events_log_101_%d", d))
	}
	// Standalone table
	tables = append(tables, "sys_config")

	rules := []sharding.Rule{
		{
			ID:           "events_rule",
			LogicalTable: "events_log",
			DisplayName:  "Events Log (Daily)",
			GroupPattern: `^events_log_[0-9]+_[0-9]{8}$`,
		},
	}

	groups := FoldTableNames(tables, rules, 10)
	if len(groups) != 4 {
		t.Fatalf("expected 4 folded groups, got %d: %+v", len(groups), groups)
	}

	// Largest group comes first
	if groups[0].Key != "orders_*" || groups[0].Count != 128 {
		t.Fatalf("unexpected top group: %+v", groups[0])
	}
	if groups[0].TemplateName != "orders_000" {
		t.Fatalf("expected template orders_000, got %s", groups[0].TemplateName)
	}
	if len(groups[0].SampleTables) != 10 {
		t.Fatalf("expected 10 sampled tables, got %d", len(groups[0].SampleTables))
	}

	// Custom rule matched group
	var foundEvents bool
	var foundStandalone bool
	for _, g := range groups {
		if g.Key == "@events_log" {
			foundEvents = true
			if g.Count != 7 || g.RuleID != "events_rule" {
				t.Fatalf("unexpected events group: %+v", g)
			}
		}
		if g.Key == "sys_config" {
			foundStandalone = true
			if g.Count != 1 || g.DisplayName != "sys_config" {
				t.Fatalf("unexpected standalone group: %+v", g)
			}
		}
	}
	if !foundEvents || !foundStandalone {
		t.Fatalf("missing expected groups: events=%v standalone=%v", foundEvents, foundStandalone)
	}
}
