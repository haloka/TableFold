package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/i18n"
)

// PlanNode mirrors frontend types.ts PlanNode.
type PlanNode struct {
	Op                  string     `json:"op"`
	Detail              string     `json:"detail"`
	SelfMs              *float64   `json:"selfMs"`
	Rows                *int64     `json:"rows"`
	EstRows             int64      `json:"estRows"`
	Tag                 string     `json:"tag,omitempty"`
	TagKind             string     `json:"tagKind,omitempty"`
	Hot                 bool       `json:"hot,omitempty"`
	Misestimate         int        `json:"misestimate,omitempty"`
	SharedHitBlocks     *int64     `json:"sharedHitBlocks,omitempty"`
	SharedReadBlocks    *int64     `json:"sharedReadBlocks,omitempty"`
	SharedDirtiedBlocks *int64     `json:"sharedDirtiedBlocks,omitempty"`
	SharedWrittenBlocks *int64     `json:"sharedWrittenBlocks,omitempty"`
	TempReadBlocks      *int64     `json:"tempReadBlocks,omitempty"`
	TempWrittenBlocks   *int64     `json:"tempWrittenBlocks,omitempty"`
	HeapFetches         *int64     `json:"heapFetches,omitempty"`
	SortMethod          string     `json:"sortMethod,omitempty"`
	SortSpaceKB         *int64     `json:"sortSpaceKb,omitempty"`
	SortSpaceType       string     `json:"sortSpaceType,omitempty"`
	WorkersPlanned      int        `json:"workersPlanned,omitempty"`
	WorkersLaunched     int        `json:"workersLaunched,omitempty"`
	Relation            string     `json:"relation,omitempty"`
	Children            []PlanNode `json:"children,omitempty"`
}

// PlanDiagnostic mirrors frontend types.ts PlanDiagnostic.
type PlanDiagnostic struct {
	Level        string   `json:"level"` // "warn" | "info"
	Code         string   `json:"code,omitempty"`
	Title        string   `json:"title"`
	Detail       string   `json:"detail"`
	SQL          string   `json:"sql,omitempty"`
	FanoutTables []string `json:"fanoutTables,omitempty"`
}

// PlanResult mirrors frontend types.ts PlanResult.
type PlanResult struct {
	StmtLabel   string           `json:"stmtLabel"`
	StmtText    string           `json:"stmtText"`
	Mode        string           `json:"mode"` // "estimate" | "analyze"
	Shard       string           `json:"shard"`
	ShardMs     *float64         `json:"shardMs"`
	TotalMs     *float64         `json:"totalMs"`
	Fanout      int              `json:"fanout"`
	Root        PlanNode         `json:"root"`
	Diagnostics []PlanDiagnostic `json:"diagnostics"`
	RawText     string           `json:"rawText,omitempty"`
}

