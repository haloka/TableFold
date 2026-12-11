package executor

import (
	"context"
	"fmt"
	"math/big"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/i18n"
)

// AggFunc identifies a supported two-phase mergeable aggregation.
type AggFunc string

const (
	AggNone  AggFunc = ""
	AggCount AggFunc = "COUNT"
	AggSum   AggFunc = "SUM"
	AggMin   AggFunc = "MIN"
	AggMax   AggFunc = "MAX"
	AggAvg   AggFunc = "AVG"
)

// AggSelectItem describes one projected item in a two-phase aggregate query.
type AggSelectItem struct {
	Alias    string
	Func     AggFunc
	InnerArg string
	SumAlias string // populated for AVG rewrite
	CntAlias string // populated for AVG rewrite
	IsGroup  bool
}

// AggPlan describes a parsed single-level aggregate query suitable for two-phase merge.
type AggPlan struct {
	Items      []AggSelectItem
	GroupCols  []string
	PushSQL    string // SQL template still containing @logical placeholder
	OrderByCol string
	OrderDesc  bool
	Limit      int
}

var (
	reSelectClause    = regexp.MustCompile(`(?is)^\s*SELECT\s+(DISTINCT\s+)?([\s\S]+?)\s+FROM\s+([\s\S]+)$`)
	reAggCall         = regexp.MustCompile(`(?is)^(COUNT|SUM|MIN|MAX|AVG)\s*\(([\s\S]+)\)$`)
	reAsAlias         = regexp.MustCompile(`(?is)^([\s\S]+?)\s+AS\s+` + "[`\"]?" + `([A-Za-z_]\w*)` + "[`\"]?" + `$`)
	reOrderByClause   = regexp.MustCompile(`(?is)\bORDER\s+BY\s+` + "[`\"]?" + `(?:\w+\.)?(\w+)` + "[`\"]?" + `(?:\s+(ASC|DESC))?`)
	reLimitComma      = regexp.MustCompile(`(?i)\bLIMIT\s+(\d+)\s*,\s*(\d+)`)
	reLimitWithOffset = regexp.MustCompile(`(?i)\bLIMIT\s+(\d+)\s+OFFSET\s+(\d+)`)
	reLimitSimple     = regexp.MustCompile(`(?i)\bLIMIT\s+(\d+)`)
	reOffsetSimple    = regexp.MustCompile(`(?i)\bOFFSET\s+(\d+)`)
	reGroupClause     = regexp.MustCompile(`(?is)\bGROUP\s+BY\s+([\s\S]+?)(?:\bHAVING\b|\bORDER\s+BY\b|\bLIMIT\b|\bOFFSET\b|;|$)`)
	reHintStrip       = regexp.MustCompile(`(?is)/\*\+\s*SHARD\s*\([^)]*\)\s*\*/`)
)

func stripLeadingComments(s string) string {
	i := 0
	n := len(s)
	for i < n {
		c := s[i]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			i++
			continue
		}
		if c == '-' && i+1 < n && s[i+1] == '-' {
			nl := strings.IndexByte(s[i:], '\n')
			if nl < 0 {
				return ""
			}
			i += nl + 1
			continue
		}
		if c == '#' && isLineStart(s, i) {
			nl := strings.IndexByte(s[i:], '\n')
			if nl < 0 {
				return ""
			}
			i += nl + 1
			continue
		}
		if c == '/' && i+1 < n && s[i+1] == '*' {
			end := strings.Index(s[i+2:], "*/")
			if end < 0 {
				return ""
			}
			i += 2 + end + 2
			continue
		}
		break
	}
	return strings.TrimSpace(s[i:])
}

// TryBuildAggPlan inspects stmtText and returns an AggPlan if it is a single-level mergeable aggregate query (English locale).
// Returns (nil, unsupportedReason) if it contains DISTINCT aggregates, HAVING, JOIN, or subqueries.
func TryBuildAggPlan(stmtText string, meta StatementMeta) (*AggPlan, string) {
	return TryBuildAggPlanContext(context.Background(), stmtText, meta)
}

