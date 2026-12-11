package sharding

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/dop251/goja"
	"github.com/haloka/TableFold/internal/i18n"
)

// TableLookup abstracts local SQLite catalog queries for route intersection.
type TableLookup interface {
	ListTablesInGroup(ctx context.Context, groupKey string) ([]string, error)
	ListTablesByPrefix(ctx context.Context, prefix string) ([]string, error)
	TableExistsSet(ctx context.Context, candidates []string) (map[string]bool, error)
	HasSyncedTables(ctx context.Context) (bool, error)
}

// RouteResult describes resolved physical shard targets for a logical table query.
type RouteResult struct {
	TotalShards int      `json:"total"`
	HitCount    int      `json:"hits"`
	Tables      []string `json:"tables"`
	Missing     int      `json:"missing"`
	Complete    bool     `json:"complete"`
	Note        string   `json:"note,omitempty"`
}

// ResolveRoute evaluates rule against params and intersects candidates with real cached tables.
func ResolveRoute(ctx context.Context, rule Rule, params map[string]string, lookup TableLookup) (RouteResult, error) {
	groupKey := "@" + rule.LogicalTable
	var allGroup []string
	if lookup != nil {
		var err error
		allGroup, err = lookup.ListTablesInGroup(ctx, groupKey)
		if err != nil {
			return RouteResult{}, err
		}
	}
	total := len(allGroup)

	var (
		res RouteResult
		err error
	)
	switch rule.Strategy.Type {
	case StrategyMod:
		res, err = resolveMod(ctx, rule, params, lookup, allGroup, total)
	case StrategyCompositeMod:
		res, err = resolveCompositeMod(ctx, rule, params, lookup, allGroup, total)
	case StrategyDateOrPeriod:
		res, err = resolveDateOrPeriod(ctx, rule, params, lookup, allGroup, total)
	case StrategyScript:
		res, err = resolveScript(ctx, rule, params, lookup, allGroup, total)
	case StrategyTemplate:
		res, err = resolveTemplateStrategy(ctx, rule, params, lookup, allGroup, total)
	default:
		return RouteResult{}, fmt.Errorf("unsupported sharding strategy %q", rule.Strategy.Type)
	}
	if err != nil {
		return RouteResult{}, err
	}
	if res.Tables == nil {
		res.Tables = []string{}
	}
	return res, nil
}

func cleanParam(params map[string]string, key string) string {
	v := strings.TrimSpace(params[key])
	return strings.Trim(v, `'"`)
}

func resolveMod(ctx context.Context, rule Rule, params map[string]string, lookup TableLookup, allGroup []string, total int) (RouteResult, error) {
	if total == 0 {
		total = rule.Strategy.Divisor
	}
	paramName := "id"
	if len(rule.Strategy.Params) > 0 {
		paramName = rule.Strategy.Params[0]
	}
	raw := cleanParam(params, paramName)
	if raw == "" {
		return RouteResult{TotalShards: total, HitCount: total, Tables: allGroup, Complete: false}, nil
	}
	val, ok := new(big.Int).SetString(raw, 10)
	if !ok {
		return RouteResult{}, fmt.Errorf("parameter %q must be an integer, got %q", paramName, raw)
	}
	div := big.NewInt(int64(rule.Strategy.Divisor))
	rem := new(big.Int).Mod(val, div).Int64()
	if rem < 0 {
		rem += int64(rule.Strategy.Divisor)
	}
	format := rule.Strategy.Format
	if format == "" {
		format = rule.LogicalTable + "_%03d"
	}
	target := fmt.Sprintf(format, rem)
	tables, missing, err := intersectExisting(ctx, []string{target}, lookup)
	if err != nil {
		return RouteResult{}, err
	}
	return RouteResult{
		TotalShards: total,
		HitCount:    len(tables),
		Tables:      tables,
		Missing:     missing,
		Complete:    true,
		Note:        fmt.Sprintf("%s mod %d = %d", raw, rule.Strategy.Divisor, rem),
	}, nil
}