// ExplainStatement runs EXPLAIN / EXPLAIN ANALYZE safely on drv against representative shard.
func ExplainStatement(ctx context.Context, drv driver.DBDriver, schema, stmtLabel, stmtText, shard string, fanout int, fanoutTables []string, mode string) (*PlanResult, error) {
	if mode != "analyze" {
		mode = "estimate"
	}
	cleanSQL := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(stmtText), ";"))
	meta := AnalyzeStatementWithDialect(cleanSQL, drv.Dialect())
	if mode == "analyze" && meta.Kind != KindQuery {
		return nil, fmt.Errorf("%w: %s", ErrGuardRejected, i18n.T(ctx, "explain.analyze_readonly_only"))
	}

	conn, _, err := drv.AcquireConn(ctx, schema)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	var root PlanNode
	var totalMs *float64
	var rawText string
	effectiveMode := mode
	analyzeFallback := false

	if drv.Dialect() == driver.DialectSQLite {
		if mode == "analyze" {
			return nil, fmt.Errorf("%s", i18n.T(ctx, "explain.sqlite_no_analyze"))
		}
		eqpRows, err := conn.QueryContext(ctx, "EXPLAIN QUERY PLAN "+cleanSQL)
		if err != nil {
			return nil, err
		}
		defer eqpRows.Close()
		var eqp []sqliteEQPRow
		var rawLines []string
		for eqpRows.Next() {
			var r sqliteEQPRow
			if err := eqpRows.Scan(&r.ID, &r.Parent, &r.NotUsed, &r.Detail); err != nil {
				return nil, err
			}
			eqp = append(eqp, r)
			rawLines = append(rawLines, fmt.Sprintf("%d|%d|%d|%s", r.ID, r.Parent, r.NotUsed, r.Detail))
		}
		if err := eqpRows.Err(); err != nil {
			return nil, err
		}
		rawText = strings.Join(rawLines, "\n")
		root = buildSQLitePlanTree(ctx, eqp)
	} else if drv.Dialect() == driver.DialectPostgres {
		var explainSQL string
		if mode == "analyze" {
			// Wrap PG EXPLAIN ANALYZE in READ ONLY transaction and ROLLBACK so nothing can mutate state.
			if _, err := conn.ExecContext(ctx, "BEGIN READ ONLY"); err != nil {
				return nil, fmt.Errorf("begin read only for explain analyze: %w", err)
			}
			defer func() {
				_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
			}()
			explainSQL = "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) " + cleanSQL
		} else {
			explainSQL = "EXPLAIN (FORMAT JSON) " + cleanSQL
		}

		var rawJSON string
		if err := conn.QueryRowContext(ctx, explainSQL).Scan(&rawJSON); err != nil {
			return nil, err
		}
		rawText = rawJSON
		var errParse error
		root, totalMs, errParse = ParsePostgresJSONPlanContext(ctx, rawJSON, mode == "analyze")
		if errParse != nil {
			return nil, errParse
		}
	} else {
		var errExplain error
		root, totalMs, rawText, effectiveMode, analyzeFallback, errExplain = explainMySQLFamily(ctx, conn, drv.Dialect(), cleanSQL, mode)
		if errExplain != nil {
			return nil, errExplain
		}
	}

	markHotNode(&root)
	diags := buildPlanDiagnostics(ctx, &root, shard, fanout, fanoutTables, drv.Dialect())
	if analyzeFallback {
		fbDiag := PlanDiagnostic{
			Level:  "info",
			Code:   "analyze_fallback",
			Title:  i18n.T(ctx, "explain.diag_analyze_fallback_title"),
			Detail: i18n.T(ctx, "explain.diag_analyze_fallback_detail"),
		}
		if len(diags) == 1 && diags[0].Code == "ok" {
			diags = []PlanDiagnostic{fbDiag}
		} else {
			diags = append([]PlanDiagnostic{fbDiag}, diags...)
		}
	}

	return &PlanResult{
		StmtLabel:   stmtLabel,
		StmtText:    stmtText,
		Mode:        effectiveMode,
		Shard:       shard,
		ShardMs:     totalMs,
		TotalMs:     totalMs,
		Fanout:      max(fanout, 1),
		Root:        root,
		Diagnostics: diags,
		RawText:     rawText,
	}, nil
}

// ---------- MySQL FORMAT=TREE / ANALYZE Parser ----------

var (
	reMySQLCost   = regexp.MustCompile(`cost=([0-9.]+)(?:\.\.([0-9.]+))?\s+rows=([0-9.eE+]+)`)
	reMySQLActual = regexp.MustCompile(`actual time=([0-9.]+)\.\.([0-9.]+)\s+rows=([0-9]+)\s+loops=([0-9]+)`)
)

// ParseMySQLTreePlan parses MySQL 8 EXPLAIN FORMAT=TREE or EXPLAIN ANALYZE text into a PlanNode tree (English locale).
func ParseMySQLTreePlan(treeText string, analyze bool) (PlanNode, *float64) {
	return ParseMySQLTreePlanContext(context.Background(), treeText, analyze)
}

