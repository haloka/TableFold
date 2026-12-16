package executor

import (
	"context"
	"database/sql"
	sqldriver "database/sql/driver"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/haloka/TableFold/internal/driver"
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

func TestParseDorisFragmentPlan(t *testing.T) {
	dorisPlan := `PLAN FRAGMENT 0
  OUTPUT EXPRS:
    r.tenant_id[#0]
    r.domain[#1]
  PARTITION: UNPARTITIONED

  VRESULT SINK
    MYSQL_PROTOCOL

  3:VEXCHANGE
     offset: 0
     limit: 200

PLAN FRAGMENT 1
  DATA SINK: VDataStreamSink (UNPARTITIONED)
  STREAM DATA SINK
    EXCHANGE ID: 04
  PARTITION: HASH_PARTITIONED: r.tenant_id, r.domain

  2:VAGGREGATE (merge finalize)
  |  group by: r.tenant_id[#0], r.domain[#1]
  |  cardinality=1000
  |
  1:VEXCHANGE

PLAN FRAGMENT 2
  DATA SINK: VDataStreamSink (HASH_PARTITIONED)
  PARTITION: RANDOM

  0:VOlapScanNode(r)
     TABLE: agent_daily_report(agent_daily_report)
     PREDICATES: r.time = '2026-12-16' AND r.tenant_id IN ('pai','paj','pal') AND r.domain = 'cd678ijkfg-vw789f.cyou'
     partitions=1/30, tablets=16/16, tabletList=101,102
     cardinality=100000`

	res := &rawExplainResult{
		Columns: []string{"Explain String(Nereids Planner)"},
	}
	for _, line := range strings.Split(dorisPlan, "\n") {
		res.Rows = append(res.Rows, []string{line})
	}

	root, totalMs := ParseMySQLFamilyExplainContext(context.Background(), res, false)
	if totalMs != nil {
		t.Fatalf("expected nil totalMs for estimated Doris plan, got %v", *totalMs)
	}
	if root.Op != "MPP Plan" || len(root.Children) != 3 {
		t.Fatalf("expected 3 fragments under MPP Plan, got %+v", root)
	}

	frag1 := root.Children[1]
	if !strings.Contains(frag1.Detail, "EXCHANGE ID: 04") {
		t.Fatalf("expected EXCHANGE ID: 04 in fragment 1 metadata, got %q", frag1.Detail)
	}
	if len(frag1.Children) != 1 || frag1.Children[0].Op != "2:VAGGREGATE" {
		t.Fatalf("expected 2:VAGGREGATE as sole root op in fragment 1, got %+v", frag1.Children)
	}
	if len(frag1.Children[0].Children) != 1 || frag1.Children[0].Children[0].Op != "1:VEXCHANGE" {
		t.Fatalf("expected pipe-connected 1:VEXCHANGE nested under 2:VAGGREGATE, got %+v", frag1.Children[0].Children)
	}

	frag2 := root.Children[2]
	if len(frag2.Children) != 1 {
		t.Fatalf("expected 1 operator in fragment 2, got %+v", frag2.Children)
	}
	scan := frag2.Children[0]
	if scan.Op != "0:VOlapScanNode" || scan.Relation != "agent_daily_report" || scan.EstRows != 100000 {
		t.Fatalf("unexpected Doris scan node: %+v", scan)
	}
	if scan.TagKind != "" {
		t.Fatalf("expected no full_scan or all_partitions tag when partitions=1/30, got %q (%q)", scan.TagKind, scan.Tag)
	}
	if !strings.Contains(scan.Detail, "partitions=1/30") || !strings.Contains(scan.Detail, "tablets=16/16") {
		t.Fatalf("expected concise partitions/tablets in scan detail, got %q", scan.Detail)
	}

	// Verify same-column pipe-connected VAGGREGATE -> VHASH JOIN -> [|----3:VEXCHANGE, 0:VOlapScanNode].
	joinPlan := `PLAN FRAGMENT 0
  2:VAGGREGATE (update finalize)
  |  group by: a.id
  |
  1:VHASH JOIN
  |  join op: INNER JOIN (BROADCAST)
  |  equal join conjunct: a.id = b.id
  |  cardinality=500
  |----3:VEXCHANGE
  |       offset: 0
  0:VOlapScanNode(a)
     TABLE: tbl_a
     partitions=30/30
     cardinality=20000`
	joinRoot, _ := ParseDorisFragmentPlanContext(context.Background(), joinPlan, false)
	if len(joinRoot.Children) != 1 || joinRoot.Children[0].Op != "2:VAGGREGATE" {
		t.Fatalf("unexpected join root structure: %+v", joinRoot)
	}
	agg := joinRoot.Children[0]
	if len(agg.Children) != 1 || agg.Children[0].Op != "1:VHASH JOIN" {
		t.Fatalf("expected 1:VHASH JOIN under VAGGREGATE, got %+v", agg.Children)
	}
	joinNode := agg.Children[0]
	if len(joinNode.Children) != 2 || joinNode.Children[0].Op != "3:VEXCHANGE" || joinNode.Children[1].Op != "0:VOlapScanNode" {
		t.Fatalf("expected [3:VEXCHANGE, 0:VOlapScanNode] under VHASH JOIN, got %+v", joinNode.Children)
	}
	scanAllPart := joinNode.Children[1]
	if scanAllPart.TagKind != "all_partitions" {
		t.Fatalf("expected all_partitions tag on partitions=30/30, got %+v", scanAllPart)
	}
	diags := buildPlanDiagnostics(context.Background(), &joinRoot, "tbl_a", 1, nil, driver.DialectMySQL)
	var hasAllPartDiag, hasFullScanDiag bool
	for _, d := range diags {
		if d.Code == "all_partitions" {
			hasAllPartDiag = true
		}
		if d.Code == "full_scan" {
			hasFullScanDiag = true
		}
	}
	if !hasAllPartDiag || hasFullScanDiag {
		t.Fatalf("expected all_partitions diagnostic without ALTER TABLE full_scan diagnostic, got %+v", diags)
	}

	// Verify Nereids non-pipe indented format nests siblings under 1:VHASH JOIN.
	indentedPlan := `PLAN FRAGMENT 0
  VAGGREGATE (update finalize)
    1:VHASH JOIN
      VEXCHANGE
      VOlapScanNode(a)
        TABLE: tbl_a`
	indentedRoot, _ := ParseDorisFragmentPlanContext(context.Background(), indentedPlan, false)
	if len(indentedRoot.Children) != 1 || indentedRoot.Children[0].Op != "VAGGREGATE" {
		t.Fatalf("unexpected indented root: %+v", indentedRoot)
	}
	indJoin := indentedRoot.Children[0].Children[0]
	if indJoin.Op != "1:VHASH JOIN" || len(indJoin.Children) != 2 || indJoin.Children[0].Op != "VEXCHANGE" || indJoin.Children[1].Op != "VOlapScanNode" {
		t.Fatalf("expected [VEXCHANGE, VOlapScanNode] under indented 1:VHASH JOIN, got %+v", indJoin)
	}
}

func TestParseDurationMs_RejectsMemoryUnits(t *testing.T) {
	if ms, ok := parseDurationMs("10MB"); ok {
		t.Fatalf("expected 10MB not to parse as duration, got %v", ms)
	}
	if ms, ok := parseDurationMs("1,200.5ms"); !ok || ms != 1200.5 {
		t.Fatalf("expected 1200.5ms, got (%v, %v)", ms, ok)
	}
	if ms, ok := parseDurationMs("1s234ms"); !ok || ms != 1234 {
		t.Fatalf("expected 1234ms, got (%v, %v)", ms, ok)
	}
	if ms, ok := parseDurationMs("500µs"); !ok || ms != 0.5 {
		t.Fatalf("expected 0.5ms, got (%v, %v)", ms, ok)
	}
}

func TestParseBoxTreePlan_StarRocksAnalyze(t *testing.T) {
	srAnalyze := `Summary
  QueryId: q-123
  Total: 15.2ms
Fragment 0
  └──RESULT_SINK
     └──EXCHANGE
        │  Estimates: [row: 100, cpu: 0.00]
        │  TotalTime: 6.7ms
        │  OutputRows: 5000
        └──OLAP_SCAN
              Table: orders
              Predicates: [status = 'PAID']
              Estimates: [row: 100, cpu: 10.0]
              OperatorTotalTime: 8.5ms
              PullRowNum: 5000`

	root, totalMs := ParseBoxTreePlanContext(context.Background(), srAnalyze, true)
	if totalMs == nil || *totalMs != 15.2 {
		t.Fatalf("expected totalMs=15.2, got %v", totalMs)
	}
	if len(root.Children) != 1 || root.Children[0].Op != "RESULT_SINK" {
		t.Fatalf("unexpected StarRocks tree root: %+v", root)
	}
	exch := root.Children[0].Children[0]
	if exch.Op != "EXCHANGE" || exch.SelfMs == nil || *exch.SelfMs != 6.7 {
		t.Fatalf("unexpected EXCHANGE node: %+v", exch)
	}
	scan := exch.Children[0]
	if scan.Op != "OLAP_SCAN" || scan.Relation != "orders" || scan.EstRows != 100 {
		t.Fatalf("unexpected OLAP_SCAN node: %+v", scan)
	}
	if scan.Rows == nil || *scan.Rows != 5000 || scan.Misestimate != 50 {
		t.Fatalf("expected Rows=5000 and Misestimate=50, got %+v", scan)
	}
	if scan.SelfMs == nil || *scan.SelfMs != 8.5 {
		t.Fatalf("expected SelfMs=8.5, got %v", scan.SelfMs)
	}
}

func TestParseMySQLTabularPlan(t *testing.T) {
	mysql57 := &rawExplainResult{
		Columns: []string{"id", "select_type", "table", "partitions", "type", "possible_keys", "key", "key_len", "ref", "rows", "filtered", "Extra"},
		Rows: [][]string{
			{"1", "SIMPLE", "orders", "", "ALL", "", "", "", "", "45000", "10.00", "Using where; Using filesort"},
			{"1", "SIMPLE", "users", "", "eq_ref", "PRIMARY", "PRIMARY", "8", "orders.user_id", "1", "100.00", ""},
		},
	}
	root, totalMs := ParseMySQLFamilyExplainContext(context.Background(), mysql57, false)
	if totalMs != nil || len(root.Children) != 2 {
		t.Fatalf("unexpected MySQL 5.7 tabular result: totalMs=%v root=%+v", totalMs, root)
	}
	first := root.Children[0]
	if first.TagKind != "full_scan" || first.EstRows != 45000 || first.Relation != "orders" {
		t.Fatalf("unexpected ALL scan step: %+v", first)
	}

	mariaAnalyze := &rawExplainResult{
		Columns: []string{"id", "select_type", "table", "type", "possible_keys", "key", "key_len", "ref", "rows", "r_rows", "r_loops", "r_total_time_ms", "Extra"},
		Rows: [][]string{
			{"1", "SIMPLE", "items", "ref", "idx_grp", "idx_grp", "32", "const", "10", "50", "2", "3.45", "Using where"},
		},
	}
	mRoot, mTotal := ParseMySQLFamilyExplainContext(context.Background(), mariaAnalyze, true)
	if mTotal == nil || *mTotal != 3.45 || len(mRoot.Children) != 1 {
		t.Fatalf("unexpected MariaDB analyze result: totalMs=%v root=%+v", mTotal, mRoot)
	}
	step := mRoot.Children[0]
	if step.Rows == nil || *step.Rows != 100 || step.SelfMs == nil || *step.SelfMs != 3.45 {
		t.Fatalf("expected r_rows*r_loops=100 and SelfMs=3.45, got %+v", step)
	}
}

func TestParseTiDBTabularPlan(t *testing.T) {
	tidb := &rawExplainResult{
		Columns: []string{"id", "estRows", "actRows", "task", "access object", "execution info", "operator info"},
		Rows: [][]string{
			{"Projection_4", "100.00", "80", "root", "", "time:6.5ms, loops:1", "test.t.id"},
			{"└─TableReader_7", "100.00", "80", "root", "", "time:5.8ms, loops:1", "data:Selection_6"},
			{"  └─Selection_6", "100.00", "80", "cop[tikv]", "", "time:4.2ms, loops:2", "eq(test.t.status, 1)"},
			{"    └─TableFullScan_5", "10000.00", "10000", "cop[tikv]", "table:t", "time:3.0ms, loops:2", "keep order:false"},
		},
	}
	root, totalMs := ParseMySQLFamilyExplainContext(context.Background(), tidb, true)
	if totalMs == nil || *totalMs != 6.5 {
		t.Fatalf("expected TiDB totalMs=6.5, got %v", totalMs)
	}
	if root.Op != "Projection_4" || len(root.Children) != 1 {
		t.Fatalf("unexpected TiDB root: %+v", root)
	}
	scan := root.Children[0].Children[0].Children[0]
	if scan.Op != "TableFullScan_5" || scan.TagKind != "full_scan" || scan.EstRows != 10000 {
		t.Fatalf("unexpected TiDB TableFullScan node: %+v", scan)
	}
	if scan.SelfMs == nil || *scan.SelfMs != 3.0 {
		t.Fatalf("expected TiDB TableFullScan SelfMs=3.0, got %v", scan.SelfMs)
	}
}

type fakeQueryResp struct {
	cols []string
	rows [][]sqldriver.Value
	err  error
}

type fakeExplainEngine struct {
	mu      sync.Mutex
	queries []string
	handler func(q string) fakeQueryResp
}

var (
	fakeExplainRegMu sync.Mutex
	fakeExplainMap   = map[string]*fakeExplainEngine{}
	fakeExplainSeq   int
)

func init() {
	sql.Register("tf_fake_explain", &fakeSQLDriver{})
}

type fakeSQLDriver struct{}

func (d *fakeSQLDriver) Open(name string) (sqldriver.Conn, error) {
	fakeExplainRegMu.Lock()
	eng := fakeExplainMap[name]
	fakeExplainRegMu.Unlock()
	if eng == nil {
		return nil, errors.New("unknown fake explain instance")
	}
	return &fakeSQLConn{eng: eng}, nil
}

type fakeSQLConn struct {
	eng *fakeExplainEngine
}

func (c *fakeSQLConn) Prepare(string) (sqldriver.Stmt, error) { return nil, errors.New("not impl") }
func (c *fakeSQLConn) Close() error                         { return nil }
func (c *fakeSQLConn) Begin() (sqldriver.Tx, error)         { return nil, errors.New("not impl") }

func (c *fakeSQLConn) ExecContext(_ context.Context, query string, _ []sqldriver.NamedValue) (sqldriver.Result, error) {
	c.eng.mu.Lock()
	c.eng.queries = append(c.eng.queries, query)
	resp := c.eng.handler(query)
	c.eng.mu.Unlock()
	if resp.err != nil {
		return nil, resp.err
	}
	return sqldriver.RowsAffected(0), nil
}

func (c *fakeSQLConn) QueryContext(_ context.Context, query string, _ []sqldriver.NamedValue) (sqldriver.Rows, error) {
	c.eng.mu.Lock()
	c.eng.queries = append(c.eng.queries, query)
	resp := c.eng.handler(query)
	c.eng.mu.Unlock()
	if resp.err != nil {
		return nil, resp.err
	}
	return &fakeSQLRows{cols: resp.cols, rows: resp.rows}, nil
}

type fakeSQLRows struct {
	cols []string
	rows [][]sqldriver.Value
	idx  int
}

func (r *fakeSQLRows) Columns() []string { return r.cols }
func (r *fakeSQLRows) Close() error      { return nil }
func (r *fakeSQLRows) Next(dest []sqldriver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

type fakeMySQLDriver struct {
	driver.DBDriver
	dialect driver.Dialect
	db      *sql.DB
}

func (d *fakeMySQLDriver) Dialect() driver.Dialect {
	if d.dialect != "" {
		return d.dialect
	}
	return driver.DialectMySQL
}
func (d *fakeMySQLDriver) AcquireConn(ctx context.Context, _ string) (*sql.Conn, int64, error) {
	c, err := d.db.Conn(ctx)
	return c, 1, err
}

func openFakeExplainDriver(t *testing.T, handler func(q string) fakeQueryResp) (*fakeMySQLDriver, *fakeExplainEngine) {
	t.Helper()
	fakeExplainRegMu.Lock()
	fakeExplainSeq++
	key := fmt.Sprintf("inst-%d", fakeExplainSeq)
	eng := &fakeExplainEngine{handler: handler}
	fakeExplainMap[key] = eng
	fakeExplainRegMu.Unlock()

	db, err := sql.Open("tf_fake_explain", key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = db.Close()
		fakeExplainRegMu.Lock()
		delete(fakeExplainMap, key)
		fakeExplainRegMu.Unlock()
	})
	return &fakeMySQLDriver{dialect: driver.DialectMySQL, db: db}, eng
}

func TestExplainStatement_MySQLFamilyFallback(t *testing.T) {
	dorisRows := [][]sqldriver.Value{
		{"PLAN FRAGMENT 0"},
		{"  VRESULT SINK"},
		{"  0:VOlapScanNode(r)"},
		{"     TABLE: agent_daily_report"},
		{"     partitions=1/30, tablets=8/8"},
		{"     cardinality=120"},
	}

	t.Run("Doris estimate fallback", func(t *testing.T) {
		drv, eng := openFakeExplainDriver(t, func(q string) fakeQueryResp {
			if strings.HasPrefix(q, "EXPLAIN FORMAT=TREE ") {
				return fakeQueryResp{err: errors.New("Error 1105 (HY000): errCode = 2, detailMessage = mismatched input '=' expecting {<EOF>, ';'}(line 1, pos 14)")}
			}
			return fakeQueryResp{
				cols: []string{"Explain String(Nereids Planner)"},
				rows: dorisRows,
			}
		})
		res, err := ExplainStatement(context.Background(), drv, "cgpro_db", "Stmt 1", "SELECT DISTINCT r.tenant_id FROM agent_daily_report r;", "agent_daily_report", 1, nil, "estimate")
		if err != nil {
			t.Fatalf("expected Doris fallback to succeed, got %v", err)
		}
		if res.Mode != "estimate" || res.RawText == "" || !strings.Contains(res.RawText, "0:VOlapScanNode(r)") {
			t.Fatalf("unexpected PlanResult: %+v", res)
		}
		if res.Root.Op != "PLAN FRAGMENT 0" || len(res.Root.Children) != 1 || res.Root.Children[0].Relation != "agent_daily_report" {
			t.Fatalf("unexpected parsed Doris root: %+v", res.Root)
		}
		if len(eng.queries) != 2 || !strings.HasPrefix(eng.queries[1], "EXPLAIN SELECT") {
			t.Fatalf("expected fallback to plain EXPLAIN, queries=%v", eng.queries)
		}
	})

	t.Run("Doris analyze fallback to estimate", func(t *testing.T) {
		drv, _ := openFakeExplainDriver(t, func(q string) fakeQueryResp {
			if q == "START TRANSACTION READ ONLY" {
				return fakeQueryResp{err: errors.New("Error 1105 (HY000): errCode = 2, detailMessage = not support")}
			}
			if strings.HasPrefix(q, "EXPLAIN ANALYZE ") {
				return fakeQueryResp{err: errors.New("Error 1105 (HY000): errCode = 2, detailMessage = mismatched input 'ANALYZE'")}
			}
			return fakeQueryResp{
				cols: []string{"Explain String(Nereids Planner)"},
				rows: dorisRows,
			}
		})
		res, err := ExplainStatement(context.Background(), drv, "cgpro_db", "Stmt 1", "SELECT 1 FROM agent_daily_report", "agent_daily_report", 1, nil, "analyze")
		if err != nil {
			t.Fatalf("expected Doris analyze fallback to succeed, got %v", err)
		}
		if res.Mode != "estimate" || res.RawText == "" {
			t.Fatalf("expected Mode=estimate and non-empty RawText, got %+v", res)
		}
		if len(res.Diagnostics) == 0 || res.Diagnostics[0].Code != "analyze_fallback" {
			t.Fatalf("expected analyze_fallback diagnostic, got %+v", res.Diagnostics)
		}
	})

	t.Run("User SQL syntax error surfaces real error", func(t *testing.T) {
		drv, _ := openFakeExplainDriver(t, func(q string) fakeQueryResp {
			if strings.HasPrefix(q, "EXPLAIN FORMAT=TREE ") {
				return fakeQueryResp{err: errors.New("Error 1105 (HY000): errCode = 2, detailMessage = mismatched input '=' expecting {<EOF>, ';'}(line 1, pos 14)")}
			}
			return fakeQueryResp{err: errors.New("Error 1105 (HY000): errCode = 2, detailMessage = mismatched input 'FROM' expecting {<EOF>, ';'}")}
		})
		_, err := ExplainStatement(context.Background(), drv, "cgpro_db", "Stmt 1", "SELECT FROM bad", "bad", 1, nil, "estimate")
		if err == nil || !strings.Contains(err.Error(), "FROM") || strings.Contains(err.Error(), "'='") {
			t.Fatalf("expected real SQL syntax error mentioning 'FROM', got %v", err)
		}
	})

	t.Run("Non-syntax error does not trigger fallback", func(t *testing.T) {
		drv, eng := openFakeExplainDriver(t, func(q string) fakeQueryResp {
			return fakeQueryResp{err: errors.New("Error 1146 (42S02): Table 'db.missing' doesn't exist")}
		})
		_, err := ExplainStatement(context.Background(), drv, "db", "Stmt 1", "SELECT * FROM missing", "missing", 1, nil, "estimate")
		if err == nil || !strings.Contains(err.Error(), "1146") {
			t.Fatalf("expected original 1146 error, got %v", err)
		}
		if len(eng.queries) != 1 {
			t.Fatalf("expected only 1 query (no fallback), got %v", eng.queries)
		}
	})

	t.Run("MySQL 5.7 tabular fallback with NULL columns", func(t *testing.T) {
		drv, _ := openFakeExplainDriver(t, func(q string) fakeQueryResp {
			if strings.HasPrefix(q, "EXPLAIN FORMAT=TREE ") {
				return fakeQueryResp{err: errors.New("Error 1064 (42000): Unknown EXPLAIN format name: TREE")}
			}
			return fakeQueryResp{
				cols: []string{"id", "select_type", "table", "partitions", "type", "possible_keys", "key", "key_len", "ref", "rows", "filtered", "Extra"},
				rows: [][]sqldriver.Value{
					{int64(1), "SIMPLE", "orders", nil, "ALL", nil, nil, nil, nil, int64(25000), "10.00", "Using where"},
				},
			}
		})
		res, err := ExplainStatement(context.Background(), drv, "app", "Stmt 1", "SELECT * FROM orders WHERE status = 1", "orders", 1, nil, "estimate")
		if err != nil {
			t.Fatalf("expected MySQL 5.7 tabular fallback to succeed, got %v", err)
		}
		if len(res.Root.Children) != 1 || res.Root.Children[0].TagKind != "full_scan" || res.Root.Children[0].EstRows != 25000 {
			t.Fatalf("unexpected MySQL 5.7 parsed plan: %+v", res.Root)
		}
		if !strings.Contains(res.RawText, "orders") {
			t.Fatalf("expected RawText to include tabular output, got %q", res.RawText)
		}
	})

	t.Run("Doris runtime Error 1105 does not mask OOM during analyze", func(t *testing.T) {
		drv, eng := openFakeExplainDriver(t, func(q string) fakeQueryResp {
			if q == "START TRANSACTION READ ONLY" {
				return fakeQueryResp{err: errors.New("Error 1105 (HY000): errCode = 2, detailMessage = not support")}
			}
			return fakeQueryResp{err: errors.New("Error 1105 (HY000): errCode = 2, detailMessage = Memory limit exceeded")}
		})
		_, err := ExplainStatement(context.Background(), drv, "cgpro_db", "Stmt 1", "SELECT 1 FROM agent_daily_report", "agent_daily_report", 1, nil, "analyze")
		if err == nil || !strings.Contains(err.Error(), "Memory limit exceeded") {
			t.Fatalf("expected Memory limit exceeded error directly, got %v", err)
		}
		for _, q := range eng.queries {
			if strings.HasPrefix(q, "EXPLAIN SELECT") {
				t.Fatalf("did not expect fallback to plain EXPLAIN on runtime OOM, queries=%v", eng.queries)
			}
		}
	})

	t.Run("MariaDB estimate skips FORMAT=TREE and analyze falls back to ANALYZE", func(t *testing.T) {
		drv, eng := openFakeExplainDriver(t, func(q string) fakeQueryResp {
			if strings.HasPrefix(q, "EXPLAIN ANALYZE ") {
				return fakeQueryResp{err: errors.New("Error 1064 (42000): You have an error in your SQL syntax near 'ANALYZE'")}
			}
			if strings.HasPrefix(q, "ANALYZE ") {
				return fakeQueryResp{
					cols: []string{"id", "select_type", "table", "type", "possible_keys", "key", "key_len", "ref", "rows", "r_rows", "r_loops", "r_total_time_ms", "Extra"},
					rows: [][]sqldriver.Value{
						{int64(1), "SIMPLE", "items", "ref", "idx_grp", "idx_grp", "32", "const", int64(10), "25", "1", "1.25", "Using where"},
					},
				}
			}
			return fakeQueryResp{
				cols: []string{"id", "select_type", "table", "type", "possible_keys", "key", "key_len", "ref", "rows", "Extra"},
				rows: [][]sqldriver.Value{
					{int64(1), "SIMPLE", "items", "ref", "idx_grp", "idx_grp", "32", "const", int64(10), "Using where"},
				},
			}
		})
		drv.dialect = driver.DialectMariaDB

		estRes, err := ExplainStatement(context.Background(), drv, "app", "Stmt 1", "SELECT * FROM items", "items", 1, nil, "estimate")
		if err != nil {
			t.Fatalf("MariaDB estimate failed: %v", err)
		}
		if estRes.Mode != "estimate" || len(eng.queries) != 1 || !strings.HasPrefix(eng.queries[0], "EXPLAIN SELECT") {
			t.Fatalf("expected MariaDB estimate to run EXPLAIN directly, queries=%v", eng.queries)
		}

		anaRes, err := ExplainStatement(context.Background(), drv, "app", "Stmt 1", "SELECT * FROM items", "items", 1, nil, "analyze")
		if err != nil {
			t.Fatalf("MariaDB analyze failed: %v", err)
		}
		if anaRes.Mode != "analyze" || anaRes.TotalMs == nil || *anaRes.TotalMs != 1.25 {
			t.Fatalf("expected MariaDB analyze fallback to ANALYZE stmt with totalMs=1.25, got %+v", anaRes)
		}
	})
}