func resolveCompositeMod(ctx context.Context, rule Rule, params map[string]string, lookup TableLookup, allGroup []string, total int) (RouteResult, error) {
	if len(rule.Strategy.Params) < 2 {
		return RouteResult{}, errors.New("composite_mod requires at least 2 params [dimension, hash_key]")
	}
	dimParam, keyParam := rule.Strategy.Params[0], rule.Strategy.Params[1]
	dimVal := cleanParam(params, dimParam)
	keyRaw := cleanParam(params, keyParam)

	if dimVal == "" || keyRaw == "" {
		if dimVal == "" && keyRaw == "" && rule.Strategy.Fallback != "" && total == 0 {
			return RouteResult{TotalShards: 1, HitCount: 1, Tables: []string{rule.Strategy.Fallback}, Complete: false}, nil
		}
		return RouteResult{TotalShards: total, HitCount: total, Tables: allGroup, Complete: false}, nil
	}

	var matched *BranchRule
	for k, br := range rule.Strategy.Branches {
		for _, tok := range strings.Split(k, ",") {
			if strings.TrimSpace(tok) == dimVal {
				b := br
				matched = &b
				break
			}
		}
		if matched != nil {
			break
		}
	}
	if matched == nil {
		if rule.Strategy.Fallback != "" {
			tables, missing, err := intersectExisting(ctx, []string{rule.Strategy.Fallback}, lookup)
			if err != nil {
				return RouteResult{}, err
			}
			return RouteResult{
				TotalShards: max(total, 1),
				HitCount:    len(tables),
				Tables:      tables,
				Missing:     missing,
				Complete:    true,
				Note:        fmt.Sprintf("dimension %q fallback -> %s", dimVal, rule.Strategy.Fallback),
			}, nil
		}
		return RouteResult{}, fmt.Errorf("no composite_mod branch matched %s=%q", dimParam, dimVal)
	}

	val, ok := new(big.Int).SetString(keyRaw, 10)
	if !ok {
		return RouteResult{}, fmt.Errorf("parameter %q must be an integer, got %q", keyParam, keyRaw)
	}
	if matched.Divisor <= 0 {
		return RouteResult{}, fmt.Errorf("composite_mod branch for %s=%q has invalid divisor %d", dimParam, dimVal, matched.Divisor)
	}
	rem := new(big.Int).Mod(val, big.NewInt(int64(matched.Divisor))).Int64()
	if rem < 0 {
		rem += int64(matched.Divisor)
	}

	target := matched.Template
	if target == "" {
		target = fmt.Sprintf("%s_%s_%03d", rule.LogicalTable, dimVal, rem)
	} else {
		target = strings.ReplaceAll(target, "{{."+dimParam+"}}", dimVal)
		target = strings.ReplaceAll(target, "{{dim}}", dimVal)
		if strings.Contains(target, "%") {
			target = fmt.Sprintf(target, rem)
		} else {
			target = strings.ReplaceAll(target, "{{mod}}", fmt.Sprintf("%03d", rem))
		}
	}

	tables, missing, err := intersectExisting(ctx, []string{target}, lookup)
	if err != nil {
		return RouteResult{}, err
	}
	return RouteResult{
		TotalShards: max(total, matched.Divisor),
		HitCount:    len(tables),
		Tables:      tables,
		Missing:     missing,
		Complete:    true,
		Note:        fmt.Sprintf("%s=%s, %s mod %d = %d", dimParam, dimVal, keyRaw, matched.Divisor, rem),
	}, nil
}