// TryBuildAggPlanContext inspects stmtText and returns an AggPlan using ctx locale.
func TryBuildAggPlanContext(ctx context.Context, stmtText string, meta StatementMeta) (*AggPlan, string) {
	noHint := reHintStrip.ReplaceAllString(stmtText, "")
	clean := stripLeadingComments(strings.TrimSuffix(strings.TrimSpace(noHint), ";"))
	m := reSelectClause.FindStringSubmatch(clean)
	if len(m) < 4 {
		return nil, ""
	}
	if strings.TrimSpace(m[1]) != "" {
		return nil, i18n.T(ctx, "executor.fanout_agg_distinct")
	}
	selectListRaw := m[2]
	fromRest := m[3]

	rawItems := splitTopLevelCSV(selectListRaw)
	if len(rawItems) == 0 {
		return nil, ""
	}

	hasAnyAgg := false
	items := make([]AggSelectItem, 0, len(rawItems))
	pushExprs := make([]string, 0, len(rawItems)+2)

	for i, raw := range rawItems {
		expr := strings.TrimSpace(raw)
		alias := ""
		if am := reAsAlias.FindStringSubmatch(expr); len(am) == 3 {
			expr = strings.TrimSpace(am[1])
			alias = am[2]
		}
		if fm := reAggCall.FindStringSubmatch(expr); len(fm) == 3 {
			hasAnyAgg = true
			fn := AggFunc(strings.ToUpper(fm[1]))
			arg := strings.TrimSpace(fm[2])
			if strings.HasPrefix(strings.ToUpper(arg), "DISTINCT ") {
				return nil, i18n.T(ctx, "executor.fanout_agg_fn_distinct")
			}
			if alias == "" {
				alias = fmt.Sprintf("%s_%d", strings.ToLower(string(fn)), i)
			}
			it := AggSelectItem{Alias: alias, Func: fn, InnerArg: arg}
			if fn == AggAvg {
				it.SumAlias = fmt.Sprintf("__tf_sum_%d", i)
				it.CntAlias = fmt.Sprintf("__tf_cnt_%d", i)
				pushExprs = append(pushExprs,
					fmt.Sprintf("SUM(%s) AS %s", arg, it.SumAlias),
					fmt.Sprintf("COUNT(%s) AS %s", arg, it.CntAlias),
				)
			} else {
				pushExprs = append(pushExprs, fmt.Sprintf("%s(%s) AS %s", fn, arg, alias))
			}
			items = append(items, it)
		} else {
			if alias == "" {
				col := strings.Trim(expr, "`\"")
				if dot := strings.LastIndexByte(col, '.'); dot >= 0 {
					col = strings.Trim(col[dot+1:], "`\"")
				}
				alias = col
			}
			items = append(items, AggSelectItem{Alias: alias, IsGroup: true})
			pushExprs = append(pushExprs, fmt.Sprintf("%s AS %s", expr, alias))
		}
	}

	if !hasAnyAgg && !meta.HasGroupBy {
		return nil, ""
	}
	if meta.HasJoin || meta.HasSubquery {
		return nil, i18n.T(ctx, "executor.fanout_agg_join_subquery")
	}
	if strings.Contains(strings.ToUpper(fromRest), "HAVING") {
		return nil, i18n.T(ctx, "executor.fanout_agg_having")
	}

	// Strip trailing top-level ORDER BY / LIMIT / OFFSET safely (never truncating column names like credit_limit).
	pushRest := fromRest
	orderCol, orderDesc := extractOrderBy(fromRest)
	limitVal, _ := extractLimitOffset(fromRest, driver.DialectMySQL)
	if cut := FindTrailingOrderOrLimitOffset(fromRest, driver.DialectMySQL); cut >= 0 {
		pushRest = strings.TrimSpace(fromRest[:cut])
	}

	var groupCols []string
	if gm := reGroupClause.FindStringSubmatch(fromRest); len(gm) == 2 {
		for _, g := range splitTopLevelCSV(gm[1]) {
			col := strings.Trim(strings.TrimSpace(g), "`\"")
			if dot := strings.LastIndexByte(col, '.'); dot >= 0 {
				col = strings.Trim(col[dot+1:], "`\"")
			}
			if col != "" {
				groupCols = append(groupCols, col)
			}
		}
	}

	return &AggPlan{
		Items:      items,
		GroupCols:  groupCols,
		PushSQL:    "SELECT " + strings.Join(pushExprs, ", ") + " FROM " + pushRest,
		OrderByCol: orderCol,
		OrderDesc:  orderDesc,
		Limit:      limitVal,
	}, ""
}

