package executor

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/i18n"
)

type rawExplainResult struct {
	Columns []string
	Rows    [][]string
}

type planNodeBuilder struct {
	node     PlanNode
	children []*planNodeBuilder
}

func (b *planNodeBuilder) build() PlanNode {
	out := b.node
	if len(b.children) > 0 {
		out.Children = make([]PlanNode, len(b.children))
		for i, ch := range b.children {
			out.Children[i] = ch.build()
		}
	}
	return out
}

// queryExplainResult executes explainSQL and collects all columns and rows without failing on NULLs or multi-row plans.
func queryExplainResult(ctx context.Context, conn *sql.Conn, explainSQL string) (*rawExplainResult, error) {
	rows, err := conn.QueryContext(ctx, explainSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	res := &rawExplainResult{Columns: cols}
	nCols := len(cols)
	if nCols == 0 {
		nCols = 1
	}

	rawVals := make([]sql.RawBytes, nCols)
	scanPtrs := make([]any, nCols)
	for i := range rawVals {
		scanPtrs[i] = &rawVals[i]
	}

	for rows.Next() {
		if err := rows.Scan(scanPtrs...); err != nil {
			return nil, err
		}
		row := make([]string, nCols)
		for i, b := range rawVals {
			if b != nil {
				row[i] = string(b)
			}
		}
		res.Rows = append(res.Rows, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return res, nil
}

func formatRawExplainText(res *rawExplainResult) string {
	if res == nil || len(res.Rows) == 0 {
		return ""
	}
	if len(res.Columns) <= 1 {
		lines := make([]string, 0, len(res.Rows))
		for _, r := range res.Rows {
			if len(r) > 0 {
				lines = append(lines, r[0])
			}
		}
		return strings.Join(lines, "\n")
	}

	widths := make([]int, len(res.Columns))
	for i, c := range res.Columns {
		widths[i] = utf8.RuneCountInString(c)
	}
	for _, r := range res.Rows {
		for i := 0; i < len(res.Columns) && i < len(r); i++ {
			if w := utf8.RuneCountInString(r[i]); w > widths[i] {
				widths[i] = w
			}
		}
	}

	formatRow := func(vals []string) string {
		parts := make([]string, len(res.Columns))
		for i := range res.Columns {
			v := ""
			if i < len(vals) {
				v = vals[i]
			}
			pad := widths[i] - utf8.RuneCountInString(v)
			if pad < 0 {
				pad = 0
			}
			parts[i] = v + strings.Repeat(" ", pad)
		}
		return strings.Join(parts, " | ")
	}

	seps := make([]string, len(res.Columns))
	for i, w := range widths {
		if w < 1 {
			w = 1
		}
		seps[i] = strings.Repeat("-", w)
	}

	var out []string
	out = append(out, formatRow(res.Columns))
	out = append(out, strings.Join(seps, "-+-"))
	for _, r := range res.Rows {
		out = append(out, formatRow(r))
	}
	return strings.Join(out, "\n")
}

func isExplainSyntaxOrUnsupportedErr(ctx context.Context, err error) bool {
	if err == nil || ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	msg := strings.ToLower(err.Error())
	indicators := []string{
		"unknown explain format",
		"explain format",
		"format=tree",
		"format = tree",
		"explain analyze",
		"not support",
		"unsupported",
		"mismatched input",
		"unexpected input",
		"extraneous input",
		"no viable alternative",
		"syntax error",
		"parse error",
		"you have an error in your sql syntax",
		"error 1064",
		"error 1235",
	}
	for _, ind := range indicators {
		if strings.Contains(msg, ind) {
			return true
		}
	}
	return false
}

func explainMySQLFamily(ctx context.Context, conn *sql.Conn, dialect driver.Dialect, cleanSQL, mode string) (PlanNode, *float64, string, string, bool, error) {
	effectiveMode := mode
	analyzeFallback := false
	var res *rawExplainResult
	var err error

	if mode == "analyze" {
		// Wrap MySQL/compatible EXPLAIN ANALYZE inside a read-only transaction when supported.
		if _, txErr := conn.ExecContext(ctx, "START TRANSACTION READ ONLY"); txErr == nil {
			defer func() {
				_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
			}()
		}
		res, err = queryExplainResult(ctx, conn, "EXPLAIN ANALYZE "+cleanSQL)
		if err != nil && isExplainSyntaxOrUnsupportedErr(ctx, err) {
			if dialect == driver.DialectMariaDB {
				res, err = queryExplainResult(ctx, conn, "ANALYZE "+cleanSQL)
			}
			if err != nil && isExplainSyntaxOrUnsupportedErr(ctx, err) {
				fallbackRes, fbErr := queryExplainResult(ctx, conn, "EXPLAIN "+cleanSQL)
				if fbErr != nil {
					return PlanNode{}, nil, "", mode, false, fbErr
				}
				res = fallbackRes
				err = nil
				effectiveMode = "estimate"
				analyzeFallback = true
			}
		}
	} else {
		if dialect == driver.DialectMariaDB {
			res, err = queryExplainResult(ctx, conn, "EXPLAIN "+cleanSQL)
		} else {
			res, err = queryExplainResult(ctx, conn, "EXPLAIN FORMAT=TREE "+cleanSQL)
			if err != nil && isExplainSyntaxOrUnsupportedErr(ctx, err) {
				fallbackRes, fbErr := queryExplainResult(ctx, conn, "EXPLAIN "+cleanSQL)
				if fbErr != nil {
					return PlanNode{}, nil, "", mode, false, fbErr
				}
				res = fallbackRes
				err = nil
			}
		}
	}

	if err != nil {
		return PlanNode{}, nil, "", effectiveMode, analyzeFallback, err
	}

	rawText := formatRawExplainText(res)
	root, totalMs := ParseMySQLFamilyExplainContext(ctx, res, effectiveMode == "analyze")
	return root, totalMs, rawText, effectiveMode, analyzeFallback, nil
}

var (
	reDorisFragmentHeader = regexp.MustCompile(`(?im)^\s*PLAN\s+FRAGMENT\s+\d+`)
	reDorisNumberedOp     = regexp.MustCompile(`^(\s*(?:\|\s*)*(?:\|?-{2,}\s*)?)(\d+):([A-Z][A-Za-z0-9_ \-\(\)\[\]]*)$`)
	reDorisKnownUnnumOp   = regexp.MustCompile(`^(\s*(?:\|\s*)*(?:\|?-{2,}\s*)?)((?:VOlapScanNode|OlapScanNode|VAGGREGATE|AGGREGATE|VHASH JOIN|HASH JOIN|VEXCHANGE|EXCHANGE|VMERGING-EXCHANGE|MERGING-EXCHANGE|VNESTED LOOP JOIN|NESTED LOOP JOIN|VTOP-N|TOP-N|VSORT|SORT|VUNION|UNION|VREPEAT_NODE|REPEAT_NODE|VSELECT|VANALYTIC|ANALYTIC|VASSERT_NUM_ROWS|VDATA_GEN_SCAN|VFILE_SCAN_NODE|VJDBC_SCAN_NODE|VMYSQL_SCAN_NODE|VES_SCAN_NODE)(?:\s*\([^:\n]*\)|\s*\[[^:\n]*\])?)\s*$`)
	reBoxTreeOp           = regexp.MustCompile(`^([\s│|]*)(└──|├──|\+--|\|--)\s*(.+)$`)
	reBoxFragmentHeader   = regexp.MustCompile(`(?i)^\s*Fragment\s+\d+`)
	reDorisCard           = regexp.MustCompile(`(?i)cardinality\s*[=:]\s*([0-9]+(?:,[0-9]{3})*(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?[kKmMbB]?)`)
	reDorisPartitions     = regexp.MustCompile(`(?i)partitions\s*[=:]\s*(\d+)\s*/\s*(\d+)`)
	reDorisTablets        = regexp.MustCompile(`(?i)(tablets|tabletRatio)\s*[=:]\s*(\d+\s*/\s*\d+)`)
	reBoxEstimates        = regexp.MustCompile(`(?i)Estimates:\s*\[[^\]]*row:\s*([0-9]+(?:,[0-9]{3})*(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?[kKmMbB]?)`)
	reOptTotalTime        = regexp.MustCompile(`(?i)\b(?:OperatorTotalTime|TotalTime|Execution\s+Time|Total)\s*:\s*([0-9]+(?:,[0-9]{3})*(?:\.[0-9]+)?\s*(?:ns|us|µs|μs|ms|s|m)(?:\s*[0-9]+(?:,[0-9]{3})*(?:\.[0-9]+)?\s*(?:ns|us|µs|μs|ms|s))?)(?:$|[^a-zA-Z])`)
	reOptOutputRows       = regexp.MustCompile(`(?i)\b(?:OutputRows|PullRowNum)\s*:\s*([0-9]+(?:,[0-9]{3})*(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?[kKmMbB]?)`)
	reTiDBTime            = regexp.MustCompile(`(?i)\btime\s*:\s*([0-9]+(?:,[0-9]{3})*(?:\.[0-9]+)?\s*(?:ns|us|µs|μs|ms|s|m)(?:\s*[0-9]+(?:,[0-9]{3})*(?:\.[0-9]+)?\s*(?:ns|us|µs|μs|ms|s))?)(?:$|[^a-zA-Z])`)
	reDurPart             = regexp.MustCompile(`(?i)([0-9]+(?:\.[0-9]+)?)\s*(ns|us|µs|μs|ms|s|m)`)
)

// ParseMySQLFamilyExplainContext dispatches single-column or multi-column MySQL-protocol EXPLAIN outputs into a PlanNode tree.
func ParseMySQLFamilyExplainContext(ctx context.Context, res *rawExplainResult, analyze bool) (PlanNode, *float64) {
	if res == nil || len(res.Rows) == 0 {
		return PlanNode{Op: "EXPLAIN", Detail: i18n.T(ctx, "explain.empty_plan")}, nil
	}

	if len(res.Columns) <= 1 {
		text := formatRawExplainText(res)
		for _, line := range strings.Split(text, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "-> ") {
				return ParseMySQLTreePlanContext(ctx, text, analyze)
			}
		}
		if reDorisFragmentHeader.MatchString(text) {
			return ParseDorisFragmentPlanContext(ctx, text, analyze)
		}
		if hasBoxTreeLines(text) {
			return ParseBoxTreePlanContext(ctx, text, analyze)
		}
		return parseGenericTextPlan(ctx, text), nil
	}

	colIdx := make(map[string]int, len(res.Columns))
	for i, c := range res.Columns {
		colIdx[strings.ToLower(strings.TrimSpace(c))] = i
	}
	if _, hasID := colIdx["id"]; hasID {
		_, hasEst := colIdx["estrows"]
		_, hasOpInfo := colIdx["operator info"]
		if hasEst || hasOpInfo {
			return ParseTiDBTabularPlanContext(ctx, res, analyze)
		}
	}
	_, hasSelType := colIdx["select_type"]
	_, hasTable := colIdx["table"]
	_, hasType := colIdx["type"]
	if hasSelType && hasTable && hasType {
		return ParseMySQLTabularPlanContext(ctx, res, analyze)
	}

	return parseGenericTabularPlan(ctx, res), nil
}

func hasBoxTreeLines(text string) bool {
	for _, line := range strings.Split(text, "\n") {
		if reBoxTreeOp.MatchString(line) {
			return true
		}
	}
	return false
}

// ParseDorisFragmentPlanContext parses Apache Doris / StarRocks multi-fragment EXPLAIN text into a PlanNode tree.
func ParseDorisFragmentPlanContext(ctx context.Context, text string, analyze bool) (PlanNode, *float64) {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	type fragStackItem struct {
		col          int
		b            *planNodeBuilder
		hasPipeChild bool
	}

	var fragments []*planNodeBuilder
	var curFrag *planNodeBuilder
	var fragMeta []string
	var stack []fragStackItem
	var activeOp *planNodeBuilder
	var totalMs *float64

	markPipeContinuity := func(rawLine string) {
		if len(stack) == 0 {
			return
		}
		runes := []rune(rawLine)
		for i := range stack {
			if stack[i].col < len(runes) && runes[stack[i].col] == '|' {
				stack[i].hasPipeChild = true
			}
		}
	}

	flushFragMeta := func() {
		if curFrag != nil && len(fragMeta) > 0 {
			curFrag.node.Detail = strings.Join(fragMeta, " · ")
			fragMeta = nil
		}
	}

	for _, rawLine := range lines {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" {
			continue
		}

		if reDorisFragmentHeader.MatchString(rawLine) {
			flushFragMeta()
			curFrag = &planNodeBuilder{node: PlanNode{Op: trimmed}}
			fragments = append(fragments, curFrag)
			stack = nil
			activeOp = nil
			continue
		}

		if curFrag == nil {
			if m := reOptTotalTime.FindStringSubmatch(trimmed); len(m) >= 2 && strings.Contains(strings.ToLower(trimmed), "total") {
				if ms, ok := parseDurationMs(m[1]); ok {
					v := round2(ms)
					totalMs = &v
				}
			}
			continue
		}

		// Try matching numbered or known unnumbered Doris/StarRocks operator lines.
		var prefix, opLabel string
		isBranch := false
		if m := reDorisNumberedOp.FindStringSubmatch(rawLine); len(m) == 4 {
			prefix = m[1]
			opLabel = m[2] + ":" + strings.TrimSpace(m[3])
			isBranch = strings.Contains(prefix, "--")
		} else if m := reDorisKnownUnnumOp.FindStringSubmatch(rawLine); len(m) == 3 {
			prefix = m[1]
			opLabel = strings.TrimSpace(m[2])
			isBranch = strings.Contains(prefix, "--")
		}

		if opLabel != "" {
			flushFragMeta()
			col := utf8.RuneCountInString(prefix)
			opName, opDet := splitDorisOpLabel(opLabel)
			nb := &planNodeBuilder{node: PlanNode{Op: opName, Detail: opDet}}
			tagCrossJoinIfNeeded(ctx, &nb.node, opLabel)

			for len(stack) > 0 && stack[len(stack)-1].col > col {
				stack = stack[:len(stack)-1]
			}
			if len(stack) > 0 && stack[len(stack)-1].col == col {
				if isBranch || !stack[len(stack)-1].hasPipeChild {
					stack = stack[:len(stack)-1]
				}
			}

			parent := curFrag
			if len(stack) > 0 {
				top := &stack[len(stack)-1]
				parent = top.b
				if isBranch {
					top.hasPipeChild = true
				} else if top.col == col && top.hasPipeChild {
					top.hasPipeChild = false
				}
			}
			parent.children = append(parent.children, nb)
			stack = append(stack, fragStackItem{col: col, b: nb})
			activeOp = nb
			continue
		}

		markPipeContinuity(rawLine)

		// Before first operator in this fragment: record concise fragment metadata.
		if activeOp == nil {
			cleanMeta := strings.TrimSpace(strings.TrimLeft(trimmed, "|"))
			upperMeta := strings.ToUpper(cleanMeta)
			switch {
			case strings.HasPrefix(upperMeta, "PARTITION:"),
				strings.HasPrefix(upperMeta, "VRESULT SINK"),
				strings.HasPrefix(upperMeta, "RESULT SINK"),
				strings.HasPrefix(upperMeta, "STREAM DATA SINK"),
				strings.HasPrefix(upperMeta, "DATA SINK:"),
				strings.HasPrefix(upperMeta, "EXCHANGE ID:"):
				fragMeta = append(fragMeta, cleanMeta)
			case strings.HasPrefix(upperMeta, "EXECUTION TIME:"):
				fragMeta = append(fragMeta, cleanMeta)
				if m := reOptTotalTime.FindStringSubmatch(cleanMeta); len(m) >= 2 {
					if ms, ok := parseDurationMs(m[1]); ok {
						v := round2(ms)
						curFrag.node.SelfMs = &v
					}
				}
			}
			continue
		}

		// Operator attribute line under activeOp.
		attr := strings.TrimSpace(strings.TrimLeft(trimmed, "|"))
		if attr == "" {
			continue
		}
		applyDorisAttrLine(ctx, &activeOp.node, attr, analyze)
	}
	flushFragMeta()

	if len(fragments) == 0 {
		return parseGenericTextPlan(ctx, text), nil
	}

	var root PlanNode
	if len(fragments) == 1 {
		root = fragments[0].build()
	} else {
		root = PlanNode{
			Op:       "MPP Plan",
			Detail:   fmt.Sprintf("%d fragments", len(fragments)),
			Children: make([]PlanNode, len(fragments)),
		}
		for i, f := range fragments {
			root.Children[i] = f.build()
		}
	}

	if totalMs == nil && analyze {
		sum := sumSelfMs(&root)
		if sum > 0 {
			v := round2(sum)
			totalMs = &v
		}
	}
	return root, totalMs
}

func splitDorisOpLabel(label string) (string, string) {
	if idx := strings.Index(label, "("); idx > 0 && strings.HasSuffix(label, ")") {
		return strings.TrimSpace(label[:idx]), strings.TrimSpace(label[idx+1 : len(label)-1])
	}
	return label, ""
}

func appendNodeDetail(n *PlanNode, part string) {
	if part == "" {
		return
	}
	if n.Detail == "" {
		n.Detail = part
		return
	}
	n.Detail += " · " + part
}

func tagCrossJoinIfNeeded(ctx context.Context, n *PlanNode, text string) {
	upper := strings.ToUpper(text)
	if strings.Contains(upper, "CROSS JOIN") || strings.Contains(upper, "CROSS_JOIN") || strings.Contains(upper, "NESTED LOOP") || strings.Contains(upper, "NESTED_LOOP") {
		if n.TagKind == "" {
			n.Tag = i18n.T(ctx, "explain.tag_cross_join")
			n.TagKind = "cross_join"
		}
	}
}

func applyDorisAttrLine(ctx context.Context, n *PlanNode, attr string, analyze bool) {
	lower := strings.ToLower(attr)

	if strings.HasPrefix(lower, "table:") {
		val := strings.TrimSpace(attr[len("table:"):])
		tbl := val
		if idx := strings.IndexAny(tbl, "(,"); idx > 0 {
			tbl = strings.TrimSpace(tbl[:idx])
		}
		if tbl != "" {
			n.Relation = tbl
		}
		appendNodeDetail(n, "table: "+truncateRunes(val, 100))
	} else if strings.HasPrefix(lower, "predicates:") {
		val := strings.TrimSpace(attr[len("predicates:"):])
		appendNodeDetail(n, "predicates: "+truncateRunes(val, 160))
	} else if strings.HasPrefix(lower, "join op:") {
		val := strings.TrimSpace(attr[len("join op:"):])
		appendNodeDetail(n, "join: "+truncateRunes(val, 100))
		tagCrossJoinIfNeeded(ctx, n, val)
	} else if strings.HasPrefix(lower, "equal join conjunct:") ||
		strings.HasPrefix(lower, "group by:") ||
		strings.HasPrefix(lower, "order by:") ||
		strings.HasPrefix(lower, "limit:") ||
		strings.HasPrefix(lower, "offset:") {
		appendNodeDetail(n, truncateRunes(attr, 120))
	} else if strings.EqualFold(attr, "STREAMING") {
		appendNodeDetail(n, "STREAMING")
	}

	if m := reDorisPartitions.FindStringSubmatch(attr); len(m) == 3 {
		used, _ := strconv.Atoi(m[1])
		total, _ := strconv.Atoi(m[2])
		appendNodeDetail(n, fmt.Sprintf("partitions=%d/%d", used, total))
		if total > 1 && used == total {
			n.Tag = i18n.T(ctx, "explain.tag_all_partitions", used, total)
			n.TagKind = "all_partitions"
		}
	}
	if m := reDorisTablets.FindStringSubmatch(attr); len(m) == 3 {
		appendNodeDetail(n, m[1]+"="+strings.ReplaceAll(m[2], " ", ""))
	}

	if m := reDorisCard.FindStringSubmatch(attr); len(m) >= 2 {
		if rows, ok := parseApproxRows(m[1]); ok {
			n.EstRows = rows
		}
	}
	if analyze {
		if m := reOptTotalTime.FindStringSubmatch(attr); len(m) >= 2 {
			if ms, ok := parseDurationMs(m[1]); ok {
				v := round2(ms)
				n.SelfMs = &v
			}
		}
		if m := reOptOutputRows.FindStringSubmatch(attr); len(m) >= 2 {
			if rows, ok := parseApproxRows(m[1]); ok {
				n.Rows = &rows
				computeMisestimate(n, rows)
			}
		}
	}
}

// ParseBoxTreePlanContext parses StarRocks EXPLAIN / EXPLAIN ANALYZE box-drawing tree output into a PlanNode tree.
func ParseBoxTreePlanContext(ctx context.Context, text string, analyze bool) (PlanNode, *float64) {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	type boxStackItem struct {
		col int
		b   *planNodeBuilder
	}

	var fragments []*planNodeBuilder
	var curFrag *planNodeBuilder
	var stack []boxStackItem
	var activeOp *planNodeBuilder
	var totalMs *float64

	ensureFrag := func(opName string) {
		if curFrag == nil || opName != "" {
			curFrag = &planNodeBuilder{node: PlanNode{Op: opName}}
			if opName == "" {
				curFrag.node.Op = "Plan"
			}
			fragments = append(fragments, curFrag)
			stack = nil
			activeOp = nil
		}
	}

	for _, rawLine := range lines {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" {
			continue
		}

		if reBoxFragmentHeader.MatchString(trimmed) {
			ensureFrag(trimmed)
			continue
		}

		if m := reBoxTreeOp.FindStringSubmatch(rawLine); len(m) == 4 {
			if curFrag == nil {
				ensureFrag("Plan")
			}
			col := utf8.RuneCountInString(m[1])
			opText := strings.TrimSpace(m[3])
			opName, opDet := splitDorisOpLabel(opText)
			nb := &planNodeBuilder{node: PlanNode{Op: opName, Detail: opDet}}
			tagCrossJoinIfNeeded(ctx, &nb.node, opText)

			for len(stack) > 0 && stack[len(stack)-1].col >= col {
				stack = stack[:len(stack)-1]
			}
			parent := curFrag
			if len(stack) > 0 {
				parent = stack[len(stack)-1].b
			}
			parent.children = append(parent.children, nb)
			stack = append(stack, boxStackItem{col: col, b: nb})
			activeOp = nb
			continue
		}

		cleanAttr := strings.TrimSpace(strings.TrimLeft(trimmed, "│|"))
		if activeOp == nil {
			if strings.Contains(strings.ToLower(cleanAttr), "total") {
				if m := reOptTotalTime.FindStringSubmatch(cleanAttr); len(m) >= 2 {
					if ms, ok := parseDurationMs(m[1]); ok {
						v := round2(ms)
						totalMs = &v
					}
				}
			}
			if curFrag != nil && strings.HasPrefix(strings.ToLower(cleanAttr), "execution time:") {
				appendNodeDetail(&curFrag.node, cleanAttr)
			}
			continue
		}

		if m := reBoxEstimates.FindStringSubmatch(cleanAttr); len(m) >= 2 {
			if rows, ok := parseApproxRows(m[1]); ok {
				activeOp.node.EstRows = rows
			}
		}
		if strings.HasPrefix(strings.ToLower(cleanAttr), "table:") {
			val := strings.TrimSpace(cleanAttr[len("table:"):])
			tbl := val
			if idx := strings.IndexAny(tbl, "(,"); idx > 0 {
				tbl = strings.TrimSpace(tbl[:idx])
			}
			if tbl != "" {
				activeOp.node.Relation = tbl
			}
			appendNodeDetail(&activeOp.node, "table: "+truncateRunes(val, 100))
		} else if strings.HasPrefix(strings.ToLower(cleanAttr), "predicates:") {
			val := strings.TrimSpace(cleanAttr[len("predicates:"):])
			appendNodeDetail(&activeOp.node, "predicates: "+truncateRunes(val, 160))
		} else if m := reDorisPartitions.FindStringSubmatch(cleanAttr); len(m) == 3 {
			used, _ := strconv.Atoi(m[1])
			total, _ := strconv.Atoi(m[2])
			appendNodeDetail(&activeOp.node, fmt.Sprintf("partitions=%d/%d", used, total))
			if total > 1 && used == total {
				activeOp.node.Tag = i18n.T(ctx, "explain.tag_all_partitions", used, total)
				activeOp.node.TagKind = "all_partitions"
			}
		}

		if analyze {
			if m := reOptTotalTime.FindStringSubmatch(cleanAttr); len(m) >= 2 {
				if ms, ok := parseDurationMs(m[1]); ok {
					v := round2(ms)
					activeOp.node.SelfMs = &v
				}
			}
			if m := reOptOutputRows.FindStringSubmatch(cleanAttr); len(m) >= 2 {
				if rows, ok := parseApproxRows(m[1]); ok {
					activeOp.node.Rows = &rows
					computeMisestimate(&activeOp.node, rows)
				}
			}
		}
	}

	if len(fragments) == 0 {
		return parseGenericTextPlan(ctx, text), totalMs
	}

	var root PlanNode
	if len(fragments) == 1 {
		root = fragments[0].build()
		if len(root.Children) == 1 && root.Op == "Plan" {
			root = root.Children[0]
		}
	} else {
		root = PlanNode{
			Op:       "MPP Plan",
			Detail:   fmt.Sprintf("%d fragments", len(fragments)),
			Children: make([]PlanNode, len(fragments)),
		}
		for i, f := range fragments {
			root.Children[i] = f.build()
		}
	}
	if totalMs == nil && analyze {
		sum := sumSelfMs(&root)
		if sum > 0 {
			v := round2(sum)
			totalMs = &v
		}
	}
	return root, totalMs
}