// ParseMySQLTreePlanContext parses MySQL 8 EXPLAIN FORMAT=TREE or EXPLAIN ANALYZE text using ctx locale.
func ParseMySQLTreePlanContext(ctx context.Context, treeText string, analyze bool) (PlanNode, *float64) {
	lines := strings.Split(strings.TrimSpace(treeText), "\n")
	type stackItem struct {
		indent int
		node   *PlanNode
	}

	var root *PlanNode
	var stack []stackItem

	for _, rawLine := range lines {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" {
			continue
		}
		arrowIdx := strings.Index(rawLine, "-> ")
		indent := 0
		body := trimmed
		if arrowIdx >= 0 {
			indent = arrowIdx
			body = strings.TrimSpace(rawLine[arrowIdx+3:])
		}

		node := parseMySQLNodeLine(ctx, body, analyze)
		for len(stack) > 0 && stack[len(stack)-1].indent >= indent {
			stack = stack[:len(stack)-1]
		}
		if len(stack) == 0 {
			root = node
		} else {
			parent := stack[len(stack)-1].node
			parent.Children = append(parent.Children, *node)
			node = &parent.Children[len(parent.Children)-1]
		}
		stack = append(stack, stackItem{indent: indent, node: node})
	}

	if root == nil {
		return PlanNode{Op: "Plan", Detail: strings.TrimSpace(treeText)}, nil
	}

	// Compute selfMs by subtracting children inclusive times from parent inclusive time.
	var totalMs *float64
	if analyze && root.SelfMs != nil {
		v := round2(*root.SelfMs)
		totalMs = &v
		convertInclusiveToSelf(root)
	}
	return *root, totalMs
}

func parseMySQLNodeLine(ctx context.Context, body string, analyze bool) *PlanNode {
	node := &PlanNode{}

	// Split description before first cost/actual parenthesis.
	desc := body
	if idx := strings.Index(body, "  ("); idx > 0 {
		desc = strings.TrimSpace(body[:idx])
	}
	// Separate Op and Detail on " on " or ": "
	if op, det, ok := strings.Cut(desc, ": "); ok {
		node.Op = strings.TrimSpace(op)
		node.Detail = strings.TrimSpace(det)
	} else if op, det, ok := strings.Cut(desc, " on "); ok {
		node.Op = strings.TrimSpace(op)
		node.Detail = strings.TrimSpace(det)
	} else {
		node.Op = desc
	}

	lowerOp := strings.ToLower(node.Op)
	if strings.Contains(lowerOp, "table scan") {
		node.Tag = i18n.T(ctx, "explain.tag_full_scan")
		node.TagKind = "full_scan"
	} else if strings.Contains(lowerOp, "sort") {
		node.Tag = "filesort"
		node.TagKind = "filesort"
	}

	if m := reMySQLCost.FindStringSubmatch(body); len(m) >= 4 {
		if f, err := strconv.ParseFloat(m[3], 64); err == nil {
			node.EstRows = int64(math.Round(f))
		}
	}
	if analyze {
		if m := reMySQLActual.FindStringSubmatch(body); len(m) >= 5 {
			endMs, _ := strconv.ParseFloat(m[2], 64)
			rows, _ := strconv.ParseInt(m[3], 10, 64)
			loops, _ := strconv.ParseInt(m[4], 10, 64)
			if loops < 1 {
				loops = 1
			}
			incl := round2(endMs * float64(loops))
			totalRows := rows * loops
			node.SelfMs = &incl
			node.Rows = &totalRows
			if node.EstRows > 0 && totalRows > 0 {
				ratio := float64(totalRows) / float64(node.EstRows)
				if ratio < 1 {
					ratio = 1 / ratio
				}
				if ratio >= 4 {
					node.Misestimate = int(math.Round(ratio))
				}
			}
		}
	}
	return node
}

func convertInclusiveToSelf(n *PlanNode) float64 {
	incl := 0.0
	if n.SelfMs != nil {
		incl = *n.SelfMs
	}
	childSum := 0.0
	for i := range n.Children {
		childSum += convertInclusiveToSelf(&n.Children[i])
	}
	if n.SelfMs != nil {
		self := round2(math.Max(0, incl-childSum))
		n.SelfMs = &self
	}
	return incl
}

// ---------- PostgreSQL FORMAT JSON Parser ----------

type pgPlanEnvelope struct {
	Plan          pgPlanNode `json:"Plan"`
	ExecutionTime *float64   `json:"Execution Time"`
}