func resolveDateOrPeriod(ctx context.Context, rule Rule, params map[string]string, lookup TableLookup, allGroup []string, total int) (RouteResult, error) {
	dim := cleanParam(params, "channel_id")
	if dim == "" && len(rule.Strategy.Params) > 0 {
		dim = cleanParam(params, rule.Strategy.Params[0])
	}
	period := cleanParam(params, "period")
	startStr := strings.ReplaceAll(cleanParam(params, "start_date"), "-", "")
	endStr := strings.ReplaceAll(cleanParam(params, "end_date"), "-", "")
	if endStr == "" {
		endStr = startStr
	}

	if period != "" && dim != "" {
		target := fmt.Sprintf("%s_%s_%s", rule.LogicalTable, dim, period)
		tables, missing, err := intersectExisting(ctx, []string{target}, lookup)
		if err != nil {
			return RouteResult{}, err
		}
		return RouteResult{TotalShards: max(total, 1), HitCount: len(tables), Tables: tables, Missing: missing, Complete: true}, nil
	}

	startTime, err1 := time.Parse("20060102", startStr)
	endTime, err2 := time.Parse("20060102", endStr)
	if dim == "" || err1 != nil || err2 != nil || endTime.Before(startTime) {
		return RouteResult{TotalShards: total, HitCount: total, Tables: allGroup, Complete: false}, nil
	}

	var candidates []string
	cur := startTime
	for ; !cur.After(endTime) && len(candidates) < 1000; cur = cur.AddDate(0, 0, 1) {
		candidates = append(candidates, fmt.Sprintf("%s_%s_%s", rule.LogicalTable, dim, cur.Format("20060102")))
	}
	truncated := !cur.After(endTime)
	tables, missing, err := intersectExisting(ctx, candidates, lookup)
	if err != nil {
		return RouteResult{}, err
	}
	note := i18n.T(ctx, "sharding.date_range_note", len(candidates), len(tables))
	if truncated {
		note += i18n.T(ctx, "sharding.date_range_truncated")
	}
	return RouteResult{
		TotalShards: max(total, len(tables)),
		HitCount:    len(tables),
		Tables:      tables,
		Missing:     missing,
		Complete:    !truncated,
		Note:        note,
	}, nil
}

func resolveScript(ctx context.Context, rule Rule, params map[string]string, lookup TableLookup, allGroup []string, total int) (RouteResult, error) {
	vm := goja.New()
	timer := time.AfterFunc(200*time.Millisecond, func() {
		vm.Interrupt("sharding script timeout (200ms)")
	})
	defer timer.Stop()

	// Provide controlled prefix lookup backed directly by SQLite so 60k-table scripts don't copy huge arrays.
	_ = vm.Set("matchTables", func(prefix string) []string {
		if lookup == nil {
			var filtered []string
			for _, t := range allGroup {
				if strings.HasPrefix(t, prefix) {
					filtered = append(filtered, t)
				}
			}
			return filtered
		}
		list, err := lookup.ListTablesByPrefix(ctx, prefix)
		if err != nil {
			return []string{}
		}
		return list
	})

	if _, err := vm.RunString(rule.Strategy.Code); err != nil {
		return RouteResult{}, fmt.Errorf("compile sharding script %q: %w", rule.ID, err)
	}
	routeFn, ok := goja.AssertFunction(vm.Get("route"))
	if !ok {
		return RouteResult{}, fmt.Errorf("sharding script %q must define function route(params, existingTables)", rule.ID)
	}

	paramObj := map[string]any{}
	for k := range params {
		paramObj[k] = cleanParam(params, k)
	}
	// Pass capped existing tables if group is massive; scripts can use matchTables(prefix) for 60k+ groups.
	passedTables := allGroup
	if len(passedTables) > 10000 {
		passedTables = passedTables[:10000]
	}

	resVal, err := routeFn(goja.Undefined(), vm.ToValue(paramObj), vm.ToValue(passedTables))
	if err != nil {
		return RouteResult{}, fmt.Errorf("run sharding script %q: %w", rule.ID, err)
	}

	exported := resVal.Export()
	var candidates []string
	switch arr := exported.(type) {
	case []any:
		for _, item := range arr {
			if s, ok := item.(string); ok && s != "" {
				candidates = append(candidates, s)
			}
		}
	case []string:
		candidates = append(candidates, arr...)
	default:
		return RouteResult{}, fmt.Errorf("script route() must return string[], got %T", exported)
	}

	// Deduplicate & sort deterministically.
	seen := map[string]bool{}
	uniq := make([]string, 0, len(candidates))
	for _, c := range candidates {
		if !seen[c] {
			seen[c] = true
			uniq = append(uniq, c)
		}
	}
	sort.Strings(uniq)

	tables, missing, err := intersectExisting(ctx, uniq, lookup)
	if err != nil {
		return RouteResult{}, err
	}

	complete := true
	for _, p := range rule.Strategy.Params {
		if cleanParam(params, p) == "" {
			complete = false
			break
		}
	}
	return RouteResult{
		TotalShards: max(total, len(tables)),
		HitCount:    len(tables),
		Tables:      tables,
		Missing:     missing,
		Complete:    complete || len(tables) > 0,
	}, nil
}