// MergeAggRows executes phase-2 exact aggregation over per-shard rows returned by AggPlan.PushSQL.
func MergeAggRows(plan *AggPlan, shardRows []map[string]any) ([]driver.ResultColumn, []map[string]any) {
	type aggAcc struct {
		groupVals map[string]any
		sums      map[string]*big.Rat
		counts    map[string]int64
		mins      map[string]any
		maxs      map[string]any
		hasVal    map[string]bool
	}

	buckets := map[string]*aggAcc{}
	var order []string

	for _, row := range shardRows {
		var keyParts []string
		for _, it := range plan.Items {
			if it.IsGroup {
				keyParts = append(keyParts, fmt.Sprintf("%v", row[it.Alias]))
			}
		}
		gKey := strings.Join(keyParts, "\x00")
		acc, ok := buckets[gKey]
		if !ok {
			acc = &aggAcc{
				groupVals: map[string]any{},
				sums:      map[string]*big.Rat{},
				counts:    map[string]int64{},
				mins:      map[string]any{},
				maxs:      map[string]any{},
				hasVal:    map[string]bool{},
			}
			for _, it := range plan.Items {
				if it.IsGroup {
					acc.groupVals[it.Alias] = row[it.Alias]
				}
			}
			buckets[gKey] = acc
			order = append(order, gKey)
		}

		for _, it := range plan.Items {
			switch it.Func {
			case AggCount:
				acc.counts[it.Alias] += toInt64(row[it.Alias])
			case AggSum:
				if r, ok := toRat(row[it.Alias]); ok {
					if acc.sums[it.Alias] == nil {
						acc.sums[it.Alias] = new(big.Rat)
					}
					acc.sums[it.Alias].Add(acc.sums[it.Alias], r)
					acc.hasVal[it.Alias] = true
				}
			case AggAvg:
				if r, ok := toRat(row[it.SumAlias]); ok {
					if acc.sums[it.Alias] == nil {
						acc.sums[it.Alias] = new(big.Rat)
					}
					acc.sums[it.Alias].Add(acc.sums[it.Alias], r)
					acc.hasVal[it.Alias] = true
				}
				acc.counts[it.Alias] += toInt64(row[it.CntAlias])
			case AggMin:
				v := row[it.Alias]
				if v != nil {
					if !acc.hasVal[it.Alias] || compareAny(v, acc.mins[it.Alias]) < 0 {
						acc.mins[it.Alias] = v
						acc.hasVal[it.Alias] = true
					}
				}
			case AggMax:
				v := row[it.Alias]
				if v != nil {
					if !acc.hasVal[it.Alias] || compareAny(v, acc.maxs[it.Alias]) > 0 {
						acc.maxs[it.Alias] = v
						acc.hasVal[it.Alias] = true
					}
				}
			}
		}
	}

	cols := make([]driver.ResultColumn, 0, len(plan.Items))
	for _, it := range plan.Items {
		col := driver.ResultColumn{Name: it.Alias, Kind: driver.CellString, Type: "varchar"}
		switch it.Func {
		case AggCount:
			col.Kind = driver.CellInt
			col.Type = "bigint"
			col.Numeric = true
		case AggSum, AggAvg:
			col.Kind = driver.CellDecimal
			col.Type = "decimal"
			col.Numeric = true
			col.RawNumeric = true
		case AggMin, AggMax:
			col.Kind = driver.CellString
			col.Type = "auto"
		}
		cols = append(cols, col)
	}

	out := make([]map[string]any, 0, len(order))
	for _, k := range order {
		acc := buckets[k]
		row := make(map[string]any, len(plan.Items))
		for _, it := range plan.Items {
			switch it.Func {
			case AggNone:
				row[it.Alias] = acc.groupVals[it.Alias]
			case AggCount:
				row[it.Alias] = acc.counts[it.Alias]
			case AggSum:
				if acc.hasVal[it.Alias] {
					row[it.Alias] = formatRat(acc.sums[it.Alias])
				} else {
					row[it.Alias] = nil
				}
			case AggAvg:
				if acc.counts[it.Alias] > 0 && acc.sums[it.Alias] != nil {
					avg := new(big.Rat).Quo(acc.sums[it.Alias], big.NewRat(acc.counts[it.Alias], 1))
					row[it.Alias] = formatRat(avg)
				} else {
					row[it.Alias] = nil
				}
			case AggMin:
				if acc.hasVal[it.Alias] {
					row[it.Alias] = acc.mins[it.Alias]
				} else {
					row[it.Alias] = nil
				}
			case AggMax:
				if acc.hasVal[it.Alias] {
					row[it.Alias] = acc.maxs[it.Alias]
				} else {
					row[it.Alias] = nil
				}
			}
		}
		out = append(out, row)
	}

	if plan.OrderByCol != "" {
		sortRowsByColumn(out, plan.OrderByCol, plan.OrderDesc)
	}
	if plan.Limit > 0 && len(out) > plan.Limit {
		out = out[:plan.Limit]
	}
	return cols, out
}