// ParseMySQLTabularPlanContext parses classic MySQL 5.7 / MariaDB tabular EXPLAIN (and MariaDB ANALYZE) rows.
func ParseMySQLTabularPlanContext(ctx context.Context, res *rawExplainResult, analyze bool) (PlanNode, *float64) {
	colIdx := make(map[string]int, len(res.Columns))
	for i, c := range res.Columns {
		colIdx[strings.ToLower(strings.TrimSpace(c))] = i
	}
	cell := func(row []string, key string) string {
		if idx, ok := colIdx[key]; ok && idx < len(row) {
			return strings.TrimSpace(row[idx])
		}
		return ""
	}

	root := PlanNode{
		Op:       "EXPLAIN (Tabular)",
		Detail:   fmt.Sprintf("%d step(s)", len(res.Rows)),
		Children: make([]PlanNode, 0, len(res.Rows)),
	}

	var totalMsSum float64
	hasAnyMs := false

	for _, r := range res.Rows {
		selType := cell(r, "select_type")
		table := cell(r, "table")
		accessType := cell(r, "type")
		keyUsed := cell(r, "key")
		refCol := cell(r, "ref")
		rowsStr := cell(r, "rows")
		extra := cell(r, "extra")

		op := mapMySQLAccessType(accessType, selType)
		var detParts []string
		if table != "" {
			detParts = append(detParts, table)
		}
		if selType != "" && !strings.EqualFold(selType, "SIMPLE") {
			detParts = append(detParts, selType)
		}
		if keyUsed != "" {
			detParts = append(detParts, "using "+keyUsed)
		}
		if refCol != "" {
			detParts = append(detParts, "ref: "+refCol)
		}
		if extra != "" {
			detParts = append(detParts, extra)
		}

		node := PlanNode{
			Op:       op,
			Detail:   strings.Join(detParts, " · "),
			Relation: table,
		}
		if est, ok := parseApproxRows(rowsStr); ok {
			node.EstRows = est
		}

		lowerType := strings.ToLower(accessType)
		lowerExtra := strings.ToLower(extra)
		if lowerType == "all" {
			node.Tag = i18n.T(ctx, "explain.tag_full_scan")
			node.TagKind = "full_scan"
		} else if strings.Contains(lowerExtra, "using filesort") {
			node.Tag = "filesort"
			node.TagKind = "filesort"
		} else if strings.Contains(lowerExtra, "using temporary") {
			node.Tag = "temp table"
			node.TagKind = "temp_table"
		}

		if analyze {
			rRowsStr := cell(r, "r_rows")
			rLoopsStr := cell(r, "r_loops")
			rTimeStr := cell(r, "r_total_time_ms")
			if rRowsStr != "" {
				if rr, ok := parseApproxRows(rRowsStr); ok {
					loops := int64(1)
					if l, lok := parseApproxRows(rLoopsStr); lok && l > 1 {
						loops = l
					}
					totalRows := rr * loops
					node.Rows = &totalRows
					computeMisestimate(&node, totalRows)
				}
			}
			if rTimeStr != "" {
				if ms, err := strconv.ParseFloat(strings.TrimSuffix(strings.ToLower(rTimeStr), "ms"), 64); err == nil {
					v := round2(ms)
					node.SelfMs = &v
					totalMsSum += v
					hasAnyMs = true
				}
			}
		}

		root.Children = append(root.Children, node)
	}

	var totalMs *float64
	if hasAnyMs {
		v := round2(totalMsSum)
		totalMs = &v
	}
	return root, totalMs
}

