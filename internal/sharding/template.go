package sharding

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/haloka/TableFold/internal/i18n"
)

const (
	maxDateExpansion      = 1000
	maxBucketExpansion    = 1000
	maxCartesianExpansion = 2000
)

type arithOp int

const (
	arithNone arithOp = iota
	arithMod
	arithDiv
)

type formatKind int

const (
	fmtAuto formatKind = iota
	fmtIntUnpadded
	fmtIntPadded
	fmtDate
	fmtWildcardAny
)

type dateGranularity int

const (
	granDay dateGranularity = iota
	granMonth
	granYear
)

type dateSpec struct {
	token       string
	goLayout    string
	regex       string
	granularity dateGranularity
}

var supportedDateSpecs = map[string]dateSpec{
	"yyyyMMdd":   {token: "yyyyMMdd", goLayout: "20060102", regex: `\d{8}`, granularity: granDay},
	"yyyy_MM_dd": {token: "yyyy_MM_dd", goLayout: "2006_01_02", regex: `\d{4}_\d{2}_\d{2}`, granularity: granDay},
	"yyyy-MM-dd": {token: "yyyy-MM-dd", goLayout: "2006-01-02", regex: `\d{4}-\d{2}-\d{2}`, granularity: granDay},
	"yyyyMM":     {token: "yyyyMM", goLayout: "200601", regex: `\d{6}`, granularity: granMonth},
	"yyyy_MM":    {token: "yyyy_MM", goLayout: "2006_01", regex: `\d{4}_\d{2}`, granularity: granMonth},
	"yyMMdd":     {token: "yyMMdd", goLayout: "060102", regex: `\d{6}`, granularity: granDay},
	"yyMM":       {token: "yyMM", goLayout: "0601", regex: `\d{4}`, granularity: granMonth},
	"yyyy":       {token: "yyyy", goLayout: "2006", regex: `\d{4}`, granularity: granYear},
}

type formatSpec struct {
	hasExplicit bool
	fmtKind     formatKind
	padWidth    int
	date        dateSpec
}

func (f formatSpec) segmentRegex(hasArith bool) string {
	return f.segmentRegexWithDefault(hasArith, `[^_]+`)
}

func (f formatSpec) segmentRegexWithDefault(hasArith bool, defaultTextPat string) string {
	if defaultTextPat == "" {
		defaultTextPat = `[^_]+`
	}
	switch f.fmtKind {
	case fmtIntUnpadded:
		return `\d+`
	case fmtIntPadded:
		return fmt.Sprintf(`\d{%d}`, f.padWidth)
	case fmtDate:
		return f.date.regex
	case fmtWildcardAny:
		return `.+`
	default:
		if hasArith {
			return `\d+`
		}
		return defaultTextPat
	}
}

type columnAlt struct {
	column     string
	hasSlice   bool
	sliceStart *int
	sliceEnd   *int
	op         arithOp
	divisor    int64
	fmt        formatSpec
}

func (a columnAlt) fixedSliceLen() int {
	if !a.hasSlice || a.sliceStart == nil || a.sliceEnd == nil {
		if a.hasSlice && a.sliceStart == nil && a.sliceEnd != nil && *a.sliceEnd > 0 {
			return *a.sliceEnd
		}
		return 0
	}
	if *a.sliceStart >= 0 && *a.sliceEnd > *a.sliceStart {
		return *a.sliceEnd - *a.sliceStart
	}
	return 0
}

type templatePlaceholder struct {
	raw            string
	isWildcard     bool
	alts           []columnAlt
	wildcardFmt    formatSpec
	defaultTextPat string
}

func (p templatePlaceholder) hasArith() bool {
	for _, a := range p.alts {
		if a.op != arithNone {
			return true
		}
	}
	return false
}

func (p templatePlaceholder) segmentRegex(fixedValues []string, fixedCol string) string {
	if fixedCol != "" && len(p.alts) == 1 && !p.alts[0].hasSlice && p.alts[0].op == arithNone && p.alts[0].column == fixedCol && len(fixedValues) > 0 {
		quoted := make([]string, len(fixedValues))
		for i, v := range fixedValues {
			quoted[i] = regexp.QuoteMeta(v)
		}
		if len(quoted) == 1 {
			return quoted[0]
		}
		return "(?:" + strings.Join(quoted, "|") + ")"
	}
	defPat := p.defaultTextPat
	if defPat == "" {
		defPat = `[^_]+`
	}
	if p.isWildcard {
		return p.wildcardFmt.segmentRegexWithDefault(false, defPat)
	}
	var pats []string
	seen := map[string]bool{}
	for _, alt := range p.alts {
		pat := alt.fmt.segmentRegexWithDefault(alt.op != arithNone, defPat)
		if !seen[pat] {
			seen[pat] = true
			pats = append(pats, pat)
		}
	}
	if len(pats) == 0 {
		return defPat
	}
	if len(pats) == 1 {
		return pats[0]
	}
	return "(?:" + strings.Join(pats, "|") + ")"
}

type compiledTemplate struct {
	raw          string
	expanded     string
	literals     []string // len == len(placeholders) + 1
	placeholders []templatePlaceholder
}

func (ct compiledTemplate) regexBody(fixedValues []string, fixedCol string) string {
	var b strings.Builder
	for i, ph := range ct.placeholders {
		b.WriteString(regexp.QuoteMeta(ct.literals[i]))
		b.WriteString(ph.segmentRegex(fixedValues, fixedCol))
	}
	b.WriteString(regexp.QuoteMeta(ct.literals[len(ct.placeholders)]))
	return b.String()
}

func (ct compiledTemplate) boundColumns() []string {
	var cols []string
	seen := map[string]bool{}
	for _, ph := range ct.placeholders {
		if ph.isWildcard {
			continue
		}
		for _, a := range ph.alts {
			if !seen[a.column] {
				seen[a.column] = true
				cols = append(cols, a.column)
			}
		}
	}
	return cols
}

func expandTildePrefix(logicalTable, rawTpl string) string {
	s := strings.TrimSpace(rawTpl)
	if strings.HasPrefix(s, "~") {
		return logicalTable + s[1:]
	}
	return s
}

