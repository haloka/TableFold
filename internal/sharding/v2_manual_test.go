package sharding

import (
	"context"
	"fmt"
	"reflect"
	"regexp"
	"testing"
)

func mustRuleByLogical(t *testing.T, pack RulePack, logical string) Rule {
	t.Helper()
	for _, r := range pack.Rules {
		if r.LogicalTable == logical {
			return r
		}
	}
	t.Fatalf("rule %q not found in pack", logical)
	return Rule{}
}

func routeSQL(t *testing.T, rule Rule, sqlText string, tables []string) RouteResult {
	t.Helper()
	params := ExtractParamsFromWhere(sqlText, rule)
	res, err := ResolveRoute(context.Background(), rule, params, stubLookup{tables: tables, synced: true})
	if err != nil {
		t.Fatalf("ResolveRoute(%s) for SQL %q (params=%v) failed: %v", rule.LogicalTable, sqlText, params, err)
	}
	return res
}

func TestV2Manual_AllNineScenariosAndRoundTrip(t *testing.T) {
	fullYAML := `
name: prod-app-sharding-pack

tables:
  # Scenario 1: mod (padded, unpadded, custom prefix)
  wallet_transactions:
    label: Wallet Transactions (128 shards)
    table: ~_{user_id % 128:000}
  user_profile: ~_{user_id % 16}
  custom_orders: t_trade_order_{user_id % 64:00}
  regional_orders: ~_{region}

  # Scenario 2: integer division buckets
  order_archive: ~_{id / 1000000}

  # Scenario 3: pure date/month/year
  audit_log: ~_{created_at:yyyyMMdd}
  monthly_bill: ~_{bill_time:yyyyMM}
  monthly_report: ~_{report_time:yyyy_MM}
  ledger_history: ~_{created_at:yyyy}

  # Scenario 4: date-sharded tables with date-prefix+seq column values
  batch_order: ~_{batch_no[:8]:yyyyMMdd}
  shop_order: ~_{order_no[3:11]:yyyyMMdd}
  batch_fast: ~_{batch_no[:6]:yyyyMMdd}
  pay_record: ~_{pay_no[-2:]:00}
  pay_flow: ~_{pay_no[-4:] % 64:00}
  orders: ~_{order_no[:8] | created_at:yyyyMMdd}

  # Scenario 5: physical table with date + sub-shard sequence / secondary mod
  biz_log: ~_{created_at:yyyyMMdd}_{*:0}
  biz_log_compact: ~_{created_at:yyyyMMdd}{*:00}
  trade: ~_{created_at:yyyyMMdd}_{user_id % 8}

  # Scenario 6 & 7: multi-dim & multi-template list
  biz_detail_log:
    label: Business Detail Log
    tables:
      - ~_{channel_id:0}_{created_at:yyyyMMdd}
      - ~_{channel_id:0}_{period}

  # Scenario 8: ordered switch / cases / default
  metric_rollup:
    label: Metric Rollup (by tier)
    switch: tier
    cases:
      30s, 1m: ~_{tier}_{tenant_id % 128:000}
      5m: ~_5m_{tenant_id % 16:000}
      default: metric_rollup

  # Scenario 9: script fallback
  device_events:
    label: Device Events (custom hash)
    group: "^device_events_[0-9a-f]{2}$"
    params: [device_id]
    script: |
      function route(params, existingTables) {
        if (!params.device_id) {
          return matchTables("device_events_");
        }
        return ["device_events_0a"];
      }
`
	pack, err := ImportYAML([]byte(fullYAML))
	if err != nil {
		t.Fatalf("ImportYAML(v2) failed: %v", err)
	}
	if pack.Version != 2 {
		t.Fatalf("expected Version=2, got %d", pack.Version)
	}

	// Verify v2 ExportYAML -> ImportYAML round-trip preserves rule count, order, and semantics.
	exported, err := ExportYAML(pack)
	if err != nil {
		t.Fatalf("ExportYAML(v2) failed: %v", err)
	}
	roundTrip, err := ImportYAML(exported)
	if err != nil {
		t.Fatalf("re-import v2 YAML failed: %v\nYAML:\n%s", err, string(exported))
	}
	if len(roundTrip.Rules) != len(pack.Rules) {
		t.Fatalf("round-trip rule count mismatch: got %d want %d", len(roundTrip.Rules), len(pack.Rules))
	}
	for i := range pack.Rules {
		if roundTrip.Rules[i].LogicalTable != pack.Rules[i].LogicalTable || roundTrip.Rules[i].GroupPattern != pack.Rules[i].GroupPattern {
			t.Fatalf("rule[%d] round-trip mismatch: got %+v want %+v", i, roundTrip.Rules[i], pack.Rules[i])
		}
	}

	// Anti-greedy group_pattern check: `{region}` must compile to `[^_]+` and NOT match `regional_orders_item_001`.
	regRule := mustRuleByLogical(t, pack, "regional_orders")
	regRe := regexp.MustCompile(regRule.GroupPattern)
	if !regRe.MatchString("regional_orders_cn") || regRe.MatchString("regional_orders_item_001") {
		t.Fatalf("unexpected {region} regex %q behavior", regRule.GroupPattern)
	}

	// Scenario 1: Mod + IN (...)
	walletRule := mustRuleByLogical(t, pack, "wallet_transactions")
	walletCatalog := []string{"wallet_transactions_101", "wallet_transactions_102", "wallet_transactions_000"}
	res := routeSQL(t, walletRule, "SELECT * FROM @wallet_transactions WHERE user_id = 1000037;", walletCatalog)
	if !res.Complete || !reflect.DeepEqual(res.Tables, []string{"wallet_transactions_101"}) {
		t.Fatalf("Scenario 1 single mod failed: %+v", res)
	}
	res = routeSQL(t, walletRule, "SELECT * FROM @wallet_transactions WHERE user_id IN (1000037, 1000038);", walletCatalog)
	if !res.Complete || !reflect.DeepEqual(res.Tables, []string{"wallet_transactions_101", "wallet_transactions_102"}) {
		t.Fatalf("Scenario 1 IN mod failed: %+v", res)
	}
	customOrders := mustRuleByLogical(t, pack, "custom_orders")
	res = routeSQL(t, customOrders, "SELECT * FROM @custom_orders WHERE user_id = 69;", []string{"t_trade_order_05"})
	if !reflect.DeepEqual(res.Tables, []string{"t_trade_order_05"}) {
		t.Fatalf("Scenario 1 custom prefix failed: %+v", res)
	}

	// Scenario 2: Integer division bucket (= and BETWEEN)
	archRule := mustRuleByLogical(t, pack, "order_archive")
	archCatalog := []string{"order_archive_0", "order_archive_1", "order_archive_2", "order_archive_3"}
	res = routeSQL(t, archRule, "SELECT * FROM @order_archive WHERE id = 2350000;", archCatalog)
	if !reflect.DeepEqual(res.Tables, []string{"order_archive_2"}) {
		t.Fatalf("Scenario 2 single bucket failed: %+v", res)
	}
	res = routeSQL(t, archRule, "SELECT * FROM @order_archive WHERE id BETWEEN 950000 AND 2100000;", archCatalog)
	if !reflect.DeepEqual(res.Tables, []string{"order_archive_0", "order_archive_1", "order_archive_2"}) {
		t.Fatalf("Scenario 2 BETWEEN buckets failed: %+v", res)
	}

	// Scenario 3: Date / Month / Year (= DATETIME, BETWEEN, >= AND <)
	auditRule := mustRuleByLogical(t, pack, "audit_log")
	auditCatalog := []string{"audit_log_20261201", "audit_log_20261202", "audit_log_20261203", "audit_log_20261207"}
	res = routeSQL(t, auditRule, "SELECT * FROM @audit_log WHERE created_at = '2026-12-07 14:30:00';", auditCatalog)
	if !reflect.DeepEqual(res.Tables, []string{"audit_log_20261207"}) {
		t.Fatalf("Scenario 3 datetime equality failed: %+v", res)
	}
	res = routeSQL(t, auditRule, "SELECT * FROM @audit_log WHERE created_at BETWEEN '2026-12-01' AND '2026-12-03';", auditCatalog)
	if !reflect.DeepEqual(res.Tables, []string{"audit_log_20261201", "audit_log_20261202", "audit_log_20261203"}) {
		t.Fatalf("Scenario 3 BETWEEN dates failed: %+v", res)
	}
	res = routeSQL(t, auditRule, "SELECT * FROM @audit_log WHERE created_at >= '2026-12-01 00:00:00' AND created_at < '2026-12-03 00:00:00';", auditCatalog)
	if !reflect.DeepEqual(res.Tables, []string{"audit_log_20261201", "audit_log_20261202", "audit_log_20261203"}) {
		t.Fatalf("Scenario 3 >= and < dates failed: %+v", res)
	}
	billRule := mustRuleByLogical(t, pack, "monthly_bill")
	billCatalog := []string{"monthly_bill_202610", "monthly_bill_202611", "monthly_bill_202612"}
	res = routeSQL(t, billRule, "SELECT * FROM @monthly_bill WHERE bill_time BETWEEN '2026-10-01' AND '2026-12-07';", billCatalog)
	if !reflect.DeepEqual(res.Tables, billCatalog) {
		t.Fatalf("Scenario 3 monthly BETWEEN failed: %+v", res)
	}

	// Scenario 4: Date-prefix + sequence column slicing, 2-digit year, negative slice, | fallback, LIKE, IN, invalid date rejection
	batchOrder := mustRuleByLogical(t, pack, "batch_order")
	batchOrderCatalog := []string{"batch_order_20261130", "batch_order_20261205", "batch_order_20261206", "batch_order_20261207"}
	res = routeSQL(t, batchOrder, "SELECT * FROM @batch_order WHERE batch_no = '20261207088';", batchOrderCatalog)
	if !reflect.DeepEqual(res.Tables, []string{"batch_order_20261207"}) {
		t.Fatalf("Scenario 4.1 batch_no[:8] = failed: %+v", res)
	}
	res = routeSQL(t, batchOrder, "SELECT * FROM @batch_order WHERE batch_no >= '20261205001' AND batch_no <= '20261207120';", batchOrderCatalog)
	if !reflect.DeepEqual(res.Tables, []string{"batch_order_20261205", "batch_order_20261206", "batch_order_20261207"}) {
		t.Fatalf("Scenario 4.6 batch_no range failed: %+v", res)
	}
	res = routeSQL(t, batchOrder, "SELECT * FROM @batch_order WHERE batch_no LIKE '20261207%';", batchOrderCatalog)
	if !res.Complete || !reflect.DeepEqual(res.Tables, []string{"batch_order_20261207"}) {
		t.Fatalf("Scenario 4.6 batch_no LIKE 8-digit failed: %+v", res)
	}
	res = routeSQL(t, batchOrder, "SELECT * FROM @batch_order WHERE batch_no LIKE '202612%';", batchOrderCatalog)
	if !reflect.DeepEqual(res.Tables, []string{"batch_order_20261205", "batch_order_20261206", "batch_order_20261207"}) {
		t.Fatalf("Scenario 4.6 batch_no LIKE 6-digit month narrowing failed: %+v", res)
	}
	res = routeSQL(t, batchOrder, "SELECT * FROM @batch_order WHERE batch_no IN ('20261206001', '20261207005', '20261207088');", batchOrderCatalog)
	if !reflect.DeepEqual(res.Tables, []string{"batch_order_20261206", "batch_order_20261207"}) {
		t.Fatalf("Scenario 4.6 batch_no IN failed: %+v", res)
	}
	// Invalid calendar date (Feb 30) must return an error rather than generating batch_order_20260230.
	if _, badErr := ResolveRoute(context.Background(), batchOrder, map[string]string{"batch_no": "20260230001"}, nil); badErr == nil {
		t.Fatalf("expected error for invalid calendar date 20260230001, got nil")
	}

	shopOrder := mustRuleByLogical(t, pack, "shop_order")
	res = routeSQL(t, shopOrder, "SELECT * FROM @shop_order WHERE order_no = 'ORD20261207000123';", []string{"shop_order_20261207"})
	if !reflect.DeepEqual(res.Tables, []string{"shop_order_20261207"}) {
		t.Fatalf("Scenario 4.2 order_no[3:11] failed: %+v", res)
	}

	batchFast := mustRuleByLogical(t, pack, "batch_fast")
	res = routeSQL(t, batchFast, "SELECT * FROM @batch_fast WHERE batch_no = '261207088';", []string{"batch_fast_20261207"})
	if !reflect.DeepEqual(res.Tables, []string{"batch_fast_20261207"}) {
		t.Fatalf("Scenario 4.3 2-digit year batch_no[:6]:yyyyMMdd failed: %+v", res)
	}

	payRecord := mustRuleByLogical(t, pack, "pay_record")
	res = routeSQL(t, payRecord, "SELECT * FROM @pay_record WHERE pay_no = 'PAY20261207000907';", []string{"pay_record_07"})
	if !reflect.DeepEqual(res.Tables, []string{"pay_record_07"}) {
		t.Fatalf("Scenario 4.4 pay_no[-2:]:00 failed: %+v", res)
	}

	payFlow := mustRuleByLogical(t, pack, "pay_flow")
	// 918 % 64 = 22
	res = routeSQL(t, payFlow, "SELECT * FROM @pay_flow WHERE pay_no = 'PAY20261207000918';", []string{"pay_flow_22"})
	if !reflect.DeepEqual(res.Tables, []string{"pay_flow_22"}) {
		t.Fatalf("Scenario 4.4 pay_no[-4:] %% 64:00 failed: %+v", res)
	}

	ordersFallback := mustRuleByLogical(t, pack, "orders")
	res = routeSQL(t, ordersFallback, "SELECT * FROM @orders WHERE order_no = '20261207000123';", []string{"orders_20261207"})
	if !reflect.DeepEqual(res.Tables, []string{"orders_20261207"}) {
		t.Fatalf("Scenario 4.5 primary col order_no[:8] failed: %+v", res)
	}
	res = routeSQL(t, ordersFallback, "SELECT * FROM @orders WHERE created_at = '2026-12-07 10:00:00';", []string{"orders_20261207"})
	if !reflect.DeepEqual(res.Tables, []string{"orders_20261207"}) {
		t.Fatalf("Scenario 4.5 fallback col created_at failed: %+v", res)
	}

	// Scenario 5: Physical table with date + sub-shard sequence ({*:0}, {*:00}) & secondary mod
	bizLog := mustRuleByLogical(t, pack, "biz_log")
	bizLogCatalog := []string{"biz_log_20261206_01", "biz_log_20261207_01", "biz_log_20261207_02"}
	res = routeSQL(t, bizLog, "SELECT * FROM @biz_log WHERE created_at = '2026-12-07';", bizLogCatalog)
	if !res.Complete || !reflect.DeepEqual(res.Tables, []string{"biz_log_20261207_01", "biz_log_20261207_02"}) {
		t.Fatalf("Scenario 5.1 {*:0} sub-shards failed: %+v", res)
	}
	bizLogCompact := mustRuleByLogical(t, pack, "biz_log_compact")
	res = routeSQL(t, bizLogCompact, "SELECT * FROM @biz_log_compact WHERE created_at = '2026-12-07';", []string{"biz_log_compact_2026120701", "biz_log_compact_2026120702", "biz_log_compact_2026120601"})
	if !res.Complete || !reflect.DeepEqual(res.Tables, []string{"biz_log_compact_2026120701", "biz_log_compact_2026120702"}) {
		t.Fatalf("Scenario 5.1 compact {*:00} failed: %+v", res)
	}
	tradeRule := mustRuleByLogical(t, pack, "trade")
	var tradeCatalog []string
	for _, d := range []string{"20261206", "20261207"} {
		for m := 0; m < 8; m++ {
			tradeCatalog = append(tradeCatalog, fmt.Sprintf("trade_%s_%d", d, m))
		}
	}
	res = routeSQL(t, tradeRule, "SELECT * FROM @trade WHERE created_at = '2026-12-07' AND user_id = 1000037;", tradeCatalog)
	if !res.Complete || !reflect.DeepEqual(res.Tables, []string{"trade_20261207_5"}) {
		t.Fatalf("Scenario 5.2 two-level exact failed: %+v", res)
	}
	res = routeSQL(t, tradeRule, "SELECT * FROM @trade WHERE created_at BETWEEN '2026-12-06' AND '2026-12-07';", tradeCatalog)
	if res.Complete || len(res.Tables) != 16 {
		t.Fatalf("Scenario 5.2 date-only partial narrowing expected 16 tables (Complete=false), got %+v", res)
	}

	// Scenario 6 & 7: Multi-dim partial narrowing + multi-template array
	bizDetail := mustRuleByLogical(t, pack, "biz_detail_log")
	detailCatalog := []string{
		"biz_detail_log_101_20261206",
		"biz_detail_log_101_20261207",
		"biz_detail_log_101_2026Q4",
		"biz_detail_log_102_20261207",
	}
	// Exact date template
	res = routeSQL(t, bizDetail, "SELECT * FROM @biz_detail_log WHERE channel_id = 101 AND created_at = '2026-12-07';", detailCatalog)
	if !res.Complete || !reflect.DeepEqual(res.Tables, []string{"biz_detail_log_101_20261207"}) {
		t.Fatalf("Scenario 7 date template failed: %+v", res)
	}
	// Exact period template
	res = routeSQL(t, bizDetail, "SELECT * FROM @biz_detail_log WHERE channel_id = 101 AND period = '2026Q4';", detailCatalog)
	if !res.Complete || !reflect.DeepEqual(res.Tables, []string{"biz_detail_log_101_2026Q4"}) {
		t.Fatalf("Scenario 7 period template failed: %+v", res)
	}
	// Only channel_id provided -> merges narrowed tables across both templates for channel 101
	res = routeSQL(t, bizDetail, "SELECT * FROM @biz_detail_log WHERE channel_id = 101;", detailCatalog)
	if res.Complete || !reflect.DeepEqual(res.Tables, []string{"biz_detail_log_101_20261206", "biz_detail_log_101_20261207", "biz_detail_log_101_2026Q4"}) {
		t.Fatalf("Scenario 6/7 channel_id prefix narrowing failed: %+v", res)
	}
	// Only created_at provided -> narrows across all channels for 20261207
	res = routeSQL(t, bizDetail, "SELECT * FROM @biz_detail_log WHERE created_at = '2026-12-07';", detailCatalog)
	if res.Complete || !reflect.DeepEqual(res.Tables, []string{"biz_detail_log_101_20261207", "biz_detail_log_102_20261207"}) {
		t.Fatalf("Scenario 6 created_at suffix narrowing failed: %+v", res)
	}

	// Scenario 8: Ordered switch / cases / default
	metricRes := mustRuleByLogical(t, pack, "metric_rollup")
	if !reflect.DeepEqual(metricRes.OrderedBranches(), []string{"30s", "1m", "5m"}) {
		t.Fatalf("unexpected OrderedBranches: %v", metricRes.OrderedBranches())
	}
	metricCatalog := []string{"metric_rollup", "metric_rollup_1m_019", "metric_rollup_5m_000", "metric_rollup_5m_003", "metric_rollup_5m_015"}
	res = routeSQL(t, metricRes, "SELECT * FROM @metric_rollup WHERE tier = '5m' AND tenant_id = 19;", metricCatalog)
	if !res.Complete || !reflect.DeepEqual(res.Tables, []string{"metric_rollup_5m_003"}) {
		t.Fatalf("Scenario 8 switch 5m exact failed: %+v", res)
	}
	res = routeSQL(t, metricRes, "SELECT * FROM @metric_rollup WHERE tier = '5m';", metricCatalog)
	if res.Complete || !reflect.DeepEqual(res.Tables, []string{"metric_rollup_5m_000", "metric_rollup_5m_003", "metric_rollup_5m_015"}) {
		t.Fatalf("Scenario 8 switch 5m partial narrowing failed: %+v", res)
	}
	res = routeSQL(t, metricRes, "SELECT * FROM @metric_rollup WHERE tier = 'daily' AND tenant_id = 19;", metricCatalog)
	if !res.Complete || !reflect.DeepEqual(res.Tables, []string{"metric_rollup"}) {
		t.Fatalf("Scenario 8 switch default branch failed: %+v", res)
	}

	// Scenario 9: v2 script fallback
	devEvents := mustRuleByLogical(t, pack, "device_events")
	res = routeSQL(t, devEvents, "SELECT * FROM @device_events WHERE device_id = 'abc';", []string{"device_events_0a", "device_events_0b"})
	if !res.Complete || !reflect.DeepEqual(res.Tables, []string{"device_events_0a"}) {
		t.Fatalf("Scenario 9 script fallback failed: %+v", res)
	}
}