type pgPlanNode struct {
	NodeType            string       `json:"Node Type"`
	RelationName        string       `json:"Relation Name"`
	Schema              string       `json:"Schema"`
	IndexName           string       `json:"Index Name"`
	Filter              string       `json:"Filter"`
	IndexCond           string       `json:"Index Cond"`
	PlanRows            float64      `json:"Plan Rows"`
	ActualRows          *float64     `json:"Actual Rows"`
	ActualLoops         *float64     `json:"Actual Loops"`
	ActualTotalMs       *float64     `json:"Actual Total Time"`
	SortKey             []string     `json:"Sort Key"`
	SharedHitBlocks     *int64       `json:"Shared Hit Blocks"`
	SharedReadBlocks    *int64       `json:"Shared Read Blocks"`
	SharedDirtiedBlocks *int64       `json:"Shared Dirtied Blocks"`
	SharedWrittenBlocks *int64       `json:"Shared Written Blocks"`
	TempReadBlocks      *int64       `json:"Temp Read Blocks"`
	TempWrittenBlocks   *int64       `json:"Temp Written Blocks"`
	HeapFetches         *int64       `json:"Heap Fetches"`
	SortMethod          string       `json:"Sort Method"`
	SortSpaceUsed       *int64       `json:"Sort Space Used"`
	SortSpaceType       string       `json:"Sort Space Type"`
	WorkersPlanned      int          `json:"Workers Planned"`
	WorkersLaunched     int          `json:"Workers Launched"`
	Plans               []pgPlanNode `json:"Plans"`
}

// ParsePostgresJSONPlan parses PostgreSQL EXPLAIN (FORMAT JSON) output into a PlanNode tree (English locale).
func ParsePostgresJSONPlan(rawJSON string, analyze bool) (PlanNode, *float64, error) {
	return ParsePostgresJSONPlanContext(context.Background(), rawJSON, analyze)
}

// ParsePostgresJSONPlanContext parses PostgreSQL EXPLAIN (FORMAT JSON) output using ctx locale.
func ParsePostgresJSONPlanContext(ctx context.Context, rawJSON string, analyze bool) (PlanNode, *float64, error) {
	var env []pgPlanEnvelope
	if err := json.Unmarshal([]byte(rawJSON), &env); err != nil {
		return PlanNode{}, nil, fmt.Errorf("parse postgres explain json: %w", err)
	}
	if len(env) == 0 {
		return PlanNode{}, nil, fmt.Errorf("empty postgres explain output")
	}
	root := convertPGNode(ctx, env[0].Plan, analyze)
	var totalMs *float64
	if analyze {
		if env[0].ExecutionTime != nil {
			v := round2(*env[0].ExecutionTime)
			totalMs = &v
		} else if root.SelfMs != nil {
			v := round2(*root.SelfMs)
			totalMs = &v
		}
		convertInclusiveToSelf(&root)
		convertInclusiveBuffersToSelf(&root)
	}
	return root, totalMs, nil
}

func cloneInt64Ptr(v *int64) *int64 {
	if v == nil {
		return nil
	}
	c := *v
	return &c
}

func convertInclusiveBuffersToSelf(n *PlanNode) (hit, read, dirtied, written, tempRead, tempWritten int64) {
	if n.SharedHitBlocks != nil {
		hit = *n.SharedHitBlocks
	}
	if n.SharedReadBlocks != nil {
		read = *n.SharedReadBlocks
	}
	if n.SharedDirtiedBlocks != nil {
		dirtied = *n.SharedDirtiedBlocks
	}
	if n.SharedWrittenBlocks != nil {
		written = *n.SharedWrittenBlocks
	}
	if n.TempReadBlocks != nil {
		tempRead = *n.TempReadBlocks
	}
	if n.TempWrittenBlocks != nil {
		tempWritten = *n.TempWrittenBlocks
	}

	var chHit, chRead, chDirtied, chWritten, chTempRead, chTempWritten int64
	for i := range n.Children {
		h, r, d, w, tr, tw := convertInclusiveBuffersToSelf(&n.Children[i])
		chHit += h
		chRead += r
		chDirtied += d
		chWritten += w
		chTempRead += tr
		chTempWritten += tw
	}

	if n.SharedHitBlocks != nil {
		v := max(int64(0), hit-chHit)
		n.SharedHitBlocks = &v
	}
	if n.SharedReadBlocks != nil {
		v := max(int64(0), read-chRead)
		n.SharedReadBlocks = &v
	}
	if n.SharedDirtiedBlocks != nil {
		v := max(int64(0), dirtied-chDirtied)
		n.SharedDirtiedBlocks = &v
	}
	if n.SharedWrittenBlocks != nil {
		v := max(int64(0), written-chWritten)
		n.SharedWrittenBlocks = &v
	}
	if n.TempReadBlocks != nil {
		v := max(int64(0), tempRead-chTempRead)
		n.TempReadBlocks = &v
	}
	if n.TempWrittenBlocks != nil {
		v := max(int64(0), tempWritten-chTempWritten)
		n.TempWrittenBlocks = &v
	}
	return hit, read, dirtied, written, tempRead, tempWritten
}