var reColSlice = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)(?:\[\s*([+-]?\d+)?\s*:\s*([+-]?\d+)?\s*\])?$`)

func defaultKeyTextRegex(seps string) string {
	if strings.TrimSpace(seps) == "" {
		seps = ":"
	}
	var b strings.Builder
	b.WriteString("[^")
	for _, r := range seps {
		if r == '\\' || r == '^' || r == '-' || r == ']' || r == '[' {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	b.WriteString("]+")
	return b.String()
}

func parseTemplate(logicalTable, rawTpl string) (compiledTemplate, error) {
	return parseTemplateWithOptions(logicalTable, rawTpl, false, "")
}

func parseTemplateWithOptions(logicalTable, rawTpl string, keyRule bool, keySeps string) (compiledTemplate, error) {
	trimmed := strings.TrimSpace(rawTpl)
	if trimmed == "" {
		return compiledTemplate{}, errors.New("template cannot be empty")
	}
	expanded := expandTildePrefix(logicalTable, trimmed)
	defTextPat := `[^_]+`
	if keyRule {
		defTextPat = defaultKeyTextRegex(keySeps)
	}

	var literals []string
	var placeholders []templatePlaceholder
	var litBuf strings.Builder

	n := len(expanded)
	for i := 0; i < n; {
		c := expanded[i]
		if c == '}' {
			return compiledTemplate{}, fmt.Errorf("unexpected '}' in template %q", rawTpl)
		}
		if c != '{' {
			litBuf.WriteByte(c)
			i++
			continue
		}
		isHashTag := keyRule && i+1 < n && expanded[i+1] == '{'
		if isHashTag {
			litBuf.WriteByte('{')
			i++
		}
		literals = append(literals, litBuf.String())
		litBuf.Reset()

		// Scan until matching '}' outside '[...]'.
		j := i + 1
		bracketDepth := 0
		closed := false
		for j < n {
			ch := expanded[j]
			if ch == '[' {
				bracketDepth++
			} else if ch == ']' {
				if bracketDepth == 0 {
					return compiledTemplate{}, fmt.Errorf("unexpected ']' in template %q", rawTpl)
				}
				bracketDepth--
			} else if ch == '{' {
				return compiledTemplate{}, fmt.Errorf("nested '{' in template %q", rawTpl)
			} else if ch == '}' && bracketDepth == 0 {
				closed = true
				break
			}
			j++
		}
		if !closed {
			return compiledTemplate{}, fmt.Errorf("unclosed '{' in template %q", rawTpl)
		}
		inner := strings.TrimSpace(expanded[i+1 : j])
		ph, err := parsePlaceholder(inner)
		if err != nil {
			return compiledTemplate{}, fmt.Errorf("invalid placeholder {%s} in %q: %w", inner, rawTpl, err)
		}
		ph.defaultTextPat = defTextPat
		placeholders = append(placeholders, ph)
		if isHashTag {
			if j+1 >= n || expanded[j+1] != '}' {
				return compiledTemplate{}, fmt.Errorf("unclosed hash tag '{{' in template %q", rawTpl)
			}
			litBuf.WriteByte('}')
			i = j + 2
		} else {
			i = j + 1
		}
	}
	literals = append(literals, litBuf.String())

	return compiledTemplate{
		raw:          trimmed,
		expanded:     expanded,
		literals:     literals,
		placeholders: placeholders,
	}, nil
}

func parsePlaceholder(inner string) (templatePlaceholder, error) {
	if inner == "" {
		return templatePlaceholder{}, errors.New("empty placeholder")
	}

	rawAlts := splitTopLevelPipe(inner)
	ph := templatePlaceholder{raw: inner}

	if len(rawAlts) == 1 {
		exprPart, fmtPart, hasColon, err := splitAltColon(rawAlts[0])
		if err != nil {
			return templatePlaceholder{}, err
		}
		if exprPart == "*" {
			fspec, err := parseFormatSpec(fmtPart, hasColon)
			if err != nil {
				return templatePlaceholder{}, err
			}
			ph.isWildcard = true
			ph.wildcardFmt = fspec
			return ph, nil
		}
	}

	alts := make([]columnAlt, 0, len(rawAlts))
	hadOwnFmt := make([]bool, len(rawAlts))
	fmtParts := make([]string, len(rawAlts))
	for i, ra := range rawAlts {
		exprPart, fmtPart, hasColon, err := splitAltColon(ra)
		if err != nil {
			return templatePlaceholder{}, err
		}
		if exprPart == "*" {
			return templatePlaceholder{}, errors.New("wildcard '*' cannot be combined with '|'")
		}
		fspec, err := parseFormatSpec(fmtPart, hasColon)
		if err != nil {
			return templatePlaceholder{}, err
		}
		alt, err := parseColumnAlt(exprPart)
		if err != nil {
			return templatePlaceholder{}, err
		}
		alt.fmt = fspec
		alts = append(alts, alt)
		hadOwnFmt[i] = hasColon
		fmtParts[i] = fmtPart
	}

	// Right-to-left inheritance: trailing format (and trailing arithmetic op when no explicit format) applies to earlier bare alternatives.
	for i := len(alts) - 2; i >= 0; i-- {
		if !alts[i].fmt.hasExplicit && alts[i+1].fmt.hasExplicit {
			alts[i].fmt = alts[i+1].fmt
			alts[i].fmt.hasExplicit = true
			fmtParts[i] = fmtParts[i+1]
		}
		if alts[i].op == arithNone && !hadOwnFmt[i] && alts[i+1].op != arithNone &&
			alts[i].fmt.fmtKind != fmtDate && alts[i].fmt.fmtKind != fmtWildcardAny {
			alts[i].op = alts[i+1].op
			alts[i].divisor = alts[i+1].divisor
		}
	}

	for i, alt := range alts {
		if alt.op != arithNone && (alt.fmt.fmtKind == fmtDate || alt.fmt.fmtKind == fmtWildcardAny) {
			return templatePlaceholder{}, fmt.Errorf("arithmetic expression cannot use format %q", fmtParts[i])
		}
	}

	ph.alts = alts
	return ph, nil
}

func splitAltColon(raw string) (exprPart, fmtPart string, hasColon bool, err error) {
	colonPos := -1
	bDepth := 0
	for i := 0; i < len(raw); i++ {
		switch raw[i] {
		case '[':
			bDepth++
		case ']':
			if bDepth > 0 {
				bDepth--
			}
		case ':':
			if bDepth == 0 {
				if colonPos >= 0 {
					return "", "", false, errors.New("multiple ':' format separators")
				}
				colonPos = i
			}
		}
	}

	exprPart = strings.TrimSpace(raw)
	if colonPos >= 0 {
		hasColon = true
		exprPart = strings.TrimSpace(raw[:colonPos])
		fmtPart = strings.TrimSpace(raw[colonPos+1:])
		if fmtPart == "" {
			return "", "", false, errors.New("empty format after ':'")
		}
	}
	if exprPart == "" {
		return "", "", false, errors.New("missing column or expression")
	}
	return exprPart, fmtPart, hasColon, nil
}

func parseFormatSpec(fmtPart string, hasColon bool) (formatSpec, error) {
	if !hasColon {
		return formatSpec{fmtKind: fmtAuto}, nil
	}
	switch {
	case fmtPart == "*":
		return formatSpec{hasExplicit: true, fmtKind: fmtWildcardAny}, nil
	case fmtPart == "0":
		return formatSpec{hasExplicit: true, fmtKind: fmtIntUnpadded}, nil
	case isAllZeros(fmtPart):
		return formatSpec{hasExplicit: true, fmtKind: fmtIntPadded, padWidth: len(fmtPart)}, nil
	default:
		ds, ok := supportedDateSpecs[fmtPart]
		if !ok {
			return formatSpec{}, fmt.Errorf("unsupported format %q", fmtPart)
		}
		return formatSpec{hasExplicit: true, fmtKind: fmtDate, date: ds}, nil
	}
}

func isAllZeros(s string) bool {
	if len(s) < 2 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] != '0' {
			return false
		}
	}
	return true
}

func splitTopLevelPipe(s string) []string {
	var parts []string
	bDepth := 0
	start := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '[':
			bDepth++
		case ']':
			if bDepth > 0 {
				bDepth--
			}
		case '|':
			if bDepth == 0 {
				parts = append(parts, strings.TrimSpace(s[start:i]))
				start = i + 1
			}
		}
	}
	parts = append(parts, strings.TrimSpace(s[start:]))
	return parts
}

func parseColumnAlt(raw string) (columnAlt, error) {
	if raw == "" {
		return columnAlt{}, errors.New("empty column alternative")
	}
	if raw == "*" {
		return columnAlt{}, errors.New("wildcard '*' cannot be combined with '|'")
	}

	// Find top-level '%' or '/' outside '[...]'.
	opPos := -1
	var op arithOp
	bDepth := 0
	for i := 0; i < len(raw); i++ {
		switch raw[i] {
		case '[':
			bDepth++
		case ']':
			if bDepth > 0 {
				bDepth--
			}
		case '%':
			if bDepth == 0 {
				if opPos >= 0 {
					return columnAlt{}, errors.New("multiple arithmetic operators")
				}
				opPos = i
				op = arithMod
			}
		case '/':
			if bDepth == 0 {
				if opPos >= 0 {
					return columnAlt{}, errors.New("multiple arithmetic operators")
				}
				opPos = i
				op = arithDiv
			}
		}
	}

	colSpec := strings.TrimSpace(raw)
	var div int64
	if opPos >= 0 {
		colSpec = strings.TrimSpace(raw[:opPos])
		divStr := strings.TrimSpace(raw[opPos+1:])
		n, err := strconv.ParseInt(divStr, 10, 64)
		if err != nil || n <= 0 {
			return columnAlt{}, fmt.Errorf("divisor must be a positive integer, got %q", divStr)
		}
		div = n
	}

	m := reColSlice.FindStringSubmatch(colSpec)
	if len(m) != 4 {
		return columnAlt{}, fmt.Errorf("invalid column expression %q", colSpec)
	}
	alt := columnAlt{
		column:  m[1],
		op:      op,
		divisor: div,
	}
	if strings.Contains(colSpec, "[") {
		alt.hasSlice = true
		if m[2] != "" {
			v, err := strconv.Atoi(m[2])
			if err != nil {
				return columnAlt{}, fmt.Errorf("invalid slice start %q", m[2])
			}
			alt.sliceStart = &v
		}
		if m[3] != "" {
			v, err := strconv.Atoi(m[3])
			if err != nil {
				return columnAlt{}, fmt.Errorf("invalid slice end %q", m[3])
			}
			alt.sliceEnd = &v
		}
		if alt.sliceStart != nil && alt.sliceEnd != nil {
			s0, e0 := *alt.sliceStart, *alt.sliceEnd
			if (s0 >= 0 && e0 >= 0 && e0 <= s0) || (s0 < 0 && e0 < 0 && e0 <= s0) {
				return columnAlt{}, fmt.Errorf("invalid slice bounds [%d:%d]", s0, e0)
			}
		}
		if alt.sliceStart == nil && alt.sliceEnd != nil && *alt.sliceEnd == 0 {
			return columnAlt{}, errors.New("slice [:0] is always empty")
		}
	}
	return alt, nil
}

// compileTemplateStrategy populates GroupPattern, Strategy.Params, and WhereBindings for a StrategyTemplate rule.
func compileTemplateRule(r *Rule) error {
	var allTemplates []compiledTemplate
	var regexBranches []string
	var orderedParams []string
	seenParam := map[string]bool{}
	primaryParam := map[string]bool{}
	paramTypes := map[string]string{}
	paramPlaceholders := map[string]string{}
	paramHintKeys := map[string]string{}
	paramHintArgs := map[string]any{}

	recordTemplateMeta := func(ct compiledTemplate, isPrimaryBranch bool) {
		for _, ph := range ct.placeholders {
			if ph.isWildcard {
				continue
			}
			for idx, alt := range ph.alts {
				col := alt.column
				if !seenParam[col] {
					seenParam[col] = true
					orderedParams = append(orderedParams, col)
				}
				if isPrimaryBranch && idx == 0 {
					primaryParam[col] = true
				}
				vtype := inferPlaceholderValueType(alt)
				if paramTypes[col] == "" {
					paramTypes[col] = vtype
				}
				if paramPlaceholders[col] == "" {
					key, arg := inferPlaceholderHintSpec(alt)
					paramPlaceholders[col] = inferPlaceholderHintWithLocale(alt, i18n.LocaleEN)
					paramHintKeys[col] = key
					paramHintArgs[col] = arg
				}
			}
		}
	}

	if r.Strategy.Switch != "" {
		if len(r.Strategy.Cases) == 0 {
			return fmt.Errorf("rule %q: switch %q requires cases", r.ID, r.Strategy.Switch)
		}
		seenParam[r.Strategy.Switch] = true
		orderedParams = append(orderedParams, r.Strategy.Switch)
		primaryParam[r.Strategy.Switch] = true
		paramTypes[r.Strategy.Switch] = "string"

		nonDefault := 0
		for i, sc := range r.Strategy.Cases {
			ct, err := parseTemplateWithOptions(r.LogicalTable, sc.Template, r.IsKeyRule, r.KeySeparators)
			if err != nil {
				return fmt.Errorf("rule %q case[%d]: %w", r.ID, i, err)
			}
			allTemplates = append(allTemplates, ct)
			if sc.IsDefault {
				regexBranches = append(regexBranches, ct.regexBody(nil, ""))
				recordTemplateMeta(ct, false)
			} else {
				if len(sc.Keys) == 0 {
					return fmt.Errorf("rule %q case[%d]: empty case keys", r.ID, i)
				}
				nonDefault++
				regexBranches = append(regexBranches, ct.regexBody(sc.Keys, r.Strategy.Switch))
				recordTemplateMeta(ct, nonDefault == 1)
			}
		}
		if nonDefault == 0 {
			return fmt.Errorf("rule %q: switch %q requires at least one non-default case", r.ID, r.Strategy.Switch)
		}
	} else {
		if len(r.Strategy.Templates) == 0 {
			return fmt.Errorf("rule %q: template strategy requires at least one template", r.ID)
		}
		for i, rawTpl := range r.Strategy.Templates {
			ct, err := parseTemplateWithOptions(r.LogicalTable, rawTpl, r.IsKeyRule, r.KeySeparators)
			if err != nil {
				return fmt.Errorf("rule %q template[%d]: %w", r.ID, i, err)
			}
			allTemplates = append(allTemplates, ct)
			regexBranches = append(regexBranches, ct.regexBody(nil, ""))
			recordTemplateMeta(ct, i == 0)
		}
	}

	if r.GroupPattern == "" {
		if len(regexBranches) == 1 {
			r.GroupPattern = "^" + regexBranches[0] + "$"
		} else {
			r.GroupPattern = "^(?:" + strings.Join(regexBranches, "|") + ")$"
		}
	}
	if _, err := regexp.Compile(r.GroupPattern); err != nil {
		return fmt.Errorf("rule %q: generated invalid group_pattern %q: %w", r.ID, r.GroupPattern, err)
	}

	if len(r.Strategy.Params) == 0 {
		r.Strategy.Params = orderedParams
	}
	if len(r.WhereBindings) == 0 && len(orderedParams) > 0 {
		bindings := make([]WhereBinding, 0, len(orderedParams))
		for _, col := range orderedParams {
			bindings = append(bindings, WhereBinding{
				Param:       col,
				Column:      col,
				Op:          "=",
				ValueType:   paramTypes[col],
				Placeholder: paramPlaceholders[col],
				Optional:    !primaryParam[col],
				hintKey:     paramHintKeys[col],
				hintArg:     paramHintArgs[col],
			})
		}
		r.WhereBindings = bindings
	}
	return nil
}

func inferPlaceholderValueType(alt columnAlt) string {
	if alt.hasSlice {
		return "string"
	}
	if alt.fmt.fmtKind == fmtDate {
		return "date"
	}
	if alt.op != arithNone || alt.fmt.fmtKind == fmtIntUnpadded || alt.fmt.fmtKind == fmtIntPadded {
		return "number"
	}
	return "string"
}

func inferPlaceholderHint(alt columnAlt) string {
	return inferPlaceholderHintWithLocale(alt, i18n.LocaleEN)
}

func inferPlaceholderHintSpec(alt columnAlt) (string, any) {
	if alt.fmt.fmtKind == fmtDate {
		if alt.hasSlice {
			return "sharding.hint_date_prefix", alt.fmt.date.token
		}
		return "sharding.hint_date_range", alt.fmt.date.token
	}
	if alt.op == arithMod && !alt.hasSlice {
		return "sharding.hint_int_mod", alt.divisor
	}
	if alt.op == arithDiv && !alt.hasSlice {
		return "sharding.hint_int_div", alt.divisor
	}
	return "", nil
}

func inferPlaceholderHintWithLocale(alt columnAlt, loc i18n.Locale) string {
	key, arg := inferPlaceholderHintSpec(alt)
	if key == "" {
		return ""
	}
	return i18n.TLocale(loc, key, arg)
}

// ---------- Template Routing Execution ----------

type segmentEval struct {
	resolved       bool     // true when bound param was supplied and resolved cleanly (or partial LIKE prefix)
	exact          bool     // true when values is a concrete finite list of exact segment strings
	values         []string // populated when exact == true
	fallbackValues []string // truncated candidate preview when no catalog exists
	partialPrefix  string   // optional literal prefix when exact == false (e.g. LIKE '202612%' -> "202612")
	partialRegex   string   // regex matching the full segment when exact == false
	openDateCmp    func(seg string) bool
	truncated      bool
	note           string
}

func resolveTemplateStrategy(
	ctx context.Context,
	rule Rule,
	params map[string]string,
	lookup TableLookup,
	allGroup []string,
	total int,
) (RouteResult, error) {
	if rule.Strategy.Switch != "" {
		return resolveSwitchTemplates(ctx, rule, params, lookup, allGroup, total)
	}

	compiled := make([]compiledTemplate, 0, len(rule.Strategy.Templates))
	for _, rawTpl := range rule.Strategy.Templates {
		ct, err := parseTemplateWithOptions(rule.LogicalTable, rawTpl, rule.IsKeyRule, rule.KeySeparators)
		if err != nil {
			return RouteResult{}, err
		}
		compiled = append(compiled, ct)
	}
	return evaluateTemplateSet(ctx, compiled, params, lookup, allGroup, total, "", "")
}

func resolveSwitchTemplates(
	ctx context.Context,
	rule Rule,
	params map[string]string,
	lookup TableLookup,
	allGroup []string,
	total int,
) (RouteResult, error) {
	switchCol := rule.Strategy.Switch
	rawSwitch := cleanParam(params, switchCol)

	if rawSwitch == "" {
		// Check if any other bound parameter was provided.
		hasOther := false
		for _, p := range rule.Strategy.Params {
			if p != switchCol && cleanParam(params, p) != "" {
				hasOther = true
				break
			}
		}
		if !hasOther {
			return RouteResult{TotalShards: total, HitCount: total, Tables: allGroup, Complete: false}, nil
		}
		// Evaluate all branches with their respective switch values and union narrowed tables.
		var merged []string
		seen := map[string]bool{}
		totalMissing := 0
		for _, sc := range rule.Strategy.Cases {
			ct, err := parseTemplateWithOptions(rule.LogicalTable, sc.Template, rule.IsKeyRule, rule.KeySeparators)
			if err != nil {
				return RouteResult{}, err
			}
			if sc.IsDefault {
				res, err := evaluateSingleTemplate(ctx, ct, params, lookup, allGroup, "", nil)
				if err != nil {
					continue
				}
				for _, t := range res.tables {
					if !seen[t] {
						seen[t] = true
						merged = append(merged, t)
					}
				}
				totalMissing += res.missing
			} else {
				for _, key := range sc.Keys {
					subParams := cloneParamsWith(params, switchCol, key)
					res, err := evaluateSingleTemplate(ctx, ct, subParams, lookup, allGroup, switchCol, sc.Keys)
					if err != nil {
						continue
					}
					for _, t := range res.tables {
						if !seen[t] {
							seen[t] = true
							merged = append(merged, t)
						}
					}
					totalMissing += res.missing
				}
			}
		}
		sort.Strings(merged)
		return RouteResult{
			TotalShards: max(total, len(merged)),
			HitCount:    len(merged),
			Tables:      merged,
			Missing:     totalMissing,
			Complete:    false,
		}, nil
	}

	switchVals := splitPipeTokens(rawSwitch)
	var allTables []string
	seen := map[string]bool{}
	allComplete := true
	totalMissing := 0
	var notes []string

	for _, sv := range switchVals {
		var matched *SwitchCase
		var defaultCase *SwitchCase
		for i := range rule.Strategy.Cases {
			sc := &rule.Strategy.Cases[i]
			if sc.IsDefault {
				if defaultCase == nil {
					defaultCase = sc
				}
				continue
			}
			for _, k := range sc.Keys {
				if k == sv {
					matched = sc
					break
				}
			}
			if matched != nil {
				break
			}
		}
		chosen := matched
		if chosen == nil {
			if defaultCase == nil {
				return RouteResult{}, fmt.Errorf("%s", i18n.T(ctx, "sharding.switch_no_match", switchCol, sv))
			}
			chosen = defaultCase
		}

		ct, err := parseTemplateWithOptions(rule.LogicalTable, chosen.Template, rule.IsKeyRule, rule.KeySeparators)
		if err != nil {
			return RouteResult{}, err
		}
		subParams := cloneParamsWith(params, switchCol, sv)
		var fixedKeys []string
		if !chosen.IsDefault {
			fixedKeys = []string{sv}
		}
		res, err := evaluateSingleTemplate(ctx, ct, subParams, lookup, allGroup, switchCol, fixedKeys)
		if err != nil {
			return RouteResult{}, err
		}
		if !res.complete {
			allComplete = false
		}
		totalMissing += res.missing
		if res.note != "" {
			notes = append(notes, res.note)
		}
		for _, tbl := range res.tables {
			if !seen[tbl] {
				seen[tbl] = true
				allTables = append(allTables, tbl)
			}
		}
	}

	return RouteResult{
		TotalShards: max(total, len(allTables)),
		HitCount:    len(allTables),
		Tables:      allTables,
		Missing:     totalMissing,
		Complete:    allComplete,
		Note:        strings.Join(notes, " · "),
	}, nil
}

type templateEvalEntry struct {
	ct  compiledTemplate
	res singleTplResult
}

type singleTplResult struct {
	tables        []string
	missing       int
	complete      bool
	truncated     bool
	anyParamGiven bool
	note          string
}

func evaluateTemplateSet(
	ctx context.Context,
	templates []compiledTemplate,
	params map[string]string,
	lookup TableLookup,
	allGroup []string,
	total int,
	fixedCol string,
	fixedVal string,
) (RouteResult, error) {
	if len(templates) == 1 {
		var fixedKeys []string
		if fixedVal != "" {
			fixedKeys = []string{fixedVal}
		}
		res, err := evaluateSingleTemplate(ctx, templates[0], params, lookup, allGroup, fixedCol, fixedKeys)
		if err != nil {
			return RouteResult{}, err
		}
		if !res.anyParamGiven && len(templates[0].boundColumns()) > 0 {
			return RouteResult{TotalShards: total, HitCount: total, Tables: allGroup, Complete: false}, nil
		}
		return RouteResult{
			TotalShards: max(total, len(res.tables)),
			HitCount:    len(res.tables),
			Tables:      res.tables,
			Missing:     res.missing,
			Complete:    res.complete,
			Note:        res.note,
		}, nil
	}

	// Multiple templates on the same logical table (e.g. date shard + period shard, or literal + sharded):
	// 1. Keep unbound (literal / pure-wildcard) templates separate so they never suppress bound templates.
	// 2. Prefer fully satisfied non-truncated bound templates when no evaluated bound template was truncated.
	// 3. Otherwise union all evaluated results (and fall back to allGroup if no bound template received params).
	var completeEntries []templateEvalEntry
	var partialEntries []templateEvalEntry
	var unboundResults []singleTplResult
	hasBoundTemplates := false
	unboundTruncated := false
	var firstErr error

	for _, ct := range templates {
		boundCols := ct.boundColumns()
		if len(boundCols) == 0 {
			res, err := evaluateSingleTemplate(ctx, ct, params, lookup, allGroup, "", nil)
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if res.truncated {
				unboundTruncated = true
			}
			unboundResults = append(unboundResults, res)
			continue
		}

		hasBoundTemplates = true
		allProvided := true
		anyProvided := false
		for _, ph := range ct.placeholders {
			if ph.isWildcard {
				continue
			}
			phHas := false
			for _, alt := range ph.alts {
				if cleanParam(params, alt.column) != "" {
					phHas = true
					anyProvided = true
					break
				}
			}
			if !phHas {
				allProvided = false
			}
		}
		if !anyProvided {
			continue
		}
		res, err := evaluateSingleTemplate(ctx, ct, params, lookup, allGroup, "", nil)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if allProvided && res.complete && !res.truncated {
			completeEntries = append(completeEntries, templateEvalEntry{ct: ct, res: res})
		} else if res.anyParamGiven {
			partialEntries = append(partialEntries, templateEvalEntry{ct: ct, res: res})
		}
	}

	if !hasBoundTemplates {
		if len(unboundResults) > 0 {
			tables, missing, note := mergeTplResults(unboundResults)
			allOK := !unboundTruncated
			for _, r := range unboundResults {
				if !r.complete {
					allOK = false
				}
			}
			return RouteResult{
				TotalShards: max(total, len(tables)),
				HitCount:    len(tables),
				Tables:      tables,
				Missing:     missing,
				Complete:    allOK,
				Note:        note,
			}, nil
		}
		if firstErr != nil {
			return RouteResult{}, firstErr
		}
		return RouteResult{TotalShards: total, HitCount: total, Tables: allGroup, Complete: false}, nil
	}

	hasBlockingTruncation := unboundTruncated
	if !hasBlockingTruncation {
		for _, pe := range partialEntries {
			if pe.res.truncated && !isRedundantTruncatedPartial(pe, completeEntries, params) {
				hasBlockingTruncation = true
				break
			}
		}
	}

	if len(completeEntries) > 0 && !hasBlockingTruncation {
		totalCompleteTables := 0
		for _, e := range completeEntries {
			totalCompleteTables += len(e.res.tables)
		}
		allUnboundComplete := true
		for _, r := range unboundResults {
			if !r.complete || r.truncated {
				allUnboundComplete = false
			}
		}
		if totalCompleteTables > 0 || len(partialEntries) == 0 {
			merged := make([]singleTplResult, 0, len(completeEntries)+len(unboundResults))
			for _, e := range completeEntries {
				merged = append(merged, e.res)
			}
			merged = append(merged, unboundResults...)
			tables, missing, note := mergeTplResults(merged)
			return RouteResult{
				TotalShards: max(total, len(tables)),
				HitCount:    len(tables),
				Tables:      tables,
				Missing:     missing,
				Complete:    allUnboundComplete,
				Note:        note,
			}, nil
		}

		// When all complete templates hit 0 existing tables (e.g. querying a non-date room by create_time only),
		// fall back to partial templates ONLY for tables that do not conform to any complete template's scheme.
		var filteredPartial []singleTplResult
		anyFallback := false
		for _, pe := range partialEntries {
			var kept []string
			for _, tbl := range pe.res.tables {
				conforms := false
				for _, ce := range completeEntries {
					if tableConformsToTemplateScheme(tbl, ce.ct) {
						conforms = true
						break
					}
				}
				if !conforms {
					kept = append(kept, tbl)
				}
			}
			if len(kept) > 0 {
				anyFallback = true
				r := pe.res
				r.tables = kept
				r.missing = 0
				filteredPartial = append(filteredPartial, r)
			}
		}
		if anyFallback {
			merged := make([]singleTplResult, 0, len(filteredPartial)+len(unboundResults))
			merged = append(merged, filteredPartial...)
			merged = append(merged, unboundResults...)
			tables, missing, note := mergeTplResults(merged)
			return RouteResult{
				TotalShards: max(total, len(tables)),
				HitCount:    len(tables),
				Tables:      tables,
				Missing:     missing,
				Complete:    false,
				Note:        note,
			}, nil
		}

		merged := make([]singleTplResult, 0, len(completeEntries)+len(unboundResults))
		for _, e := range completeEntries {
			merged = append(merged, e.res)
		}
		merged = append(merged, unboundResults...)
		tables, missing, note := mergeTplResults(merged)
		return RouteResult{
			TotalShards: max(total, len(tables)),
			HitCount:    len(tables),
			Tables:      tables,
			Missing:     missing,
			Complete:    allUnboundComplete,
			Note:        note,
		}, nil
	}

	if len(completeEntries) > 0 || len(partialEntries) > 0 {
		merged := make([]singleTplResult, 0, len(completeEntries)+len(partialEntries)+len(unboundResults))
		for _, e := range completeEntries {
			merged = append(merged, e.res)
		}
		for _, e := range partialEntries {
			merged = append(merged, e.res)
		}
		merged = append(merged, unboundResults...)
		tables, missing, note := mergeTplResults(merged)
		return RouteResult{
			TotalShards: max(total, len(tables)),
			HitCount:    len(tables),
			Tables:      tables,
			Missing:     missing,
			Complete:    false,
			Note:        note,
		}, nil
	}
	if firstErr != nil {
		return RouteResult{}, firstErr
	}
	if len(unboundResults) > 0 {
		combined := make([]singleTplResult, 0, 1+len(unboundResults))
		combined = append(combined, singleTplResult{tables: allGroup})
		combined = append(combined, unboundResults...)
		tables, missing, note := mergeTplResults(combined)
		return RouteResult{
			TotalShards: max(total, len(tables)),
			HitCount:    len(tables),
			Tables:      tables,
			Missing:     missing,
			Complete:    false,
			Note:        note,
		}, nil
	}
	return RouteResult{TotalShards: total, HitCount: total, Tables: allGroup, Complete: false}, nil
}

func isRedundantTruncatedPartial(pe templateEvalEntry, completeEntries []templateEvalEntry, params map[string]string) bool {
	var peProvided []string
	for _, c := range pe.ct.boundColumns() {
		if cleanParam(params, c) != "" {
			peProvided = append(peProvided, c)
		}
	}
	if len(peProvided) == 0 {
		return false
	}

	for _, ce := range completeEntries {
		if len(ce.res.tables) == 0 {
			continue
		}
		ceCols := map[string]bool{}
		for _, c := range ce.ct.boundColumns() {
			ceCols[c] = true
		}
		coversAll := true
		for _, c := range peProvided {
			if !ceCols[c] {
				coversAll = false
				break
			}
		}
		if !coversAll {
			continue
		}
		allConform := true
		for _, tbl := range pe.res.tables {
			if !tableConformsToTemplateScheme(tbl, ce.ct) {
				allConform = false
				break
			}
		}
		if allConform {
			return true
		}
	}
	return false
}

func mergeTplResults(list []singleTplResult) ([]string, int, string) {
	var tables []string
	seen := map[string]bool{}
	var notes []string
	for _, r := range list {
		if r.note != "" {
			notes = append(notes, r.note)
		}
		for _, t := range r.tables {
			if !seen[t] {
				seen[t] = true
				tables = append(tables, t)
			}
		}
	}
	missing := 0
	for _, r := range list {
		if len(tables) > 0 && len(r.tables) == 0 {
			continue
		}
		missing += r.missing
	}
	sort.Strings(tables)
	return tables, missing, strings.Join(notes, " · ")
}

func tableConformsToTemplateScheme(tbl string, ct compiledTemplate) bool {
	var reBuf strings.Builder
	reBuf.WriteString("^")
	for i, ph := range ct.placeholders {
		reBuf.WriteString(regexp.QuoteMeta(ct.literals[i]))
		reBuf.WriteString("(")
		reBuf.WriteString(ph.segmentRegex(nil, ""))
		reBuf.WriteString(")")
	}
	reBuf.WriteString(regexp.QuoteMeta(ct.literals[len(ct.placeholders)]))
	reBuf.WriteString("$")

	re, err := regexp.Compile(reBuf.String())
	if err != nil {
		return false
	}
	sub := re.FindStringSubmatch(tbl)
	if len(sub) != len(ct.placeholders)+1 {
		return false
	}
	for i, ph := range ct.placeholders {
		if ph.isWildcard || len(ph.alts) == 0 {
			continue
		}
		allDate := true
		matchedDate := false
		for _, alt := range ph.alts {
			if alt.fmt.fmtKind != fmtDate {
				allDate = false
				break
			}
			if isValidCatalogDateSegment(sub[i+1], alt.fmt.date) {
				matchedDate = true
			}
		}
		if allDate && !matchedDate {
			return false
		}
	}
	return true
}

func isValidCatalogDateSegment(seg string, ds dateSpec) bool {
	if len(seg) != len(ds.goLayout) {
		return false
	}
	tm, err := time.Parse(ds.goLayout, seg)
	if err != nil {
		return false
	}
	y := tm.Year()
	return y >= 1970 && y <= 2099
}

func evaluateSingleTemplate(
	ctx context.Context,
	ct compiledTemplate,
	params map[string]string,
	lookup TableLookup,
	allGroup []string,
	fixedCol string,
	fixedKeys []string,
) (singleTplResult, error) {
	if len(ct.placeholders) == 0 {
		tables, missing, err := intersectExisting(ctx, []string{ct.literals[0]}, lookup)
		if err != nil {
			return singleTplResult{}, err
		}
		return singleTplResult{tables: tables, missing: missing, complete: true, anyParamGiven: true}, nil
	}

	evals := make([]segmentEval, len(ct.placeholders))
	matchedAlts := make([]*columnAlt, len(ct.placeholders))
	unboundOtherFmts := make([]bool, len(ct.placeholders))
	allBoundComplete := true
	allExact := true
	anyGiven := fixedCol != ""
	hasAnchorParam := fixedCol != ""
	truncated := false
	var notes []string

	for i, ph := range ct.placeholders {
		if ph.isWildcard {
			allExact = false
			evals[i] = segmentEval{
				resolved:     true,
				exact:        false,
				partialRegex: ph.segmentRegex(nil, ""),
			}
			continue
		}

		ev, given, mAlt, unboundOther, err := evalPlaceholder(ctx, ph, params, fixedCol, fixedKeys)
		if err != nil {
			return singleTplResult{}, err
		}
		if given {
			anyGiven = true
			if !unboundOther {
				hasAnchorParam = true
			}
		}
		if !ev.resolved || (!ev.exact && ev.openDateCmp == nil) {
			allBoundComplete = false
		}
		if !ev.exact {
			allExact = false
		}
		if ev.truncated {
			truncated = true
			allBoundComplete = false
		}
		if ev.note != "" {
			notes = append(notes, ev.note)
		}
		evals[i] = ev
		matchedAlts[i] = mAlt
		unboundOtherFmts[i] = unboundOther
	}

	if !anyGiven && hasBoundPlaceholder(ct) {
		return singleTplResult{tables: allGroup, complete: false, anyParamGiven: false}, nil
	}

	// Fast path: every segment resolved to exact string values -> build Cartesian candidates and intersectExisting.
	if allExact {
		candidates, cartTrunc := buildCartesianTables(ct.literals, evals)
		if cartTrunc {
			truncated = true
			allBoundComplete = false
			notes = append(notes, i18n.T(ctx, "sharding.cartesian_truncated", maxCartesianExpansion))
		}
		if !cartTrunc || (lookup == nil && len(allGroup) == 0) {
			tables, missing, err := intersectExisting(ctx, candidates, lookup)
			if err != nil {
				return singleTplResult{}, err
			}
			if len(tables) == 0 {
				if fbTables, ok := tryNonDateSchemeFallback(ctx, ct, evals, matchedAlts, unboundOtherFmts, hasAnchorParam, lookup, allGroup); ok {
					return singleTplResult{
						tables:        fbTables,
						missing:       0,
						complete:      false,
						truncated:     false,
						anyParamGiven: true,
						note:          strings.Join(notes, " · "),
					}, nil
				}
			}
			return singleTplResult{
				tables:        tables,
				missing:       missing,
				complete:      allBoundComplete && !truncated,
				truncated:     truncated,
				anyParamGiven: true,
				note:          strings.Join(notes, " · "),
			}, nil
		}
	}

	// Pattern / Prefix scan path (supports {*:0} sub-shards, partial multi-dim narrowing, LIKE '202612%', and open date bounds).
	matched, poolLen, hasOpenChecks, err := scanPartialPool(ctx, ct.literals, evals, lookup, allGroup)
	if err != nil {
		return singleTplResult{}, err
	}

	if len(matched) == 0 {
		if fbTables, ok := tryNonDateSchemeFallback(ctx, ct, evals, matchedAlts, unboundOtherFmts, hasAnchorParam, lookup, allGroup); ok {
			return singleTplResult{
				tables:        fbTables,
				missing:       0,
				complete:      false,
				truncated:     false,
				anyParamGiven: true,
				note:          strings.Join(notes, " · "),
			}, nil
		}
	}

	// Open-ended date bound requires synced catalog to be considered complete.
	if hasOpenChecks && poolLen == 0 {
		allBoundComplete = false
	}

	// No catalog available at all (dry-run preview): fall back to truncated candidate values if available.
	if lookup == nil && len(allGroup) == 0 && len(matched) == 0 && truncated {
		previewEvals := make([]segmentEval, len(evals))
		canPreview := true
		for i, ev := range evals {
			if ev.exact {
				previewEvals[i] = ev
			} else if len(ev.fallbackValues) > 0 {
				previewEvals[i] = segmentEval{exact: true, values: ev.fallbackValues}
			} else {
				canPreview = false
				break
			}
		}
		if canPreview {
			matched, _ = buildCartesianTables(ct.literals, previewEvals)
		}
	}

	return singleTplResult{
		tables:        matched,
		missing:       0,
		complete:      allBoundComplete && !truncated,
		truncated:     truncated,
		anyParamGiven: true,
		note:          strings.Join(notes, " · "),
	}, nil
}

func scanPartialPool(
	ctx context.Context,
	literals []string,
	evals []segmentEval,
	lookup TableLookup,
	allGroup []string,
) (matched []string, poolLen int, hasOpenChecks bool, err error) {
	prefixes, fullRegex, openChecks, err := buildPartialMatcher(literals, evals)
	if err != nil {
		return nil, 0, false, err
	}

	var pool []string
	if lookup != nil && len(prefixes) > 0 && len(prefixes) <= 16 && prefixes[0] != "" {
		seenPool := map[string]bool{}
		for _, pfx := range prefixes {
			list, lerr := lookup.ListTablesByPrefix(ctx, pfx)
			if lerr == nil {
				for _, t := range list {
					if !seenPool[t] {
						seenPool[t] = true
						pool = append(pool, t)
					}
				}
			}
		}
		// Fallback to allGroup if lookup had no global prefix index entries (e.g. stub without synced tables).
		if len(pool) == 0 && len(allGroup) > 0 {
			for _, t := range allGroup {
				for _, pfx := range prefixes {
					if strings.HasPrefix(t, pfx) && !seenPool[t] {
						seenPool[t] = true
						pool = append(pool, t)
					}
				}
			}
		}
	} else {
		pool = allGroup
	}

	for _, tbl := range pool {
		sub := fullRegex.FindStringSubmatch(tbl)
		if sub == nil {
			continue
		}
		ok := true
		for groupIdx, cmpFn := range openChecks {
			if groupIdx < len(sub) && !cmpFn(sub[groupIdx]) {
				ok = false
				break
			}
		}
		if ok {
			matched = append(matched, tbl)
		}
	}
	sort.Strings(matched)
	return matched, len(pool), len(openChecks) > 0, nil
}

func tryNonDateSchemeFallback(
	ctx context.Context,
	ct compiledTemplate,
	evals []segmentEval,
	matchedAlts []*columnAlt,
	unboundOtherFmts []bool,
	hasAnchorParam bool,
	lookup TableLookup,
	allGroup []string,
) ([]string, bool) {
	if !hasAnchorParam || (lookup == nil && len(allGroup) == 0) {
		return nil, false
	}
	hasRelaxable := false
	for i := range ct.placeholders {
		if unboundOtherFmts[i] && matchedAlts[i] != nil && matchedAlts[i].fmt.fmtKind == fmtDate {
			hasRelaxable = true
			break
		}
	}
	if !hasRelaxable {
		return nil, false
	}

	relaxed := make([]segmentEval, len(evals))
	copy(relaxed, evals)
	for i := range ct.placeholders {
		if unboundOtherFmts[i] && matchedAlts[i] != nil && matchedAlts[i].fmt.fmtKind == fmtDate {
			ds := matchedAlts[i].fmt.date
			relaxed[i] = segmentEval{
				resolved:     false,
				exact:        false,
				partialRegex: ct.placeholders[i].segmentRegex(nil, ""),
				openDateCmp: func(seg string) bool {
					return !isValidCatalogDateSegment(seg, ds)
				},
			}
		}
	}
	fbTables, _, _, err := scanPartialPool(ctx, ct.literals, relaxed, lookup, allGroup)
	if err != nil || len(fbTables) == 0 {
		return nil, false
	}
	return fbTables, true
}

func hasBoundPlaceholder(ct compiledTemplate) bool {
	for _, ph := range ct.placeholders {
		if !ph.isWildcard {
			return true
		}
	}
	return false
}

func buildCartesianTables(literals []string, evals []segmentEval) ([]string, bool) {
	acc := []string{literals[0]}
	truncated := false
	for i, ev := range evals {
		tailLit := literals[i+1]
		next := make([]string, 0, len(acc)*max(1, len(ev.values)))
		for _, prefix := range acc {
			for _, v := range ev.values {
				if len(next) >= maxCartesianExpansion {
					truncated = true
					break
				}
				next = append(next, prefix+v+tailLit)
			}
			if truncated {
				break
			}
		}
		acc = next
	}
	// Deduplicate while preserving deterministic order.
	seen := map[string]bool{}
	uniq := make([]string, 0, len(acc))
	for _, s := range acc {
		if !seen[s] {
			seen[s] = true
			uniq = append(uniq, s)
		}
	}
	return uniq, truncated
}

func buildPartialMatcher(literals []string, evals []segmentEval) ([]string, *regexp.Regexp, map[int]func(string) bool, error) {
	// Build longest deterministic string prefixes up to the first non-exact segment.
	prefixes := []string{literals[0]}
	prefixActive := true

	var reBuf strings.Builder
	reBuf.WriteString("^")
	reBuf.WriteString(regexp.QuoteMeta(literals[0]))

	openChecks := map[int]func(string) bool{}
	captureGroup := 0

	for i, ev := range evals {
		if ev.exact {
			quoted := make([]string, len(ev.values))
			for j, v := range ev.values {
				quoted[j] = regexp.QuoteMeta(v)
			}
			if len(quoted) == 1 {
				reBuf.WriteString(quoted[0])
			} else {
				reBuf.WriteString("(?:")
				reBuf.WriteString(strings.Join(quoted, "|"))
				reBuf.WriteString(")")
			}

			if prefixActive {
				if len(prefixes)*len(ev.values) <= 16 {
					nextPfx := make([]string, 0, len(prefixes)*len(ev.values))
					for _, p := range prefixes {
						for _, v := range ev.values {
							nextPfx = append(nextPfx, p+v+literals[i+1])
						}
					}
					prefixes = nextPfx
				} else {
					prefixActive = false
				}
			}
		} else {
			if prefixActive && ev.partialPrefix != "" {
				for j := range prefixes {
					prefixes[j] += ev.partialPrefix
				}
			}
			prefixActive = false

			if ev.openDateCmp != nil {
				captureGroup++
				reBuf.WriteString("(")
				reBuf.WriteString(ev.partialRegex)
				reBuf.WriteString(")")
				openChecks[captureGroup] = ev.openDateCmp
			} else {
				reBuf.WriteString("(?:")
				reBuf.WriteString(ev.partialRegex)
				reBuf.WriteString(")")
			}
		}
		reBuf.WriteString(regexp.QuoteMeta(literals[i+1]))
	}
	reBuf.WriteString("$")

	compiled, err := regexp.Compile(reBuf.String())
	if err != nil {
		return nil, nil, nil, err
	}
	return prefixes, compiled, openChecks, nil
}

func evalPlaceholder(ctx context.Context, ph templatePlaceholder, params map[string]string, fixedCol string, fixedKeys []string) (ev segmentEval, given bool, matchedAlt *columnAlt, hasUnboundOtherFmt bool, err error) {
	anyParam := false
	sawUnresolved := false
	var lastErr error

	for i := range ph.alts {
		alt := &ph.alts[i]
		raw := cleanParam(params, alt.column)
		if raw == "" {
			continue
		}
		anyParam = true
		cand, cerr := evalColumnAlt(ctx, *alt, raw)
		if cerr == nil && cand.resolved {
			unboundOther := false
			for j := range ph.alts {
				other := &ph.alts[j]
				if cleanParam(params, other.column) == "" && other.fmt.fmtKind != alt.fmt.fmtKind {
					unboundOther = true
					break
				}
			}
			return cand, true, alt, unboundOther, nil
		}
		if cerr != nil {
			lastErr = cerr
		} else {
			sawUnresolved = true
		}
	}

	if anyParam {
		if sawUnresolved && lastErr == nil {
			return segmentEval{
				resolved:     false,
				exact:        false,
				partialRegex: ph.segmentRegex(fixedKeys, fixedCol),
			}, true, nil, false, nil
		}
		return segmentEval{}, true, nil, false, lastErr
	}

	return segmentEval{
		resolved:     false,
		exact:        false,
		partialRegex: ph.segmentRegex(fixedKeys, fixedCol),
	}, false, nil, false, nil
}

func evalColumnAlt(ctx context.Context, alt columnAlt, raw string) (segmentEval, error) {
	tokens := splitPipeTokens(raw)
	if len(tokens) == 0 {
		return segmentEval{resolved: false, exact: false, partialRegex: alt.fmt.segmentRegex(alt.op != arithNone)}, nil
	}

	// Single LIKE prefix token (e.g. "20261207*" or "202612*").
	if len(tokens) == 1 && isPrefixWildcardToken(tokens[0]) {
		return evalPrefixWildcard(ctx, alt, strings.TrimRight(tokens[0], "*%"))
	}

	var values []string
	seen := map[string]bool{}
	truncated := false
	var notes []string

	addVal := func(v string) {
		if !seen[v] {
			seen[v] = true
			values = append(values, v)
		}
	}

	for _, tok := range tokens {
		if isPrefixWildcardToken(tok) {
			// Mixed pipe + wildcard falls back to partial regex if single; if multi, try exact slice first.
			ev, err := evalPrefixWildcard(ctx, alt, strings.TrimRight(tok, "*%"))
			if err != nil {
				return segmentEval{}, err
			}
			if !ev.exact {
				return ev, nil
			}
			for _, v := range ev.values {
				addVal(v)
			}
			continue
		}

		if strings.Contains(tok, "..") {
			loRaw, hiRaw, _ := strings.Cut(tok, "..")
			loRaw = cleanLiteralToken(loRaw)
			hiRaw = cleanLiteralToken(hiRaw)
			// Open-ended date range (e.g. WHERE created_at >= '2026-12-05').
			if (loRaw == "" || hiRaw == "") && alt.fmt.fmtKind == fmtDate && len(tokens) == 1 {
				return evalOpenDateRange(ctx, alt, loRaw, hiRaw)
			}
			if loRaw == "" || hiRaw == "" {
				return segmentEval{resolved: false, exact: false, partialRegex: alt.fmt.segmentRegex(alt.op != arithNone)}, nil
			}
			expanded, trunc, note, err := evalRangeToken(ctx, alt, loRaw, hiRaw)
			if err != nil {
				return segmentEval{}, err
			}
			if trunc {
				truncated = true
			}
			if note != "" {
				notes = append(notes, note)
			}
			for _, v := range expanded {
				addVal(v)
			}
			continue
		}

		v, note, err := evalSingleValue(ctx, alt, tok)
		if err != nil {
			return segmentEval{}, err
		}
		if note != "" && len(tokens) == 1 {
			notes = append(notes, note)
		}
		addVal(v)
	}

	if truncated {
		return segmentEval{
			resolved:       true,
			exact:          false,
			partialRegex:   alt.fmt.segmentRegex(alt.op != arithNone),
			fallbackValues: values,
			truncated:      true,
			note:           strings.Join(notes, " · "),
		}, nil
	}

	return segmentEval{
		resolved:  true,
		exact:     true,
		values:    values,
		truncated: false,
		note:      strings.Join(notes, " · "),
	}, nil
}

func evalSingleValue(ctx context.Context, alt columnAlt, tok string) (string, string, error) {
	valStr := tok
	if alt.hasSlice {
		sliced, ok := applyStringSlice(valStr, alt.sliceStart, alt.sliceEnd)
		if !ok {
			return "", "", fmt.Errorf("%s", i18n.T(ctx, "sharding.param_too_short_slice", alt.column, tok))
		}
		valStr = sliced
	}

	if alt.fmt.fmtKind == fmtDate {
		tm, err := parseFlexibleDate(valStr, alt.fixedSliceLen(), alt.fmt.date.granularity)
		if err != nil {
			return "", "", fmt.Errorf("%s", i18n.T(ctx, "sharding.param_invalid_date", alt.column, tok, alt.fmt.date.token))
		}
		return tm.Format(alt.fmt.date.goLayout), "", nil
	}

	if alt.op != arithNone {
		n, ok := new(big.Int).SetString(valStr, 10)
		if !ok {
			return "", "", fmt.Errorf("%s", i18n.T(ctx, "sharding.param_not_int", alt.column, valStr))
		}
		div := big.NewInt(alt.divisor)
		var res *big.Int
		var note string
		if alt.op == arithMod {
			res = new(big.Int).Mod(n, div)
			if res.Sign() < 0 {
				res.Add(res, div)
			}
			note = fmt.Sprintf("%s mod %d = %s", valStr, alt.divisor, res.String())
		} else {
			res = new(big.Int).Div(n, div)
			note = fmt.Sprintf("%s / %d = %s", valStr, alt.divisor, res.String())
		}
		return formatIntSegment(res, alt.fmt), note, nil
	}

	switch alt.fmt.fmtKind {
	case fmtIntUnpadded, fmtIntPadded:
		n, ok := new(big.Int).SetString(valStr, 10)
		if !ok || n.Sign() < 0 {
			return "", "", fmt.Errorf("%s", i18n.T(ctx, "sharding.param_not_nonneg_int", alt.column, valStr))
		}
		return formatIntSegment(n, alt.fmt), "", nil
	case fmtWildcardAny:
		if valStr == "" {
			return "", "", fmt.Errorf("%s", i18n.T(ctx, "sharding.param_empty", alt.column))
		}
		return valStr, "", nil
	default:
		if strings.Contains(valStr, "_") {
			return "", "", fmt.Errorf("%s", i18n.T(ctx, "sharding.param_has_underscore", alt.column, valStr))
		}
		return valStr, "", nil
	}
}

func evalRangeToken(ctx context.Context, alt columnAlt, loRaw, hiRaw string) ([]string, bool, string, error) {
	loStr, hiStr := loRaw, hiRaw
	if alt.hasSlice {
		s1, ok1 := applyStringSlice(loStr, alt.sliceStart, alt.sliceEnd)
		s2, ok2 := applyStringSlice(hiStr, alt.sliceStart, alt.sliceEnd)
		if !ok1 || !ok2 {
			return nil, false, "", fmt.Errorf("%s", i18n.T(ctx, "sharding.range_too_short_slice", alt.column, loRaw, hiRaw))
		}
		loStr, hiStr = s1, s2
	}

	if alt.fmt.fmtKind == fmtDate {
		startTm, err1 := parseFlexibleDate(loStr, alt.fixedSliceLen(), alt.fmt.date.granularity)
		endTm, err2 := parseFlexibleDate(hiStr, alt.fixedSliceLen(), alt.fmt.date.granularity)
		if err1 != nil || err2 != nil {
			return nil, false, "", fmt.Errorf("%s", i18n.T(ctx, "sharding.range_invalid_date", alt.column, loRaw, hiRaw))
		}
		startNorm := normalizeDateByGranularity(startTm, alt.fmt.date.granularity)
		endNorm := normalizeDateByGranularity(endTm, alt.fmt.date.granularity)
		if endNorm.Before(startNorm) {
			return nil, false, "", fmt.Errorf("%s", i18n.T(ctx, "sharding.range_end_before_start", alt.column, hiRaw, loRaw))
		}

		var out []string
		cur := startNorm
		for !cur.After(endNorm) && len(out) < maxDateExpansion {
			out = append(out, cur.Format(alt.fmt.date.goLayout))
			cur = stepDateByGranularity(cur, alt.fmt.date.granularity)
		}
		truncated := !cur.After(endNorm)
		note := ""
		if truncated {
			note = i18n.T(ctx, "sharding.range_date_truncated", maxDateExpansion)
		}
		return out, truncated, note, nil
	}

	// Integer division or modulo range (e.g. WHERE id BETWEEN 950000 AND 2100000).
	loInt, ok1 := new(big.Int).SetString(loStr, 10)
	hiInt, ok2 := new(big.Int).SetString(hiStr, 10)
	if !ok1 || !ok2 {
		return nil, false, "", fmt.Errorf("%s", i18n.T(ctx, "sharding.range_not_int", alt.column, loRaw, hiRaw))
	}
	if hiInt.Cmp(loInt) < 0 {
		return nil, false, "", fmt.Errorf("%s", i18n.T(ctx, "sharding.range_hi_lt_lo", alt.column, hiRaw, loRaw))
	}

	if alt.op == arithDiv {
		div := big.NewInt(alt.divisor)
		bLo := new(big.Int).Div(loInt, div)
		bHi := new(big.Int).Div(hiInt, div)
		var out []string
		one := big.NewInt(1)
		cur := new(big.Int).Set(bLo)
		for cur.Cmp(bHi) <= 0 && len(out) < maxBucketExpansion {
			out = append(out, formatIntSegment(cur, alt.fmt))
			cur.Add(cur, one)
		}
		truncated := cur.Cmp(bHi) <= 0
		note := ""
		if truncated {
			note = i18n.T(ctx, "sharding.range_bucket_truncated", maxBucketExpansion)
		}
		return out, truncated, note, nil
	}

	if alt.op == arithMod {
		div := big.NewInt(alt.divisor)
		span := new(big.Int).Sub(hiInt, loInt)
		span.Add(span, big.NewInt(1))
		if span.Cmp(div) >= 0 {
			if alt.divisor > maxBucketExpansion {
				return nil, true, i18n.T(ctx, "sharding.range_mod_truncated", maxBucketExpansion), nil
			}
			out := make([]string, 0, int(alt.divisor))
			for r := int64(0); r < alt.divisor; r++ {
				out = append(out, formatIntSegment(big.NewInt(r), alt.fmt))
			}
			return out, false, "", nil
		}
		var out []string
		one := big.NewInt(1)
		cur := new(big.Int).Set(loInt)
		for cur.Cmp(hiInt) <= 0 && len(out) < maxBucketExpansion {
			rem := new(big.Int).Mod(cur, div)
			if rem.Sign() < 0 {
				rem.Add(rem, div)
			}
			out = append(out, formatIntSegment(rem, alt.fmt))
			cur.Add(cur, one)
		}
		return out, false, "", nil
	}

	if alt.fmt.fmtKind == fmtIntUnpadded || alt.fmt.fmtKind == fmtIntPadded {
		var out []string
		one := big.NewInt(1)
		cur := new(big.Int).Set(loInt)
		for cur.Cmp(hiInt) <= 0 && len(out) < maxBucketExpansion {
			out = append(out, formatIntSegment(cur, alt.fmt))
			cur.Add(cur, one)
		}
		trunc := cur.Cmp(hiInt) <= 0
		note := ""
		if trunc {
			note = i18n.T(ctx, "sharding.range_int_truncated", maxBucketExpansion)
		}
		return out, trunc, note, nil
	}

	return nil, false, "", fmt.Errorf("%s", i18n.T(ctx, "sharding.range_unsupported", alt.column, loRaw, hiRaw))
}

func evalOpenDateRange(ctx context.Context, alt columnAlt, loRaw, hiRaw string) (segmentEval, error) {
	var loFormatted, hiFormatted string
	if loRaw != "" {
		s := loRaw
		if alt.hasSlice {
			var ok bool
			s, ok = applyStringSlice(s, alt.sliceStart, alt.sliceEnd)
			if !ok {
				return segmentEval{}, fmt.Errorf("%s", i18n.T(ctx, "sharding.param_too_short_slice", alt.column, loRaw))
			}
		}
		tm, err := parseFlexibleDate(s, alt.fixedSliceLen(), alt.fmt.date.granularity)
		if err != nil {
			return segmentEval{}, fmt.Errorf("%s", i18n.T(ctx, "sharding.bound_invalid_date", alt.column, loRaw))
		}
		loFormatted = normalizeDateByGranularity(tm, alt.fmt.date.granularity).Format(alt.fmt.date.goLayout)
	}
	if hiRaw != "" {
		s := hiRaw
		if alt.hasSlice {
			var ok bool
			s, ok = applyStringSlice(s, alt.sliceStart, alt.sliceEnd)
			if !ok {
				return segmentEval{}, fmt.Errorf("%s", i18n.T(ctx, "sharding.param_too_short_slice", alt.column, hiRaw))
			}
		}
		tm, err := parseFlexibleDate(s, alt.fixedSliceLen(), alt.fmt.date.granularity)
		if err != nil {
			return segmentEval{}, fmt.Errorf("%s", i18n.T(ctx, "sharding.bound_invalid_date", alt.column, hiRaw))
		}
		hiFormatted = normalizeDateByGranularity(tm, alt.fmt.date.granularity).Format(alt.fmt.date.goLayout)
	}

	return segmentEval{
		resolved:     true,
		exact:        false,
		partialRegex: alt.fmt.date.regex,
		openDateCmp: func(seg string) bool {
			// For 2-digit year formats all in 2000s or 4-digit year formats, lexicographic comparison matches chronological order.
			if loFormatted != "" && seg < loFormatted {
				return false
			}
			if hiFormatted != "" && seg > hiFormatted {
				return false
			}
			return true
		},
	}, nil
}

func evalPrefixWildcard(ctx context.Context, alt columnAlt, prefix string) (segmentEval, error) {
	subPrefix := prefix
	defaultRegex := alt.fmt.segmentRegex(alt.op != arithNone)
	if alt.hasSlice {
		if (alt.sliceStart != nil && *alt.sliceStart < 0) || (alt.sliceEnd != nil && *alt.sliceEnd < 0) {
			return segmentEval{resolved: false, exact: false, partialRegex: defaultRegex}, nil
		}
		rp := []rune(prefix)
		lo := 0
		if alt.sliceStart != nil {
			lo = *alt.sliceStart
		}
		if len(rp) <= lo {
			return segmentEval{resolved: false, exact: false, partialRegex: defaultRegex}, nil
		}
		if alt.sliceEnd != nil && len(rp) >= *alt.sliceEnd {
			// The fixed prefix before '%' already covers the entire slice [lo:hi]!
			exactVal, note, err := evalSingleValue(ctx, alt, string(rp[:*alt.sliceEnd]))
			if err != nil {
				return segmentEval{}, err
			}
			return segmentEval{resolved: true, exact: true, values: []string{exactVal}, note: note}, nil
		}
		subPrefix = string(rp[lo:])
	}

	if alt.op != arithNone {
		return segmentEval{resolved: false, exact: false, partialRegex: defaultRegex}, nil
	}

	if alt.fmt.fmtKind == fmtDate {
		// Check if subPrefix is already a full valid date for this target granularity.
		if tm, err := parseFlexibleDate(subPrefix, alt.fixedSliceLen(), alt.fmt.date.granularity); err == nil {
			// Verify subPrefix actually contains enough digits for the full granularity (e.g. 8 digits for yyyyMMdd, not 6 digits parsed as yyMMdd unless sliceLen==6).
			digitsOnly := stripDateSeparators(subPrefix)
			fullNeeded := 8
			if alt.fmt.date.granularity == granMonth {
				fullNeeded = 6
			} else if alt.fmt.date.granularity == granYear {
				fullNeeded = 4
			}
			if alt.fixedSliceLen() == 6 || alt.fmt.date.token == "yyMMdd" {
				fullNeeded = 6
			} else if alt.fmt.date.token == "yyMM" {
				fullNeeded = 4
			}
			if len(digitsOnly) >= fullNeeded {
				return segmentEval{resolved: true, exact: true, values: []string{tm.Format(alt.fmt.date.goLayout)}}, nil
			}
		}

		// Partial date prefix narrowing (e.g. "202612" on :yyyyMMdd -> "202612\d{2}").
		digits := stripDateSeparators(subPrefix)
		if alt.fixedSliceLen() == 6 && len(digits) == 4 && isDigits(digits) {
			// 2-digit year + 2-digit month prefix (e.g. "2612" -> "202612").
			if tm, err := time.Parse("0601", digits); err == nil {
				digits = tm.Format("200601")
			}
		}
		if outPfx, outRe, ok := partialDatePrefixRegex(alt.fmt.date, digits); ok {
			return segmentEval{
				resolved:      true,
				exact:         false,
				partialPrefix: outPfx,
				partialRegex:  outRe,
			}, nil
		}
		return segmentEval{resolved: false, exact: false, partialRegex: alt.fmt.date.regex}, nil
	}

	if subPrefix == "" {
		return segmentEval{resolved: false, exact: false, partialRegex: defaultRegex}, nil
	}
	tailRe := `[^_]*`
	switch alt.fmt.fmtKind {
	case fmtIntUnpadded:
		if !isDigits(subPrefix) {
			return segmentEval{}, fmt.Errorf("%s", i18n.T(ctx, "sharding.prefix_not_digits", alt.column, subPrefix))
		}
		tailRe = `\d*`
	case fmtIntPadded:
		if !isDigits(subPrefix) || len(subPrefix) > alt.fmt.padWidth {
			return segmentEval{}, fmt.Errorf("%s", i18n.T(ctx, "sharding.prefix_bad_width", alt.column, subPrefix, alt.fmt.padWidth))
		}
		if len(subPrefix) == alt.fmt.padWidth {
			return segmentEval{resolved: true, exact: true, values: []string{subPrefix}}, nil
		}
		tailRe = fmt.Sprintf(`\d{%d}`, alt.fmt.padWidth-len(subPrefix))
	case fmtWildcardAny:
		tailRe = `.*`
	}
	return segmentEval{
		resolved:      true,
		exact:         false,
		partialPrefix: subPrefix,
		partialRegex:  regexp.QuoteMeta(subPrefix) + tailRe,
	}, nil
}

func partialDatePrefixRegex(ds dateSpec, digits string) (prefix string, regex string, ok bool) {
	if !isDigits(digits) {
		return "", "", false
	}
	switch ds.token {
	case "yyyyMMdd":
		if len(digits) == 6 {
			if _, err := time.Parse("200601", digits); err == nil {
				return digits, digits + `\d{2}`, true
			}
		}
		if len(digits) == 4 {
			if _, err := time.Parse("2006", digits); err == nil {
				return digits, digits + `\d{4}`, true
			}
		}
	case "yyyy_MM_dd":
		if len(digits) == 6 {
			if _, err := time.Parse("200601", digits); err == nil {
				p := digits[:4] + "_" + digits[4:6] + "_"
				return p, regexp.QuoteMeta(p) + `\d{2}`, true
			}
		}
		if len(digits) == 4 {
			if _, err := time.Parse("2006", digits); err == nil {
				p := digits + "_"
				return p, regexp.QuoteMeta(p) + `\d{2}_\d{2}`, true
			}
		}
	case "yyyy-MM-dd":
		if len(digits) == 6 {
			if _, err := time.Parse("200601", digits); err == nil {
				p := digits[:4] + "-" + digits[4:6] + "-"
				return p, regexp.QuoteMeta(p) + `\d{2}`, true
			}
		}
		if len(digits) == 4 {
			if _, err := time.Parse("2006", digits); err == nil {
				p := digits + "-"
				return p, regexp.QuoteMeta(p) + `\d{2}-\d{2}`, true
			}
		}
	case "yyyyMM":
		if len(digits) == 4 {
			if _, err := time.Parse("2006", digits); err == nil {
				return digits, digits + `\d{2}`, true
			}
		}
	case "yyyy_MM":
		if len(digits) == 4 {
			if _, err := time.Parse("2006", digits); err == nil {
				p := digits + "_"
				return p, regexp.QuoteMeta(p) + `\d{2}`, true
			}
		}
	case "yyMMdd":
		if len(digits) == 6 {
			if tm, err := time.Parse("200601", digits); err == nil {
				p := tm.Format("0601")
				return p, p + `\d{2}`, true
			}
		}
		if len(digits) == 4 {
			if _, err := time.Parse("0601", digits); err == nil {
				return digits, digits + `\d{2}`, true
			}
		}
	}
	return "", "", false
}

func formatIntSegment(val *big.Int, f formatSpec) string {
	s := val.String()
	if f.fmtKind == fmtIntPadded && len(s) < f.padWidth {
		return strings.Repeat("0", f.padWidth-len(s)) + s
	}
	return s
}

func applyStringSlice(s string, startPtr, endPtr *int) (string, bool) {
	r := []rune(s)
	n := len(r)
	lo := 0
	if startPtr != nil {
		lo = *startPtr
		if lo < 0 {
			lo = n + lo
		}
	}
	hi := n
	if endPtr != nil {
		hi = *endPtr
		if hi < 0 {
			hi = n + hi
		}
	}
	if lo < 0 || hi > n || lo >= hi {
		return "", false
	}
	return string(r[lo:hi]), true
}

func parseFlexibleDate(s string, fixedSliceLen int, gran dateGranularity) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, errors.New("empty date")
	}

	// Explicit 6-char slice on a day-granularity target (e.g. issue[:6]:yyyyMMdd -> '261207').
	if fixedSliceLen == 6 && len(s) == 6 && isDigits(s) && gran == granDay {
		return time.Parse("060102", s)
	}

	// Standard YYYY-MM-DD / YYYY/MM/DD / YYYY_MM_DD (optionally followed by ' HH:MM:SS' or 'THH:MM:SS...').
	if len(s) >= 10 && isDateSep(s[4]) && isDateSep(s[7]) {
		if len(s) > 10 && !isTimeBoundary(s[10]) {
			return time.Time{}, fmt.Errorf("unexpected trailing characters in date %q", s)
		}
		ymd := s[:4] + "-" + s[5:7] + "-" + s[8:10]
		return time.Parse("2006-01-02", ymd)
	}

	// YYYY-MM / YYYY/MM / YYYY_MM for month or year granularity.
	if len(s) == 7 && isDateSep(s[4]) && (gran == granMonth || gran == granYear) {
		ym := s[:4] + "-" + s[5:7]
		return time.Parse("2006-01", ym)
	}

	if isDigits(s) {
		switch len(s) {
		case 8:
			return time.Parse("20060102", s)
		case 6:
			if gran == granMonth || gran == granYear {
				if strings.HasPrefix(s, "19") || strings.HasPrefix(s, "20") || strings.HasPrefix(s, "21") {
					if tm, err := time.Parse("200601", s); err == nil {
						return tm, nil
					}
				}
			}
			return time.Parse("060102", s)
		case 4:
			if gran == granYear {
				return time.Parse("2006", s)
			}
			if gran == granMonth {
				return time.Parse("0601", s)
			}
		}
	}

	// 14-digit compact datetime YYYYMMDDHHMMSS.
	if len(s) == 14 && isDigits(s) {
		return time.Parse("20060102150405", s)
	}

	return time.Time{}, fmt.Errorf("unrecognized date %q", s)
}

func normalizeDateByGranularity(t time.Time, gran dateGranularity) time.Time {
	switch gran {
	case granMonth:
		return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
	case granYear:
		return time.Date(t.Year(), time.January, 1, 0, 0, 0, 0, time.UTC)
	default:
		return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	}
}

func stepDateByGranularity(t time.Time, gran dateGranularity) time.Time {
	switch gran {
	case granMonth:
		return t.AddDate(0, 1, 0)
	case granYear:
		return t.AddDate(1, 0, 0)
	default:
		return t.AddDate(0, 0, 1)
	}
}

func isDateSep(b byte) bool {
	return b == '-' || b == '/' || b == '_'
}

func isTimeBoundary(b byte) bool {
	return b == ' ' || b == 'T' || b == 't'
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func stripDateSeparators(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '-' || c == '/' || c == '_' {
			continue
		}
		if c == ' ' || c == 'T' || c == 't' {
			break
		}
		b.WriteByte(c)
	}
	return b.String()
}

func splitPipeTokens(raw string) []string {
	parts := strings.Split(raw, "|")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		c := cleanLiteralToken(p)
		if c != "" {
			out = append(out, c)
		}
	}
	return out
}

func cleanLiteralToken(s string) string {
	return strings.Trim(strings.TrimSpace(s), `'"`)
}

func isPrefixWildcardToken(tok string) bool {
	return len(tok) > 1 && (strings.HasSuffix(tok, "*") || strings.HasSuffix(tok, "%"))
}

func cloneParamsWith(src map[string]string, key, val string) map[string]string {
	out := make(map[string]string, len(src)+1)
	for k, v := range src {
		out[k] = v
	}
	out[key] = val
	return out
}