func mapMySQLAccessType(accessType, selType string) string {
	switch strings.ToLower(strings.TrimSpace(accessType)) {
	case "all":
		return "Table Scan (ALL)"
	case "index":
		return "Full Index Scan (index)"
	case "range":
		return "Index Range Scan"
	case "ref":
		return "Index Lookup (ref)"
	case "eq_ref":
		return "Unique Index Lookup (eq_ref)"
	case "const":
		return "Const Lookup"
	case "system":
		return "System Lookup"
	case "":
		if selType != "" {
			return selType
		}
		return "STEP"
	default:
		return accessType
	}
}

// ParseTiDBTabularPlanContext parses TiDB EXPLAIN / EXPLAIN ANALYZE tabular output with box-drawing `id` hierarchy.
func ParseTiDBTabularPlanContext(ctx context.Context, res *rawExplainResult, analyze bool) (PlanNode, *float64) {
	colIdx := make(map[string]int, len(res.Columns))
	for i, c := range res.Columns {
		colIdx[strings.ToLower(strings.TrimSpace(c))] = i
	}
	cell := func(row []string, key string) string {
		if idx, ok := colIdx[key]; ok && idx < len(row) {
			return strings.TrimSpace(row[idx])
		}
		return ""
	}

	type tidbStackItem struct {
		depth int
		b     *planNodeBuilder
	}

	var rootBuilder *planNodeBuilder
	var stack []tidbStackItem
	var totalMs *float64

	for _, r := range res.Rows {
		rawID := ""
		if idx, ok := colIdx["id"]; ok && idx < len(r) {
			rawID = r[idx]
		}
		depth, opName := parseTiDBIDDepth(rawID)
		if opName == "" {
			continue
		}

		var detParts []string
		if acc := cell(r, "access object"); acc != "" {
			detParts = append(detParts, acc)
		}
		if info := cell(r, "operator info"); info != "" {
			detParts = append(detParts, truncateRunes(info, 160))
		}
		if task := cell(r, "task"); task != "" {
			detParts = append(detParts, task)
		}

		nb := &planNodeBuilder{
			node: PlanNode{
				Op:     opName,
				Detail: strings.Join(detParts, " · "),
			},
		}
		if est, ok := parseApproxRows(cell(r, "estrows")); ok {
			nb.node.EstRows = est
		}
		if strings.Contains(strings.ToLower(opName), "tablefullscan") {
			nb.node.Tag = i18n.T(ctx, "explain.tag_full_scan")
			nb.node.TagKind = "full_scan"
		}

		if analyze {
			if act, ok := parseApproxRows(cell(r, "actrows")); ok {
				nb.node.Rows = &act
				computeMisestimate(&nb.node, act)
			}
			if execInfo := cell(r, "execution info"); execInfo != "" {
				if m := reTiDBTime.FindStringSubmatch(execInfo); len(m) >= 2 {
					if ms, ok := parseDurationMs(m[1]); ok {
						v := round2(ms)
						nb.node.SelfMs = &v
					}
				}
			}
		}

		for len(stack) > 0 && stack[len(stack)-1].depth >= depth {
			stack = stack[:len(stack)-1]
		}
		if len(stack) == 0 {
			if rootBuilder == nil {
				rootBuilder = nb
			} else {
				rootBuilder.children = append(rootBuilder.children, nb)
			}
		} else {
			parent := stack[len(stack)-1].b
			parent.children = append(parent.children, nb)
		}
		stack = append(stack, tidbStackItem{depth: depth, b: nb})
	}

	if rootBuilder == nil {
		return parseGenericTabularPlan(ctx, res), nil
	}
	root := rootBuilder.build()
	if analyze && root.SelfMs != nil {
		v := round2(*root.SelfMs)
		totalMs = &v
		convertInclusiveToSelf(&root)
	}
	return root, totalMs
}

