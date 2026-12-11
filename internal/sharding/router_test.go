package sharding

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

type stubLookup struct {
	tables []string
	synced bool
}

func (s stubLookup) ListTablesInGroup(_ context.Context, _ string) ([]string, error) {
	return s.tables, nil
}
func (s stubLookup) ListTablesByPrefix(_ context.Context, prefix string) ([]string, error) {
	var out []string
	for _, t := range s.tables {
		if strings.HasPrefix(t, prefix) {
			out = append(out, t)
		}
	}
	return out, nil
}
func (s stubLookup) TableExistsSet(_ context.Context, candidates []string) (map[string]bool, error) {
	set := map[string]bool{}
	have := map[string]bool{}
	for _, t := range s.tables {
		have[t] = true
	}
	for _, c := range candidates {
		if have[c] {
			set[c] = true
		}
	}
	return set, nil
}
func (s stubLookup) HasSyncedTables(_ context.Context) (bool, error) {
	return s.synced || len(s.tables) > 0, nil
}

func TestResolveRoute_AllStrategies(t *testing.T) {
	ctx := context.Background()

	// 1. Mod with 64-bit user_id
	modRule := Rule{
		ID:           "wallet_mod",
		LogicalTable: "wallet_transactions",
		Strategy: Strategy{
			Type:    StrategyMod,
			Params:  []string{"user_id"},
			Divisor: 128,
			Format:  "wallet_transactions_%03d",
		},
	}
	res, err := ResolveRoute(ctx, modRule, map[string]string{"user_id": "1000037"}, stubLookup{tables: []string{"wallet_transactions_101", "wallet_transactions_102"}})
	if err != nil || !res.Complete || len(res.Tables) != 1 || res.Tables[0] != "wallet_transactions_101" {
		t.Fatalf("mod route failed: res=%+v err=%v", res, err)
	}

	// 2. Composite Mod (multi-tier divisor)
	compRule := Rule{
		ID:           "metric_comp",
		LogicalTable: "metric_rollup",
		Strategy: Strategy{
			Type:     StrategyCompositeMod,
			Params:   []string{"tier", "tenant_id"},
			Fallback: "metric_rollup",
			Branches: map[string]BranchRule{
				"30s,1m": {Divisor: 128, Template: "metric_rollup_{{dim}}_%03d"},
				"5m":     {Divisor: 16, Template: "metric_rollup_5m_%03d"},
			},
		},
	}
	res, err = ResolveRoute(ctx, compRule, map[string]string{"tier": "5m", "tenant_id": "19"}, stubLookup{tables: []string{"metric_rollup_5m_003"}})
	if err != nil || len(res.Tables) != 1 || res.Tables[0] != "metric_rollup_5m_003" {
		t.Fatalf("composite_mod route failed: res=%+v err=%v", res, err)
	}

	// 3. Date or period with missing-table skipping
	dateRule := Rule{
		ID:           "events_daily",
		LogicalTable: "biz_detail_log",
		Strategy: Strategy{
			Type:   StrategyDateOrPeriod,
			Params: []string{"channel_id", "start_date", "end_date"},
		},
	}
	lookup := stubLookup{tables: []string{"biz_detail_log_101_20261201", "biz_detail_log_101_20261203"}}
	res, err = ResolveRoute(ctx, dateRule, map[string]string{"channel_id": "101", "start_date": "20261201", "end_date": "20261203"}, lookup)
	if err != nil || len(res.Tables) != 2 || res.Missing != 1 {
		t.Fatalf("date_or_period intersection failed: res=%+v err=%v", res, err)
	}

	// 4. goja JS sandbox with matchTables(prefix)
	scriptRule := Rule{
		ID:           "script_demo",
		LogicalTable: "biz_detail_log",
		Strategy: Strategy{
			Type:   StrategyScript,
			Params: []string{"channel_id"},
			Code: `function route(params) {
				return matchTables("biz_detail_log_" + params.channel_id + "_");
			}`,
		},
	}
	res, err = ResolveRoute(ctx, scriptRule, map[string]string{"channel_id": "101"}, lookup)
	if err != nil || len(res.Tables) != 2 {
		t.Fatalf("script route failed: res=%+v err=%v", res, err)
	}

	// 5. goja infinite loop must be interrupted within timeout
	loopRule := Rule{
		ID:           "bad_loop",
		LogicalTable: "x",
		Strategy: Strategy{
			Type: StrategyScript,
			Code: `function route() { while(true) {} }`,
		},
	}
	if _, err := ResolveRoute(ctx, loopRule, nil, nil); err == nil {
		t.Fatalf("expected timeout error for infinite JS loop")
	}
}