func intersectExisting(ctx context.Context, candidates []string, lookup TableLookup) ([]string, int, error) {
	if lookup == nil || len(candidates) == 0 {
		return candidates, 0, nil
	}
	exists, err := lookup.TableExistsSet(ctx, candidates)
	if err != nil {
		return nil, 0, err
	}
	if len(exists) == 0 {
		// Distinguish "catalog never synced" from "catalog synced and none of these candidates exist".
		if synced, serr := lookup.HasSyncedTables(ctx); serr == nil && synced {
			return []string{}, len(candidates), nil
		}
		return candidates, 0, nil
	}
	matched := make([]string, 0, len(exists))
	missing := 0
	for _, c := range candidates {
		if exists[c] {
			matched = append(matched, c)
		} else {
			missing++
		}
	}
	return matched, missing, nil
}

var (
	reHint    = regexp.MustCompile(`(?is)/\*\+\s*SHARD\s*\([^)]*\)\s*\*/`)
	reGroupBy = regexp.MustCompile(`(?i)\bGROUP\s+BY\b`)
	reSelect  = regexp.MustCompile(`(?i)^\s*SELECT\s+(DISTINCT\s+)?`)
)

// ExpandUnionAll rewrites a @logical_table query into an executable, reviewable UNION ALL statement (English locale).
func ExpandUnionAll(stmtText, logical string, tables []string, dialect string) string {
	return ExpandUnionAllWithLocale(stmtText, logical, tables, dialect, i18n.LocaleEN)
}

// ExpandUnionAllWithLocale rewrites a @logical_table query into an executable, reviewable UNION ALL statement.
func ExpandUnionAllWithLocale(stmtText, logical string, tables []string, dialect string, loc i18n.Locale) string {
	body := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(reHint.ReplaceAllString(stmtText, "")), ";"))
	if len(tables) == 0 {
		return i18n.TLocale(loc, "sharding.expand_no_shards") + body + ";\n"
	}

	hasGroup := hasTopLevelGroupBy(body)
	cut := findTrailingOrderOrLimit(body)

	inner := body
	tail := ""
	if cut >= 0 {
		inner = strings.TrimSpace(body[:cut])
		tail = strings.TrimSpace(body[cut:])
	}

	logicalRe := regexp.MustCompile(regexp.QuoteMeta(logical) + `\b`)
	q := func(ident string) string {
		if dialect == "postgres" {
			return `"` + strings.ReplaceAll(ident, `"`, `""`) + `"`
		}
		return "`" + strings.ReplaceAll(ident, "`", "``") + "`"
	}

	branches := make([]string, 0, len(tables))
	for _, tbl := range tables {
		branch := logicalRe.ReplaceAllString(inner, q(tbl))
		if !hasGroup {
			branch = reSelect.ReplaceAllStringFunc(branch, func(m string) string {
				return m + fmt.Sprintf("'%s' AS _shard_table, ", strings.ReplaceAll(tbl, "'", "''"))
			})
		}
		if tail != "" && !hasGroup {
			branch = fmt.Sprintf("(%s\n %s\n)", branch, tail)
		} else {
			branch = fmt.Sprintf("(%s\n)", branch)
		}
		lines := strings.Split(branch, "\n")
		for i := range lines {
			lines[i] = "  " + lines[i]
		}
		branches = append(branches, strings.Join(lines, "\n"))
	}

	var header strings.Builder
	header.WriteString(i18n.TLocale(loc, "sharding.expand_header", logical, len(tables)))
	if hasGroup {
		header.WriteString(i18n.TLocale(loc, "sharding.expand_groupby_note"))
	}
	fmt.Fprintf(&header, "SELECT *\nFROM (\n%s\n) AS _tf_union", strings.Join(branches, "\n  UNION ALL\n"))
	if tail != "" {
		header.WriteString("\n" + tail)
	}
	header.WriteString(";\n")
	return header.String()
}