func parseTiDBIDDepth(rawID string) (int, string) {
	depth := 0
	rest := rawID
	for len(rest) > 0 {
		r, size := utf8.DecodeRuneInString(rest)
		switch r {
		case ' ', '\t', '│', '├', '└', '─', '|', '+', '-':
			depth++
			rest = rest[size:]
		default:
			return depth, strings.TrimSpace(rest)
		}
	}
	return depth, ""
}

func parseGenericTextPlan(ctx context.Context, text string) PlanNode {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	root := PlanNode{Op: "EXPLAIN"}
	const maxChildLines = 60
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if root.Detail == "" {
			root.Detail = truncateRunes(line, 120)
		}
		if len(root.Children) < maxChildLines {
			root.Children = append(root.Children, PlanNode{
				Op:     "STEP",
				Detail: truncateRunes(line, 180),
			})
		}
	}
	if root.Detail == "" {
		root.Detail = i18n.T(ctx, "explain.empty_plan")
	}
	return root
}

func parseGenericTabularPlan(ctx context.Context, res *rawExplainResult) PlanNode {
	root := PlanNode{
		Op:       "EXPLAIN",
		Detail:   fmt.Sprintf("%d row(s)", len(res.Rows)),
		Children: make([]PlanNode, 0, len(res.Rows)),
	}
	for i, r := range res.Rows {
		var parts []string
		for cIdx, col := range res.Columns {
			if cIdx < len(r) && strings.TrimSpace(r[cIdx]) != "" {
				parts = append(parts, fmt.Sprintf("%s=%s", col, strings.TrimSpace(r[cIdx])))
			}
		}
		root.Children = append(root.Children, PlanNode{
			Op:     fmt.Sprintf("Row %d", i+1),
			Detail: strings.Join(parts, " · "),
		})
	}
	if len(root.Children) == 0 {
		root.Detail = i18n.T(ctx, "explain.empty_plan")
	}
	return root
}