func convertPGNode(ctx context.Context, p pgPlanNode, analyze bool) PlanNode {
	var detParts []string
	if p.RelationName != "" {
		detParts = append(detParts, p.RelationName)
	}
	if p.IndexName != "" {
		detParts = append(detParts, "using "+p.IndexName)
	}
	if p.IndexCond != "" {
		detParts = append(detParts, p.IndexCond)
	}
	if p.Filter != "" {
		detParts = append(detParts, "filter "+p.Filter)
	}
	if len(p.SortKey) > 0 {
		detParts = append(detParts, strings.Join(p.SortKey, ", "))
	}

	relName := p.RelationName
	if p.Schema != "" && relName != "" {
		relName = p.Schema + "." + relName
	}

	n := PlanNode{
		Op:                  p.NodeType,
		Detail:              strings.Join(detParts, " · "),
		EstRows:             int64(math.Round(p.PlanRows)),
		SharedHitBlocks:     cloneInt64Ptr(p.SharedHitBlocks),
		SharedReadBlocks:    cloneInt64Ptr(p.SharedReadBlocks),
		SharedDirtiedBlocks: cloneInt64Ptr(p.SharedDirtiedBlocks),
		SharedWrittenBlocks: cloneInt64Ptr(p.SharedWrittenBlocks),
		TempReadBlocks:      cloneInt64Ptr(p.TempReadBlocks),
		TempWrittenBlocks:   cloneInt64Ptr(p.TempWrittenBlocks),
		HeapFetches:         cloneInt64Ptr(p.HeapFetches),
		SortMethod:          p.SortMethod,
		SortSpaceKB:         cloneInt64Ptr(p.SortSpaceUsed),
		SortSpaceType:       p.SortSpaceType,
		WorkersPlanned:      p.WorkersPlanned,
		WorkersLaunched:     p.WorkersLaunched,
		Relation:            relName,
	}
	if strings.EqualFold(p.NodeType, "Seq Scan") {
		n.Tag = i18n.T(ctx, "explain.tag_full_scan")
		n.TagKind = "full_scan"
	} else if strings.EqualFold(p.NodeType, "Sort") {
		n.Tag = "sort"
		n.TagKind = "sort"
	} else if strings.EqualFold(p.NodeType, "Index Only Scan") && p.HeapFetches != nil && *p.HeapFetches > 0 {
		n.Tag = i18n.T(ctx, "explain.tag_heap_fetch", *p.HeapFetches)
		n.TagKind = "heap_fetch"
	}

	if analyze && p.ActualTotalMs != nil {
		loops := 1.0
		if p.ActualLoops != nil && *p.ActualLoops > 0 {
			loops = *p.ActualLoops
		}
		incl := round2(*p.ActualTotalMs * loops)
		n.SelfMs = &incl
		if p.ActualRows != nil {
			rows := int64(math.Round(*p.ActualRows * loops))
			n.Rows = &rows
			if n.EstRows > 0 && rows > 0 {
				ratio := float64(rows) / float64(n.EstRows)
				if ratio < 1 {
					ratio = 1 / ratio
				}
				if ratio >= 4 {
					n.Misestimate = int(math.Round(ratio))
				}
			}
		}
	}
	for _, ch := range p.Plans {
		n.Children = append(n.Children, convertPGNode(ctx, ch, analyze))
	}
	return n
}