func TestV2SwitchDeterministicOrder(t *testing.T) {
	// If 'vip' appears in both the 1st and 2nd case, the 1st case MUST always win deterministically.
	raw := `
tables:
  orders:
    switch: level
    cases:
      vip, svip: ~_fast_{user_id % 4:00}
      vip, normal: ~_slow_{user_id % 2:00}
`
	pack, err := ImportYAML([]byte(raw))
	if err != nil {
		t.Fatalf("ImportYAML failed: %v", err)
	}
	rule := pack.Rules[0]
	for iter := 0; iter < 25; iter++ {
		res, err := ResolveRoute(context.Background(), rule, map[string]string{"level": "vip", "user_id": "3"}, nil)
		if err != nil {
			t.Fatalf("ResolveRoute failed: %v", err)
		}
		if len(res.Tables) != 1 || res.Tables[0] != "orders_fast_03" {
			t.Fatalf("iter %d: switch order not deterministic, got %v", iter, res.Tables)
		}
	}
}

func TestInspectPackAndInferRuleDrafts(t *testing.T) {
	var catalog []string
	for i := 0; i < 128; i++ {
		catalog = append(catalog, fmt.Sprintf("wallet_transactions_%03d", i))
	}
	for _, d := range []string{"20261205", "20261206", "20261207"} {
		catalog = append(catalog, "audit_log_"+d)
		catalog = append(catalog, "biz_detail_log_101_"+d)
		catalog = append(catalog, "biz_log_"+d+"_01", "biz_log_"+d+"_02")
	}
	catalog = append(catalog, "sys_config")

	pack, err := ImportYAML([]byte("tables:\n  wallet_transactions: ~_{user_id % 128:000}\n"))
	if err != nil {
		t.Fatalf("ImportYAML failed: %v", err)
	}
	insp := InspectPack(catalog, pack)
	if insp.MatchedTables != 128 || insp.UnmatchedShardedGroups != 3 {
		t.Fatalf("unexpected PackInspection: %+v", insp)
	}

	cols := map[string][]string{
		"audit_log":      {"id", "actor", "created_at"},
		"biz_detail_log": {"id", "channel_id", "created_at"},
	}
	drafts := InferRuleDrafts(catalog, pack.Rules, cols)
	byName := map[string]RuleDraft{}
	for _, d := range drafts {
		byName[d.LogicalTable] = d
	}

	if d := byName["wallet_transactions"]; !d.AlreadyConfigured || d.Template != "~_{user_id % 128:000}" {
		t.Fatalf("unexpected wallet_transactions draft: %+v", d)
	}
	if d := byName["audit_log"]; d.AlreadyConfigured || d.Template != "~_{created_at:yyyyMMdd}" {
		t.Fatalf("unexpected audit_log draft: %+v", d)
	}
	if d := byName["biz_detail_log"]; d.AlreadyConfigured || d.Template != "~_{channel_id:0}_{created_at:yyyyMMdd}" {
		t.Fatalf("unexpected biz_detail_log draft: %+v", d)
	}
	if d := byName["biz_log"]; d.AlreadyConfigured || d.Template != "~_{created_at:yyyyMMdd}_{*:00}" {
		t.Fatalf("unexpected biz_log draft: %+v", d)
	}
}