func computeMisestimate(n *PlanNode, actual int64) {
	if n.EstRows > 0 && actual > 0 {
		ratio := float64(actual) / float64(n.EstRows)
		if ratio < 1 {
			ratio = 1 / ratio
		}
		if ratio >= 4 {
			n.Misestimate = int(math.Round(ratio))
		}
	}
}

func sumSelfMs(n *PlanNode) float64 {
	total := 0.0
	if n.SelfMs != nil {
		total += *n.SelfMs
	}
	for i := range n.Children {
		total += sumSelfMs(&n.Children[i])
	}
	return total
}

func parseDurationMs(s string) (float64, bool) {
	clean := strings.ReplaceAll(strings.TrimSpace(s), ",", "")
	idxs := reDurPart.FindAllStringSubmatchIndex(clean, -1)
	if len(idxs) == 0 {
		return 0, false
	}
	total := 0.0
	valid := 0
	for _, m := range idxs {
		end := m[1]
		if end < len(clean) {
			next := clean[end]
			if (next >= 'a' && next <= 'z') || (next >= 'A' && next <= 'Z') {
				continue
			}
		}
		val, err := strconv.ParseFloat(clean[m[2]:m[3]], 64)
		if err != nil {
			continue
		}
		switch strings.ToLower(clean[m[4]:m[5]]) {
		case "ns":
			total += val / 1e6
		case "us", "µs", "μs":
			total += val / 1e3
		case "ms":
			total += val
		case "s":
			total += val * 1000
		case "m":
			total += val * 60000
		}
		valid++
	}
	if valid == 0 {
		return 0, false
	}
	return total, true
}

func parseApproxRows(s string) (int64, bool) {
	clean := strings.TrimSpace(strings.ReplaceAll(s, ",", ""))
	if clean == "" {
		return 0, false
	}
	mult := 1.0
	last := clean[len(clean)-1]
	switch last {
	case 'k', 'K':
		mult = 1e3
		clean = clean[:len(clean)-1]
	case 'm', 'M':
		mult = 1e6
		clean = clean[:len(clean)-1]
	case 'b', 'B':
		mult = 1e9
		clean = clean[:len(clean)-1]
	}
	val, err := strconv.ParseFloat(strings.TrimSpace(clean), 64)
	if err != nil || math.IsNaN(val) || math.IsInf(val, 0) {
		return 0, false
	}
	return int64(math.Round(val * mult)), true
}

func truncateRunes(s string, maxLen int) string {
	if maxLen <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	return string(runes[:maxLen-1]) + "…"
}