// ExecuteFanout runs stmt across targetTables using a bounded Worker Pool and merges results.
func (e *Engine) ExecuteFanout(
	ctx context.Context,
	runID string,
	drv driver.DBDriver,
	schema string,
	stmt Statement,
	meta StatementMeta,
	targetTables []string,
	limit int,
	concurrency int,
) (*ResultSet, []Message, error) {
	if concurrency <= 0 {
		concurrency = 4
	}
	if concurrency > 16 {
		concurrency = 16
	}
	if len(targetTables) == 0 {
		return nil, []Message{makeMsg("warn", i18n.T(ctx, "executor.fanout_no_shards", stmt.Index+1, meta.LogicalTable), stmt.StartLine)}, nil
	}

	start := time.Now()
	logicalRe := regexp.MustCompile(regexp.QuoteMeta(meta.LogicalTable) + `\b`)
	cleanBase := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(reHintStrip.ReplaceAllString(stmt.Text, "")), ";"))

	// Handle write / DDL statements on @logical_table cleanly via ExecContext (no LIMIT appended).
	if meta.Kind != KindQuery {
		return e.executeWriteFanout(ctx, runID, drv, schema, stmt, meta, logicalRe, cleanBase, targetTables, concurrency, start)
	}

	aggPlan, unsupportedReason := TryBuildAggPlanContext(ctx, stmt.Text, meta)
	if unsupportedReason != "" {
		return nil, []Message{makeMsg("error", i18n.T(ctx, "executor.fanout_unsupported", stmt.Index+1, unsupportedReason), stmt.StartLine)}, nil
	}

	stmtLimit, stmtOffset := extractLimitOffset(cleanBase, drv.Dialect())
	perShardLimit := limit
	if perShardLimit <= 0 {
		perShardLimit = 5000
	}
	if stmtLimit > 0 && (limit <= 0 || stmtLimit < limit) {
		perShardLimit = stmtLimit
	}
	shardBaseSQL := cleanBase
	if stmtOffset > 0 {
		// Remove OFFSET from per-shard pushdown and ask each shard for up to (perShardLimit + stmtOffset) rows.
		shardBaseSQL = replaceTopLevelLimit(cleanBase, drv.Dialect(), perShardLimit+stmtOffset)
	}

	type shardRes struct {
		table string
		cols  []driver.ResultColumn
		rows  []map[string]any
		err   error
	}

	jobs := make(chan string, len(targetTables))
	for _, t := range targetTables {
		jobs <- t
	}
	close(jobs)

	results := make([]shardRes, 0, len(targetTables))
	var resMu sync.Mutex
	var wg sync.WaitGroup

	workerN := min(concurrency, len(targetTables))
	for w := 0; w < workerN; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for tbl := range jobs {
				if ctx.Err() != nil {
					return
				}
				var execSQL string
				var rowCap int
				if aggPlan != nil {
					execSQL = logicalRe.ReplaceAllString(aggPlan.PushSQL, quoteIdent(drv.Dialect(), tbl))
					rowCap = 50000
				} else {
					execSQL = logicalRe.ReplaceAllString(shardBaseSQL, quoteIdent(drv.Dialect(), tbl))
					if stmtOffset == 0 && !meta.HasLimit {
						execSQL = fmt.Sprintf("%s\nLIMIT %d", execSQL, perShardLimit)
					}
					rowCap = perShardLimit + stmtOffset
				}

				conn, backendID, err := drv.AcquireConn(ctx, schema)
				if err != nil {
					resMu.Lock()
					results = append(results, shardRes{table: tbl, err: err})
					resMu.Unlock()
					continue
				}
				e.registry.AddBackend(runID, drv, backendID)

				sqlRows, qErr := conn.QueryContext(ctx, execSQL)
				if qErr != nil {
					_ = conn.Close()
					resMu.Lock()
					results = append(results, shardRes{table: tbl, err: qErr})
					resMu.Unlock()
					continue
				}
				cols, data, _, dErr := driver.DecodeRows(sqlRows, rowCap)
				_ = sqlRows.Close()
				_ = conn.Close()

				resMu.Lock()
				results = append(results, shardRes{table: tbl, cols: cols, rows: data, err: dErr})
				resMu.Unlock()
			}
		}()
	}
	wg.Wait()

	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}

	msgs := make([]Message, 0)
	mergedRows := make([]map[string]any, 0)
	var firstCols []driver.ResultColumn
	failedShards := 0

	for _, sr := range results {
		if sr.err != nil {
			failedShards++
			if failedShards <= 3 {
				msgs = append(msgs, makeMsg("warn", i18n.T(ctx, "executor.fanout_shard_failed", sr.table, sr.err), stmt.StartLine))
			}
			continue
		}
		if len(firstCols) == 0 && len(sr.cols) > 0 {
			firstCols = sr.cols
		}
		for _, r := range sr.rows {
			if aggPlan == nil {
				r["_shard_table"] = sr.table
			}
			mergedRows = append(mergedRows, r)
		}
	}
	if failedShards == len(targetTables) {
		for i := range msgs {
			msgs[i].Level = "error"
		}
		if failedShards > 3 {
			msgs = append(msgs, makeMsg("error", i18n.T(ctx, "executor.fanout_all_failed", failedShards, failedShards-3), stmt.StartLine))
		}
		return nil, msgs, nil
	}
	if failedShards > 3 {
		msgs = append(msgs, makeMsg("warn", i18n.T(ctx, "executor.fanout_more_failed", failedShards-3), stmt.StartLine))
	}

	elapsed := time.Since(start).Milliseconds()
	if aggPlan != nil {
		cols, aggOut := MergeAggRows(aggPlan, mergedRows)
		rs := &ResultSet{
			ID:          fmt.Sprintf("rs-%d-%d", time.Now().UnixNano(), stmt.Index),
			Title:       i18n.T(ctx, "executor.result_title", stmt.Index+1),
			StmtIndex:   stmt.Index,
			StmtLine:    stmt.StartLine,
			Columns:     cols,
			Rows:        aggOut,
			HasMore:     false,
			Editable:    false,
			PrimaryKeys: []string{},
			UniqueKeys:  [][]string{},
			ShardsHit:   len(targetTables),
			DurationMs:  elapsed,
		}
		msgs = append(msgs, makeMsg("ok", i18n.T(ctx, "executor.fanout_agg_ok", stmt.Index+1, stmt.StartLine, len(aggOut), elapsed, len(targetTables)), stmt.StartLine))
		return rs, msgs, nil
	}

	// Detail fan-out merge
	orderCol, orderDesc := extractOrderBy(cleanBase)
	if orderCol != "" {
		sortRowsByColumn(mergedRows, orderCol, orderDesc)
	}
	if stmtOffset > 0 {
		if stmtOffset >= len(mergedRows) {
			mergedRows = make([]map[string]any, 0)
		} else {
			mergedRows = mergedRows[stmtOffset:]
		}
	}
	effectiveLimit := perShardLimit
	hasMore := false
	if effectiveLimit > 0 && len(mergedRows) > effectiveLimit {
		mergedRows = mergedRows[:effectiveLimit]
		hasMore = true
	}

	finalCols := make([]driver.ResultColumn, 0, len(firstCols)+1)
	finalCols = append(finalCols, driver.ResultColumn{
		Name:       "_shard_table",
		Type:       "varchar",
		Kind:       driver.CellString,
		Provenance: true,
	})
	finalCols = append(finalCols, firstCols...)

	rs := &ResultSet{
		ID:          fmt.Sprintf("rs-%d-%d", time.Now().UnixNano(), stmt.Index),
		Title:       i18n.T(ctx, "executor.result_title", stmt.Index+1),
		StmtIndex:   stmt.Index,
		StmtLine:    stmt.StartLine,
		Columns:     finalCols,
		Rows:        mergedRows,
		HasMore:     hasMore,
		SourceTable: targetTables[0],
		Editable:    !meta.HasJoin && !meta.HasGroupBy && !meta.HasDistinct && !meta.HasSubquery,
		PrimaryKeys: []string{},
		UniqueKeys:  [][]string{},
		ShardsHit:   len(targetTables),
		DurationMs:  elapsed,
	}
	msgs = append(msgs, makeMsg("ok", i18n.T(ctx, "executor.fanout_query_ok", stmt.Index+1, stmt.StartLine, len(mergedRows), elapsed, len(targetTables), workerN), stmt.StartLine))
	return rs, msgs, nil
}