func TestV2PerAltFormatAndMixedSchemeFallback(t *testing.T) {
	catalog := []string{
		"biz_batch_log", // bare table should NOT be folded
		"biz_batch_log_901030_20261206",
		"biz_batch_log_901030_20261207",
		"biz_batch_log_901030_20261208",
		"biz_batch_log_901030_20261130",
		"biz_batch_log_100002_2026127",
		"biz_batch_log_100002_2026128",
		"biz_batch_log_100002_2026129",
		"biz_batch_log_107102_26328",
		"biz_batch_log_111111_29944855",
	}

	singleYAML := `
name: test-mixed-scheme-single
tables:
  biz_batch_log: ~_{channel_id}_{batch_id[:8]:yyyyMMdd | batch_id:0 | create_time:yyyyMMdd}
`
	pack, err := ImportYAML([]byte(singleYAML))
	if err != nil {
		t.Fatalf("ImportYAML(singleYAML) failed: %v", err)
	}
	exported, err := ExportYAML(pack)
	if err != nil {
		t.Fatalf("ExportYAML(singleYAML) failed: %v", err)
	}
	roundTrip, err := ImportYAML(exported)
	if err != nil {
		t.Fatalf("ImportYAML(exported) failed: %v\n%s", err, string(exported))
	}
	rule := mustRuleByLogical(t, roundTrip, "biz_batch_log")

	re := regexp.MustCompile(rule.GroupPattern)
	for _, shouldMatch := range catalog[1:] {
		if !re.MatchString(shouldMatch) {
			t.Fatalf("expected GroupPattern %q to match %q", rule.GroupPattern, shouldMatch)
		}
	}
	if re.MatchString("biz_batch_log") {
		t.Fatalf("GroupPattern %q must NOT match bare table", rule.GroupPattern)
	}

	// Daily channel 901030
	res := routeSQL(t, rule, "SELECT * FROM @biz_batch_log WHERE channel_id = '901030' AND batch_id = '20261208091';", catalog)
	if !res.Complete || !reflect.DeepEqual(res.Tables, []string{"biz_batch_log_901030_20261208"}) {
		t.Fatalf("901030 single day failed: %+v", res)
	}
	res = routeSQL(t, rule, "SELECT * FROM @biz_batch_log WHERE channel_id = '901030' AND batch_id BETWEEN '20261206001' AND '20261208120';", catalog)
	want3 := []string{
		"biz_batch_log_901030_20261206",
		"biz_batch_log_901030_20261207",
		"biz_batch_log_901030_20261208",
	}
	if !res.Complete || !reflect.DeepEqual(res.Tables, want3) {
		t.Fatalf("901030 batch_id BETWEEN failed: %+v", res)
	}
	res = routeSQL(t, rule, "SELECT * FROM @biz_batch_log WHERE channel_id = '901030' AND batch_id LIKE '202612%';", catalog)
	if res.Complete || !reflect.DeepEqual(res.Tables, want3) {
		t.Fatalf("901030 batch_id LIKE month failed: %+v", res)
	}
	res = routeSQL(t, rule, "SELECT * FROM @biz_batch_log WHERE channel_id = '901030' AND create_time BETWEEN '2026-12-06' AND '2026-12-08';", catalog)
	if !res.Complete || !reflect.DeepEqual(res.Tables, want3) {
		t.Fatalf("901030 create_time BETWEEN failed: %+v", res)
	}
	res = routeSQL(t, rule, "SELECT * FROM @biz_batch_log WHERE channel_id = '901030' AND create_time = '2020-01-01';", catalog)
	if !res.Complete || len(res.Tables) != 0 || res.Missing != 1 {
		t.Fatalf("901030 nonexistent date must return 0 tables (Complete=true, Missing=1), got %+v", res)
	}

	// Sequence channels: 100002 (7-digit), 107102 (5-digit), 111111 (8-digit non-date)
	res = routeSQL(t, rule, "SELECT * FROM @biz_batch_log WHERE channel_id = '100002' AND batch_id = '2026129';", catalog)
	if !res.Complete || !reflect.DeepEqual(res.Tables, []string{"biz_batch_log_100002_2026129"}) {
		t.Fatalf("100002 single seq failed: %+v", res)
	}
	res = routeSQL(t, rule, "SELECT * FROM @biz_batch_log WHERE channel_id = '100002' AND batch_id BETWEEN '2026127' AND '2026129';", catalog)
	want100002 := []string{
		"biz_batch_log_100002_2026127",
		"biz_batch_log_100002_2026128",
		"biz_batch_log_100002_2026129",
	}
	if !res.Complete || !reflect.DeepEqual(res.Tables, want100002) {
		t.Fatalf("100002 batch_id BETWEEN failed: %+v", res)
	}
	res = routeSQL(t, rule, "SELECT * FROM @biz_batch_log WHERE channel_id = '107102' AND batch_id = '26328';", catalog)
	if !res.Complete || !reflect.DeepEqual(res.Tables, []string{"biz_batch_log_107102_26328"}) {
		t.Fatalf("107102 5-digit seq failed: %+v", res)
	}
	res = routeSQL(t, rule, "SELECT * FROM @biz_batch_log WHERE channel_id = '111111' AND batch_id = '29944855';", catalog)
	if !res.Complete || !reflect.DeepEqual(res.Tables, []string{"biz_batch_log_111111_29944855"}) {
		t.Fatalf("111111 8-digit non-date seq failed: %+v", res)
	}
	res = routeSQL(t, rule, "SELECT * FROM @biz_batch_log WHERE channel_id = '100002' AND create_time BETWEEN '2026-12-01' AND '2026-12-08';", catalog)
	if res.Complete || !reflect.DeepEqual(res.Tables, want100002) {
		t.Fatalf("100002 create_time-only fallback failed: %+v", res)
	}
	res = routeSQL(t, rule, "SELECT * FROM @biz_batch_log WHERE channel_id = '111111' AND create_time = '2026-12-08';", catalog)
	if res.Complete || !reflect.DeepEqual(res.Tables, []string{"biz_batch_log_111111_29944855"}) {
		t.Fatalf("111111 create_time-only fallback failed: %+v", res)
	}

	// Multi-template array equivalence
	multiYAML := `
name: test-mixed-scheme-multi
tables:
  biz_batch_log:
    - ~_{channel_id}_{batch_id[:8] | create_time:yyyyMMdd}
    - ~_{channel_id}_{batch_id:0}
`
	mPack, err := ImportYAML([]byte(multiYAML))
	if err != nil {
		t.Fatalf("ImportYAML(multiYAML) failed: %v", err)
	}
	mRule := mustRuleByLogical(t, mPack, "biz_batch_log")

	res = routeSQL(t, mRule, "SELECT * FROM @biz_batch_log WHERE channel_id = '901030' AND batch_id = '20261208091';", catalog)
	if !res.Complete || res.Missing != 0 || !reflect.DeepEqual(res.Tables, []string{"biz_batch_log_901030_20261208"}) {
		t.Fatalf("multi 901030 single day failed (Missing should be 0): %+v", res)
	}
	res = routeSQL(t, mRule, "SELECT * FROM @biz_batch_log WHERE channel_id = '901030' AND batch_id BETWEEN '20261206001' AND '20261208120';", catalog)
	if !res.Complete || !reflect.DeepEqual(res.Tables, want3) {
		t.Fatalf("multi 901030 batch_id BETWEEN failed: %+v", res)
	}
	res = routeSQL(t, mRule, "SELECT * FROM @biz_batch_log WHERE channel_id = '100002' AND create_time BETWEEN '2026-12-01' AND '2026-12-08';", catalog)
	if res.Complete || !reflect.DeepEqual(res.Tables, want100002) {
		t.Fatalf("multi 100002 create_time-only fallback failed: %+v", res)
	}
	res = routeSQL(t, mRule, "SELECT * FROM @biz_batch_log WHERE channel_id = '901030' AND create_time = '2020-01-01';", catalog)
	if !res.Complete || len(res.Tables) != 0 {
		t.Fatalf("multi 901030 nonexistent date must return 0 tables, got %+v", res)
	}
}