func markHotNode(root *PlanNode) {
	var hottest *PlanNode
	maxMs := -1.0
	var walk func(n *PlanNode)
	walk = func(n *PlanNode) {
		if n.SelfMs != nil && *n.SelfMs > maxMs {
			maxMs = *n.SelfMs
			hottest = n
		}
		for i := range n.Children {
			walk(&n.Children[i])
		}
	}
	walk(root)
	if hottest != nil && maxMs > 0 {
		hottest.Hot = true
	}
}

func buildPlanDiagnostics(ctx context.Context, root *PlanNode, shard string, fanout int, fanoutTables []string, dialect driver.Dialect) []PlanDiagnostic {
	var out []PlanDiagnostic
	var walk func(n *PlanNode)
	hasSeqScan := false
	hasMisest := false
	hasAllPartitions := false
	hasCrossJoin := false
	walk = func(n *PlanNode) {
		if !hasSeqScan && n.TagKind == "full_scan" && (dialect == driver.DialectSQLite || n.EstRows >= 1000) {
			hasSeqScan = true
			hintComment := i18n.T(ctx, "explain.index_hint_comment")
			sqlHint := fmt.Sprintf("%s\nALTER TABLE %s ADD INDEX idx_filter_col (/* col */);", hintComment, quoteIdent(dialect, shard))
			if dialect == driver.DialectPostgres {
				sqlHint = fmt.Sprintf("%s\nCREATE INDEX CONCURRENTLY idx_filter_col ON %s (/* col */);", hintComment, quoteIdent(dialect, shard))
			} else if dialect == driver.DialectSQLite {
				sqlHint = fmt.Sprintf("%s\nCREATE INDEX idx_filter_col ON %s (/* col */);", hintComment, quoteIdent(dialect, shard))
			}
			var batch []string
			if len(fanoutTables) > 1 {
				batch = fanoutTables
			}
			out = append(out, PlanDiagnostic{
				Level:        "warn",
				Code:         "full_scan",
				Title:        i18n.T(ctx, "explain.diag_full_scan_title", n.EstRows),
				Detail:       i18n.T(ctx, "explain.diag_full_scan_detail"),
				SQL:          sqlHint,
				FanoutTables: batch,
			})
		}
		if !hasAllPartitions && n.TagKind == "all_partitions" {
			hasAllPartitions = true
			out = append(out, PlanDiagnostic{
				Level:  "warn",
				Code:   "all_partitions",
				Title:  i18n.T(ctx, "explain.diag_all_partitions_title", n.Tag),
				Detail: i18n.T(ctx, "explain.diag_all_partitions_detail"),
			})
		}
		if !hasCrossJoin && n.TagKind == "cross_join" {
			hasCrossJoin = true
			out = append(out, PlanDiagnostic{
				Level:  "warn",
				Code:   "cross_join",
				Title:  i18n.T(ctx, "explain.diag_cross_join_title"),
				Detail: i18n.T(ctx, "explain.diag_cross_join_detail", n.Op),
			})
		}
		if !hasMisest && n.Misestimate >= 4 {
			hasMisest = true
			analyzeSQL := fmt.Sprintf("ANALYZE TABLE %s;", quoteIdent(dialect, shard))
			if dialect == driver.DialectPostgres {
				analyzeSQL = fmt.Sprintf("ANALYZE %s;", quoteIdent(dialect, shard))
			}
			out = append(out, PlanDiagnostic{
				Level:  "warn",
				Code:   "misestimate",
				Title:  i18n.T(ctx, "explain.diag_misest_title", n.Misestimate),
				Detail: i18n.T(ctx, "explain.diag_misest_detail"),
				SQL:    analyzeSQL,
			})
		}
		if dialect == driver.DialectPostgres {
			if strings.EqualFold(n.Op, "Index Only Scan") && n.HeapFetches != nil && *n.HeapFetches > 0 {
				actualRows := int64(1)
				if n.Rows != nil && *n.Rows > 1 {
					actualRows = *n.Rows
				}
				fetchRatio := float64(*n.HeapFetches) / float64(actualRows)
				if fetchRatio > 0.10 || *n.HeapFetches >= 100 {
					targetRel := n.Relation
					if targetRel == "" {
						targetRel = quoteIdent(dialect, shard)
					} else if strings.Contains(targetRel, ".") {
						parts := strings.SplitN(targetRel, ".", 2)
						targetRel = quoteIdent(dialect, parts[0]) + "." + quoteIdent(dialect, parts[1])
					} else {
						targetRel = quoteIdent(dialect, targetRel)
					}
					out = append(out, PlanDiagnostic{
						Level:  "warn",
						Code:   "heap_fetch",
						Title:  i18n.T(ctx, "explain.diag_heap_fetch_title", *n.HeapFetches),
						Detail: i18n.T(ctx, "explain.diag_heap_fetch_detail", *n.HeapFetches, fetchRatio*100),
						SQL:    fmt.Sprintf("VACUUM (VERBOSE, ANALYZE) %s;", targetRel),
					})
				}
			}
			if strings.EqualFold(n.SortSpaceType, "Disk") || (n.TempWrittenBlocks != nil && *n.TempWrittenBlocks > 0) {
				var tempMB float64
				if n.TempWrittenBlocks != nil {
					tempMB = float64(*n.TempWrittenBlocks*8) / 1024.0
				}
				out = append(out, PlanDiagnostic{
					Level:  "warn",
					Code:   "external_sort",
					Title:  i18n.T(ctx, "explain.diag_external_sort_title"),
					Detail: i18n.T(ctx, "explain.diag_external_sort_detail", n.Op, n.SortSpaceType, tempMB),
					SQL:    "SET LOCAL work_mem = '64MB';",
				})
			}
		}
		for i := range n.Children {
			walk(&n.Children[i])
		}
	}
	walk(root)

	if fanout > 1 {
		out = append(out, PlanDiagnostic{
			Level:  "info",
			Code:   "fanout_skew",
			Title:  i18n.T(ctx, "explain.diag_fanout_title", fanout),
			Detail: i18n.T(ctx, "explain.diag_fanout_detail", shard),
		})
	}
	if len(out) == 0 {
		out = append(out, PlanDiagnostic{
			Level:  "info",
			Code:   "ok",
			Title:  i18n.T(ctx, "explain.diag_ok_title"),
			Detail: i18n.T(ctx, "explain.diag_ok_detail"),
		})
	}
	return out
}