func TestShardingSafetyFixes(t *testing.T) {
	ctx := context.Background()

	// 1. Synced catalog returning zero matching candidates must return empty Tables + Missing count.
	modRule := Rule{
		ID:           "wallet_mod",
		LogicalTable: "wallet_tx",
		Strategy: Strategy{
			Type:    StrategyMod,
			Params:  []string{"user_id"},
			Divisor: 16,
			Format:  "wallet_tx_%03d",
		},
	}
	syncedEmpty := stubLookup{tables: []string{"unrelated_tbl"}, synced: true}
	res, err := ResolveRoute(ctx, modRule, map[string]string{"user_id": "5"}, syncedEmpty)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(res.Tables) != 0 || res.Missing != 1 {
		t.Fatalf("expected empty Tables and Missing=1 for synced catalog, got %+v", res)
	}

	// 2. composite_mod divisor <= 0 rejected by Validate().
	badPack := RulePack{
		Version: 1,
		Rules: []Rule{{
			ID:           "bad_comp",
			LogicalTable: "orders",
			Strategy: Strategy{
				Type:     StrategyCompositeMod,
				Branches: map[string]BranchRule{"a": {Divisor: 0}},
			},
		}},
	}
	if err := badPack.Validate(); err == nil {
		t.Fatalf("expected Validate error for composite_mod branch divisor <= 0")
	}

	// 3. ExpandUnionAll must not truncate credit_limit column or line comments.
	expanded := ExpandUnionAll("SELECT id, credit_limit FROM @wallet_tx -- trailing comment", "@wallet_tx", []string{"wallet_tx_001", "wallet_tx_002"}, "mysql")
	if !strings.Contains(expanded, "credit_limit") {
		t.Fatalf("credit_limit was truncated during ExpandUnionAll:\n%s", expanded)
	}
}

func TestExpandUnionAll(t *testing.T) {
	sql := "/*+ SHARD(channel_id=101) */\nSELECT id, amount FROM @biz_detail_log WHERE status = 'pending' ORDER BY id DESC LIMIT 100;"
	out := ExpandUnionAll(sql, "@biz_detail_log", []string{"biz_detail_log_101_20261201", "biz_detail_log_101_20261202"}, "mysql")
	if !strings.Contains(out, "'biz_detail_log_101_20261201' AS _shard_table") || !strings.Contains(out, "UNION ALL") {
		t.Fatalf("unexpected UNION ALL expansion:\n%s", out)
	}
}

