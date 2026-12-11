package sharding

import "testing"

func TestRulePackYAMLRoundTrip(t *testing.T) {
	raw := `
version: 1
name: demo-pack
rules:
  - id: orders_mod
    logical_table: orders
    display_name: "Orders (128 shards)"
    group_pattern: "^orders_[0-9]{3}$"
    strategy:
      type: mod
      params: [user_id]
      divisor: 128
      format: "orders_%03d"
  - id: events_script
    logical_table: events_log
    display_name: "Events Daily"
    group_pattern: "^events_log_[0-9]+_[0-9]{8}$"
    strategy:
      type: script
      params: [channel_id, start_date]
      code: "function route(params, existing) { return []; }"
`
	pack, err := ImportYAML([]byte(raw))
	if err != nil {
		t.Fatalf("ImportYAML failed: %v", err)
	}
	if len(pack.Rules) != 2 {
		t.Fatalf("expected 2 rules, got %d", len(pack.Rules))
	}

	out, err := ExportYAML(pack)
	if err != nil {
		t.Fatalf("ExportYAML failed: %v", err)
	}
	roundTrip, err := ImportYAML(out)
	if err != nil {
		t.Fatalf("re-import failed: %v", err)
	}
	if roundTrip.Name != pack.Name || len(roundTrip.Rules) != 2 {
		t.Fatalf("round-trip mismatch: %+v", roundTrip)
	}
}

func TestRulePackValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		yaml string
	}{
		{
			name: "missing version",
			yaml: "version: 0\nrules: []\n",
		},
		{
			name: "invalid regex",
			yaml: "version: 1\nrules:\n  - id: bad\n    logical_table: t\n    group_pattern: \"[unclosed\"\n    strategy:\n      type: mod\n      divisor: 4\n",
		},
		{
			name: "duplicate id",
			yaml: "version: 1\nrules:\n  - id: dup\n    logical_table: a\n    strategy:\n      type: mod\n      divisor: 4\n  - id: dup\n    logical_table: b\n    strategy:\n      type: mod\n      divisor: 8\n",
		},
		{
			name: "unsupported strategy",
			yaml: "version: 1\nrules:\n  - id: x\n    logical_table: a\n    strategy:\n      type: unknown\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ImportYAML([]byte(tc.yaml)); err == nil {
				t.Fatalf("expected validation error for %s, got nil", tc.name)
			}
		})
	}
}

func TestRulePackV2CollectionsSection(t *testing.T) {
	raw := `
version: 2
name: mongo-logs
collections:
  app_logs: ~_{ts:yyyyMMdd}
`
	pack, err := ImportYAML([]byte(raw))
	if err != nil {
		t.Fatalf("ImportYAML collections failed: %v", err)
	}
	if len(pack.Rules) != 1 || pack.Rules[0].LogicalTable != "app_logs" {
		t.Fatalf("unexpected rules: %+v", pack.Rules)
	}
	res, err := ResolveRoute(t.Context(), pack.Rules[0], map[string]string{
		"ts": "2026-12-01..2026-12-03",
	}, nil)
	if err != nil {
		t.Fatalf("ResolveRoute failed: %v", err)
	}
	if len(res.Tables) != 3 || res.Tables[0] != "app_logs_20261201" || res.Tables[2] != "app_logs_20261203" {
		t.Fatalf("unexpected routed collections: %+v", res.Tables)
	}

	// Duplicate across tables and collections must be rejected.
	dupYAML := `
tables:
  app_logs: ~_{ts:yyyyMMdd}
collections:
  app_logs: ~_{ts:yyyyMM}
`
	if _, err := ImportYAML([]byte(dupYAML)); err == nil {
		t.Fatal("expected duplicate logical name error across tables and collections")
	}
}