type sqliteEQPRow struct {
	ID      int
	Parent  int
	NotUsed int
	Detail  string
}

func buildSQLitePlanTree(ctx context.Context, rows []sqliteEQPRow) PlanNode {
	if len(rows) == 0 {
		return PlanNode{Op: "QUERY PLAN", Detail: i18n.T(ctx, "explain.empty_plan")}
	}
	nodes := make(map[int]*PlanNode, len(rows)+1)
	childrenOf := make(map[int][]int, len(rows)+1)
	nodes[0] = &PlanNode{Op: "QUERY PLAN", Detail: "SQLite EXPLAIN QUERY PLAN"}

	for _, r := range rows {
		op := "STEP"
		det := r.Detail
		upper := strings.ToUpper(det)
		tag := ""
		tagKind := ""
		switch {
		case strings.HasPrefix(upper, "SEARCH "):
			op = "SEARCH"
		case strings.HasPrefix(upper, "SCAN "):
			op = "SCAN"
			if !strings.Contains(upper, "USING INDEX") && !strings.Contains(upper, "USING COVERING INDEX") {
				tag = i18n.T(ctx, "explain.tag_full_scan")
				tagKind = "full_scan"
			}
		case strings.Contains(upper, "TEMP B-TREE"):
			op = "TEMP B-TREE"
			tag = i18n.T(ctx, "explain.tag_temp_btree")
			tagKind = "temp_btree"
		case strings.Contains(upper, "CO-ROUTINE"), strings.Contains(upper, "SUBQUERY"):
			op = "SUBQUERY"
		}
		nodes[r.ID] = &PlanNode{
			Op:      op,
			Detail:  det,
			Tag:     tag,
			TagKind: tagKind,
		}
		childrenOf[r.Parent] = append(childrenOf[r.Parent], r.ID)
	}

	var attach func(id int) PlanNode
	attach = func(id int) PlanNode {
		n := *nodes[id]
		for _, cid := range childrenOf[id] {
			n.Children = append(n.Children, attach(cid))
		}
		return n
	}
	return attach(0)
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}