// ---------- helpers ----------

func splitTopLevelCSV(s string) []string {
	var out []string
	depth := 0
	var quote byte
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '\'' || c == '"' || c == '`' {
			quote = c
			continue
		}
		if c == '(' {
			depth++
		} else if c == ')' && depth > 0 {
			depth--
		} else if c == ',' && depth == 0 {
			out = append(out, strings.TrimSpace(s[start:i]))
			start = i + 1
		}
	}
	if tail := strings.TrimSpace(s[start:]); tail != "" {
		out = append(out, tail)
	}
	return out
}

func (e *Engine) executeWriteFanout(
	ctx context.Context,
	runID string,
	drv driver.DBDriver,
	schema string,
	stmt Statement,
	meta StatementMeta,
	logicalRe *regexp.Regexp,
	cleanBase string,
	targetTables []string,
	concurrency int,
	start time.Time,
) (*ResultSet, []Message, error) {
	type writeRes struct {
		table    string
		affected int64
		err      error
	}
	jobs := make(chan string, len(targetTables))
	for _, t := range targetTables {
		jobs <- t
	}
	close(jobs)

	results := make([]writeRes, 0, len(targetTables))
	var mu sync.Mutex
	var wg sync.WaitGroup
	workerN := min(concurrency, len(targetTables))
	for w := 0; w < workerN; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for tbl := range jobs {
				if ctx.Err() != nil {
					return
				}
				execSQL := logicalRe.ReplaceAllString(cleanBase, quoteIdent(drv.Dialect(), tbl))
				conn, backendID, err := drv.AcquireConn(ctx, schema)
				if err != nil {
					mu.Lock()
					results = append(results, writeRes{table: tbl, err: err})
					mu.Unlock()
					continue
				}
				e.registry.AddBackend(runID, drv, backendID)
				res, execErr := conn.ExecContext(ctx, execSQL)
				_ = conn.Close()
				var aff int64
				if res != nil {
					aff, _ = res.RowsAffected()
				}
				mu.Lock()
				results = append(results, writeRes{table: tbl, affected: aff, err: execErr})
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}

	var msgs []Message
	var totalAffected int64
	okShards, failShards := 0, 0
	for _, r := range results {
		if r.err != nil {
			failShards++
			if failShards <= 5 {
				msgs = append(msgs, makeMsg("error", i18n.T(ctx, "executor.fanout_write_shard_failed", r.table, r.err), stmt.StartLine))
			}
		} else {
			okShards++
			totalAffected += r.affected
		}
	}
	if failShards > 5 {
		msgs = append(msgs, makeMsg("error", i18n.T(ctx, "executor.fanout_write_more_failed", failShards-5), stmt.StartLine))
	}
	level := "ok"
	if failShards > 0 {
		level = "error"
	}
	msgs = append(msgs, makeMsg(level, i18n.T(ctx, "executor.fanout_write_summary", stmt.Index+1, stmt.StartLine, len(targetTables), meta.Head, okShards, failShards, totalAffected, time.Since(start).Milliseconds()), stmt.StartLine))
	return nil, msgs, nil
}