func TestShardingFixes_V1Fallbacks_LiteralTemplates_AndRangeTruncation(t *testing.T) {
	ctx := context.Background()

	// 1. V1 composite_mod with Fallback must NOT route IN ('1m', '5m') to Fallback with Complete=true.
	compRule := Rule{
		ID:           "metric_comp",
		LogicalTable: "metric_rollup",
		Strategy: Strategy{
			Type:     StrategyCompositeMod,
			Params:   []string{"tier", "tenant_id"},
			Fallback: "metric_rollup",
			Branches: map[string]BranchRule{
				"1m": {Divisor: 4, Template: "metric_rollup_1m_%03d"},
				"5m": {Divisor: 4, Template: "metric_rollup_5m_%03d"},
			},
		},
	}
	compCatalog := []string{"metric_rollup", "metric_rollup_1m_001", "metric_rollup_5m_001"}
	params := ExtractParamsFromWhere(`SELECT * FROM @metric_rollup WHERE tier IN ('1m', '5m') AND tenant_id = 1;`, compRule)
	res, err := ResolveRoute(ctx, compRule, params, stubLookup{tables: compCatalog, synced: true})
	if err != nil {
		t.Fatalf("v1 composite_mod IN failed: %v", err)
	}
	if res.Complete || len(res.Tables) != 3 {
		t.Fatalf("expected fallback to all 3 tables (Complete=false), got %+v", res)
	}

	// V1 mod with IN (1, 2) must not error on "1|2".
	modRule := Rule{
		ID:           "wallet_mod",
		LogicalTable: "wallet_tx",
		Strategy:     Strategy{Type: StrategyMod, Params: []string{"user_id"}, Divisor: 4, Format: "wallet_tx_%03d"},
	}
	modParams := ExtractParamsFromWhere(`SELECT * FROM @wallet_tx WHERE user_id IN (1, 2);`, modRule)
	modRes, err := ResolveRoute(ctx, modRule, modParams, stubLookup{tables: []string{"wallet_tx_001", "wallet_tx_002"}, synced: true})
	if err != nil || modRes.Complete || len(modRes.Tables) != 2 {
		t.Fatalf("expected v1 mod IN to fall back to all shards cleanly, got res=%+v err=%v", modRes, err)
	}

	// 2. Multi-template rule combining literal table + sharded template must NOT let literal suppress sharded tables.
	litPack, err := ImportYAML([]byte(`
tables:
  orders:
    tables:
      - orders_legacy
      - ~_{region}_{user_id % 4:00}
`))
	if err != nil {
		t.Fatalf("ImportYAML literal+sharded failed: %v", err)
	}
	litRule := litPack.Rules[0]
	litCatalog := []string{"orders_legacy", "orders_us_00", "orders_us_01", "orders_eu_00"}

	// No params -> must return all 4 tables with Complete=false (not just orders_legacy with Complete=true!).
	resNoParam, err := ResolveRoute(ctx, litRule, nil, stubLookup{tables: litCatalog, synced: true})
	if err != nil || resNoParam.Complete || len(resNoParam.Tables) != 4 {
		t.Fatalf("literal template masked sharded tables on empty params: %+v err=%v", resNoParam, err)
	}

	// Partial param (region=us) -> must include orders_legacy + orders_us_00 + orders_us_01 with Complete=false.
	resPartial, err := ResolveRoute(ctx, litRule, map[string]string{"region": "us"}, stubLookup{tables: litCatalog, synced: true})
	if err != nil || resPartial.Complete || !reflect.DeepEqual(resPartial.Tables, []string{"orders_legacy", "orders_us_00", "orders_us_01"}) {
		t.Fatalf("literal template masked partial sharded tables: %+v err=%v", resPartial, err)
	}

	// Full params -> orders_legacy + exact shard, Complete=true.
	resFull, err := ResolveRoute(ctx, litRule, map[string]string{"region": "us", "user_id": "5"}, stubLookup{tables: litCatalog, synced: true})
	if err != nil || !resFull.Complete || !reflect.DeepEqual(resFull.Tables, []string{"orders_legacy", "orders_us_01"}) {
		t.Fatalf("literal + exact sharded failed: %+v err=%v", resFull, err)
	}

	// 3. Range exceeding maxBucketExpansion (>1024):
	//    (a) divisor > 1024 must NOT return empty tables; must scan catalog and mark Complete=false.
	bigModPack, err := ImportYAML([]byte("tables:\n  wallet:\n    table: ~_{id % 2048:0000}\n"))
	if err != nil {
		t.Fatal(err)
	}
	bigCatalog := []string{"wallet_0001", "wallet_0500", "wallet_1500"}
	resBigMod, err := ResolveRoute(ctx, bigModPack.Rules[0], map[string]string{"id": "1..5000"}, stubLookup{tables: bigCatalog, synced: true})
	if err != nil || resBigMod.Complete || !reflect.DeepEqual(resBigMod.Tables, bigCatalog) {
		t.Fatalf("mod divisor > 1024 truncated/emptied result: %+v err=%v", resBigMod, err)
	}

	//    (b) integer range > 1024 must NOT drop shards > 1024 and must set Complete=false.
	intPack, err := ImportYAML([]byte("tables:\n  chunk:\n    table: ~_{id:0000}\n"))
	if err != nil {
		t.Fatal(err)
	}
	intCatalog := []string{"chunk_0001", "chunk_0500", "chunk_1500"}
	resIntRange, err := ResolveRoute(ctx, intPack.Rules[0], map[string]string{"id": "1..2000"}, stubLookup{tables: intCatalog, synced: true})
	if err != nil || resIntRange.Complete || !reflect.DeepEqual(resIntRange.Tables, intCatalog) {
		t.Fatalf("int range > 1024 dropped shards or marked complete: %+v err=%v", resIntRange, err)
	}

	//    (c) multi-template where one template hits truncation and another succeeds must still mark overall Complete=false.
	multiTruncPack, err := ImportYAML([]byte(`
tables:
  events:
    tables:
      - ~_{id:0000}
      - ~_{tag}
`))
	if err != nil {
		t.Fatal(err)
	}
	mtCatalog := []string{"events_0001", "events_1500", "events_hot"}
	resMT, err := ResolveRoute(ctx, multiTruncPack.Rules[0], map[string]string{"id": "1..2000", "tag": "hot"}, stubLookup{tables: mtCatalog, synced: true})
	if err != nil || resMT.Complete || len(resMT.Tables) != 3 {
		t.Fatalf("expected truncated branch to keep all tables and Complete=false, got %+v err=%v", resMT, err)
	}
	_ = fmt.Sprintf("verified %d", len(resMT.Tables))
}