func scanDepth0Keywords(sqlText string, fn func(word, nextWord string, pos int)) {
	n := len(sqlText)
	inSingle, inDouble, inBacktick := false, false, false
	depth := 0
	type tok struct {
		upper string
		pos   int
	}
	var toks []tok

	for i := 0; i < n; {
		c := sqlText[i]
		if inSingle {
			if c == '\'' {
				if i+1 < n && sqlText[i+1] == '\'' {
					i += 2
					continue
				}
				inSingle = false
			} else if c == '\\' && i+1 < n {
				i += 2
				continue
			}
			i++
			continue
		}
		if inDouble {
			if c == '"' {
				if i+1 < n && sqlText[i+1] == '"' {
					i += 2
					continue
				}
				inDouble = false
			}
			i++
			continue
		}
		if inBacktick {
			if c == '`' {
				if i+1 < n && sqlText[i+1] == '`' {
					i += 2
					continue
				}
				inBacktick = false
			}
			i++
			continue
		}
		if c == '-' && i+1 < n && sqlText[i+1] == '-' {
			i += 2
			for i < n && sqlText[i] != '\n' {
				i++
			}
			continue
		}
		if c == '/' && i+1 < n && sqlText[i+1] == '*' {
			i += 2
			for i+1 < n && !(sqlText[i] == '*' && sqlText[i+1] == '/') {
				i++
			}
			if i+1 < n {
				i += 2
			}
			continue
		}
		if c == '\'' {
			inSingle = true
			i++
			continue
		}
		if c == '"' {
			inDouble = true
			i++
			continue
		}
		if c == '`' {
			inBacktick = true
			i++
			continue
		}
		if c == '(' {
			depth++
			i++
			continue
		}
		if c == ')' {
			if depth > 0 {
				depth--
			}
			i++
			continue
		}
		if depth == 0 && isIdentStart(c) {
			j := i
			for j < n && isIdentPart(sqlText[j]) {
				j++
			}
			toks = append(toks, tok{upper: strings.ToUpper(sqlText[i:j]), pos: i})
			i = j
			continue
		}
		i++
	}
	for i := range toks {
		next := ""
		if i+1 < len(toks) {
			next = toks[i+1].upper
		}
		fn(toks[i].upper, next, toks[i].pos)
	}
}

func hasTopLevelGroupBy(sqlText string) bool {
	found := false
	scanDepth0Keywords(sqlText, func(word, next string, _ int) {
		if word == "GROUP" && next == "BY" {
			found = true
		}
	})
	return found
}

func findTrailingOrderOrLimit(sqlText string) int {
	cut := -1
	scanDepth0Keywords(sqlText, func(word, next string, pos int) {
		switch word {
		case "UNION", "INTERSECT", "EXCEPT":
			cut = -1
		case "ORDER":
			if next == "BY" && cut < 0 {
				cut = pos
			}
		case "LIMIT", "OFFSET", "FETCH":
			if cut < 0 {
				cut = pos
			}
		}
	})
	return cut
}