func extractLimitOffset(sqlText string, dialect driver.Dialect) (limitVal, offsetVal int) {
	cut := FindTrailingOrderOrLimitOffset(sqlText, dialect)
	if cut < 0 || cut >= len(sqlText) {
		return 0, 0
	}
	tail := sqlText[cut:]
	if m := reLimitComma.FindStringSubmatch(tail); len(m) == 3 {
		offsetVal, _ = strconv.Atoi(m[1])
		limitVal, _ = strconv.Atoi(m[2])
		return limitVal, offsetVal
	}
	if m := reLimitWithOffset.FindStringSubmatch(tail); len(m) == 3 {
		limitVal, _ = strconv.Atoi(m[1])
		offsetVal, _ = strconv.Atoi(m[2])
		return limitVal, offsetVal
	}
	if m := reLimitSimple.FindStringSubmatch(tail); len(m) == 2 {
		limitVal, _ = strconv.Atoi(m[1])
	}
	if m := reOffsetSimple.FindStringSubmatch(tail); len(m) == 2 {
		offsetVal, _ = strconv.Atoi(m[1])
	}
	return limitVal, offsetVal
}

func replaceTopLevelLimit(sqlText string, dialect driver.Dialect, newLimit int) string {
	tokens := tokenizeWithOffsets(sqlText, dialect)
	cut := -1
	for _, tok := range tokens {
		if tok.depth != 0 {
			continue
		}
		if tok.upper == "UNION" || tok.upper == "INTERSECT" || tok.upper == "EXCEPT" {
			cut = -1
			continue
		}
		if (tok.upper == "LIMIT" || tok.upper == "OFFSET" || tok.upper == "FETCH") && cut < 0 {
			cut = tok.start
		}
	}
	if cut >= 0 && cut <= len(sqlText) {
		return fmt.Sprintf("%s\nLIMIT %d", strings.TrimSpace(sqlText[:cut]), newLimit)
	}
	return fmt.Sprintf("%s\nLIMIT %d", strings.TrimSpace(sqlText), newLimit)
}

func extractOrderBy(sql string) (string, bool) {
	m := reOrderByClause.FindStringSubmatch(sql)
	if len(m) < 2 {
		return "", false
	}
	return m[1], strings.EqualFold(m[2], "DESC")
}

func toInt64(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		return int64(x)
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		return n
	default:
		return 0
	}
}

func toRat(v any) (*big.Rat, bool) {
	if v == nil {
		return nil, false
	}
	switch x := v.(type) {
	case int64:
		return big.NewRat(x, 1), true
	case int:
		return big.NewRat(int64(x), 1), true
	case float64:
		r := new(big.Rat).SetFloat64(x)
		return r, r != nil
	case string:
		r, ok := new(big.Rat).SetString(strings.TrimSpace(x))
		return r, ok
	default:
		return nil, false
	}
}

func formatRat(r *big.Rat) string {
	if r == nil {
		return "0"
	}
	if r.IsInt() {
		return r.Num().String()
	}
	s := r.FloatString(6)
	s = strings.TrimRight(s, "0")
	s = strings.TrimRight(s, ".")
	return s
}

func compareAny(a, b any) int {
	if a == nil && b == nil {
		return 0
	}
	if a == nil {
		return 1
	}
	if b == nil {
		return -1
	}
	ra, oka := toRat(a)
	rb, okb := toRat(b)
	if oka && okb {
		return ra.Cmp(rb)
	}
	return strings.Compare(fmt.Sprintf("%v", a), fmt.Sprintf("%v", b))
}

func sortRowsByColumn(rows []map[string]any, col string, desc bool) {
	sort.SliceStable(rows, func(i, j int) bool {
		cmp := compareAny(rows[i][col], rows[j][col])
		if desc {
			return cmp > 0
		}
		return cmp < 0
	})
}
