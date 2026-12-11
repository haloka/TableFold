package sharding

import (
	"regexp"
	"strings"
)

const sqlSingleLitPat = `(?:'((?:''|\\.|[^'\\])*)'|"((?:""|[^"])*)"|([+-]?\d+(?:\.\d+)?))`

var reSingleSQLLiteral = regexp.MustCompile(`^\s*` + sqlSingleLitPat + `\s*$`)

// ExtractParamsFromWhere inspects top-level WHERE conjuncts in stmtSQL and extracts literal values
// matching the rule's WhereBindings (or strategy.params). Supports =, IN (...), BETWEEN ... AND ...,
// paired/open >= > <= < range bounds, and prefix LIKE 'abc%'. Subqueries, comments, parenthesized ORs,
// and statements with top-level OR / NOT are safely ignored so no valid shard is ever dropped.
func ExtractParamsFromWhere(stmtSQL string, rule Rule) map[string]string {
	whereClause := extractTopLevelWhere(stmtSQL)
	if whereClause == "" {
		return nil
	}
	conjuncts, ok := splitSafeAndConjuncts(whereClause)
	if !ok || len(conjuncts) == 0 {
		return nil
	}
	bindings := rule.EffectiveWhereBindings()
	if len(bindings) == 0 {
		return nil
	}

	out := make(map[string]string)
	for _, b := range bindings {
		col := b.Column
		if col == "" {
			col = b.Param
		}
		op := strings.TrimSpace(b.Op)
		if op == "" {
			op = "="
		}

		if op != "=" {
			if val := extractExplicitOp(conjuncts, col, op); val != "" {
				out[b.Param] = val
			}
			continue
		}

		if rule.Strategy.Type != StrategyTemplate {
			if val := extractExactEqualityForV1(conjuncts, col); val != "" {
				out[b.Param] = val
			}
			continue
		}

		if val := extractRichColumnPredicate(conjuncts, col, b.ValueType); val != "" {
			out[b.Param] = val
		}
	}
	return out
}

func colPrefixPattern(col string) string {
	q := regexp.QuoteMeta(col)
	return `(?i)^\s*(?:[A-Za-z_][A-Za-z0-9_]*\.)?(?:` + "`" + q + "`" + `|"` + q + `"|` + q + `\b)`
}

func extractExplicitOp(conjuncts []string, col, op string) string {
	prefix := colPrefixPattern(col)
	reOp, err := regexp.Compile(prefix + `\s*` + regexp.QuoteMeta(op) + `\s*` + sqlSingleLitPat + `\s*$`)
	if err == nil {
		for _, conj := range conjuncts {
			if m := reOp.FindStringSubmatch(conj); len(m) == 4 {
				if v := decodeMatchedLiteral(m[1], m[2], m[3]); v != "" {
					return v
				}
			}
		}
	}
	if op == ">=" || op == "<=" {
		reBetween, berr := regexp.Compile(prefix + `\s+(?i:BETWEEN)\s+` + sqlSingleLitPat + `\s+(?i:AND)\s+` + sqlSingleLitPat + `\s*$`)
		if berr == nil {
			for _, conj := range conjuncts {
				if m := reBetween.FindStringSubmatch(conj); len(m) == 7 {
					if op == ">=" {
						return decodeMatchedLiteral(m[1], m[2], m[3])
					}
					return decodeMatchedLiteral(m[4], m[5], m[6])
				}
			}
		}
	}
	return ""
}

func extractExactEqualityForV1(conjuncts []string, col string) string {
	if val := extractExplicitOp(conjuncts, col, "="); val != "" {
		return val
	}
	prefix := colPrefixPattern(col)
	reIn := regexp.MustCompile(prefix + `\s+(?i:IN)\s*\(([^()]*)\)\s*$`)
	for _, conj := range conjuncts {
		if m := reIn.FindStringSubmatch(conj); len(m) == 2 {
			if joined, ok := parsePureLiteralList(m[1]); ok && joined != "" && !strings.Contains(joined, "|") {
				return joined
			}
		}
	}
	return ""
}

func extractRichColumnPredicate(conjuncts []string, col, valueType string) string {
	prefix := colPrefixPattern(col)
	reEq := regexp.MustCompile(prefix + `\s*=\s*` + sqlSingleLitPat + `\s*$`)
	reIn := regexp.MustCompile(prefix + `\s+(?i:IN)\s*\(([^()]*)\)\s*$`)
	reBetween := regexp.MustCompile(prefix + `\s+(?i:BETWEEN)\s+` + sqlSingleLitPat + `\s+(?i:AND)\s+` + sqlSingleLitPat + `\s*$`)
	reGe := regexp.MustCompile(prefix + `\s*>=\s*` + sqlSingleLitPat + `\s*$`)
	reGt := regexp.MustCompile(prefix + `\s*>\s*` + sqlSingleLitPat + `\s*$`)
	reLe := regexp.MustCompile(prefix + `\s*<=\s*` + sqlSingleLitPat + `\s*$`)
	reLt := regexp.MustCompile(prefix + `\s*<\s*` + sqlSingleLitPat + `\s*$`)
	reLike := regexp.MustCompile(prefix + `\s+(?i:I?LIKE)\s+` + sqlSingleLitPat + `\s*$`)

	var (
		exactVal string
		inVal    string
		lowerVal string
		upperVal string
		likeVal  string
	)

	for _, conj := range conjuncts {
		if m := reEq.FindStringSubmatch(conj); len(m) == 4 {
			if v := decodeMatchedLiteral(m[1], m[2], m[3]); v != "" {
				exactVal = v
				break
			}
		}
		if m := reIn.FindStringSubmatch(conj); len(m) == 2 {
			if joined, ok := parsePureLiteralList(m[1]); ok && joined != "" {
				inVal = joined
				continue
			}
		}
		if m := reBetween.FindStringSubmatch(conj); len(m) == 7 {
			lo := decodeMatchedLiteral(m[1], m[2], m[3])
			hi := decodeMatchedLiteral(m[4], m[5], m[6])
			if lo != "" && hi != "" {
				lowerVal = lo
				upperVal = hi
				continue
			}
		}
		if m := reGe.FindStringSubmatch(conj); len(m) == 4 {
			if v := decodeMatchedLiteral(m[1], m[2], m[3]); v != "" {
				lowerVal = v
				continue
			}
		}
		if m := reGt.FindStringSubmatch(conj); len(m) == 4 {
			if v := decodeMatchedLiteral(m[1], m[2], m[3]); v != "" && lowerVal == "" {
				lowerVal = v
				continue
			}
		}
		if m := reLe.FindStringSubmatch(conj); len(m) == 4 {
			if v := decodeMatchedLiteral(m[1], m[2], m[3]); v != "" {
				upperVal = v
				continue
			}
		}
		if m := reLt.FindStringSubmatch(conj); len(m) == 4 {
			if v := decodeMatchedLiteral(m[1], m[2], m[3]); v != "" && upperVal == "" {
				upperVal = v
				continue
			}
		}
		if m := reLike.FindStringSubmatch(conj); len(m) == 4 {
			// LIKE requires a string pattern (not unquoted numeric).
			if m[1] != "" || m[2] != "" {
				pat := decodeMatchedLiteral(m[1], m[2], "")
				if lv := extractLikePrefixValue(pat); lv != "" {
					likeVal = lv
				}
			}
		}
	}

	if exactVal != "" {
		return exactVal
	}
	if inVal != "" {
		return inVal
	}
	if lowerVal != "" && upperVal != "" {
		return lowerVal + ".." + upperVal
	}
	if (lowerVal != "" || upperVal != "") && valueType == "date" {
		return lowerVal + ".." + upperVal
	}
	if likeVal != "" {
		return likeVal
	}
	return ""
}

func decodeMatchedLiteral(singleQ, doubleQ, num string) string {
	if singleQ != "" {
		s := strings.ReplaceAll(singleQ, "''", "'")
		s = strings.ReplaceAll(s, `\'`, "'")
		s = strings.ReplaceAll(s, `\\`, `\`)
		return strings.TrimSpace(s)
	}
	if doubleQ != "" {
		s := strings.ReplaceAll(doubleQ, `""`, `"`)
		return strings.TrimSpace(s)
	}
	return strings.TrimSpace(num)
}

func parsePureLiteralList(body string) (string, bool) {
	items := splitTopLevelCSV(body)
	if len(items) == 0 {
		return "", false
	}
	var vals []string
	seen := map[string]bool{}
	for _, item := range items {
		m := reSingleSQLLiteral.FindStringSubmatch(item)
		if len(m) != 4 {
			return "", false
		}
		v := decodeMatchedLiteral(m[1], m[2], m[3])
		if v == "" {
			return "", false
		}
		if !seen[v] {
			seen[v] = true
			vals = append(vals, v)
		}
	}
	return strings.Join(vals, "|"), true
}

func splitTopLevelCSV(s string) []string {
	var out []string
	inSingle, inDouble := false, false
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inSingle {
			if c == '\'' {
				if i+1 < len(s) && s[i+1] == '\'' {
					i++
					continue
				}
				inSingle = false
			} else if c == '\\' && i+1 < len(s) {
				i++
			}
			continue
		}
		if inDouble {
			if c == '"' {
				if i+1 < len(s) && s[i+1] == '"' {
					i++
					continue
				}
				inDouble = false
			}
			continue
		}
		switch c {
		case '\'':
			inSingle = true
		case '"':
			inDouble = true
		case ',':
			out = append(out, strings.TrimSpace(s[start:i]))
			start = i + 1
		}
	}
	tail := strings.TrimSpace(s[start:])
	if tail != "" || len(out) > 0 {
		out = append(out, tail)
	}
	return out
}

func extractLikePrefixValue(pat string) string {
	if pat == "" {
		return ""
	}
	var prefix strings.Builder
	hasWildcard := false
	for i := 0; i < len(pat); i++ {
		c := pat[i]
		if c == '\\' && i+1 < len(pat) && (pat[i+1] == '%' || pat[i+1] == '_' || pat[i+1] == '\\') {
			prefix.WriteByte(pat[i+1])
			i++
			continue
		}
		if c == '%' || c == '_' {
			hasWildcard = true
			break
		}
		prefix.WriteByte(c)
	}
	if !hasWildcard {
		return prefix.String()
	}
	if prefix.Len() == 0 {
		return ""
	}
	return prefix.String() + "*"
}

// MergeParams combines explicit /*+ SHARD(...) */ hint parameters with WHERE-extracted parameters.
// Non-empty explicit hint parameters take precedence over WHERE-extracted values.
func MergeParams(hintParams, whereParams map[string]string) map[string]string {
	merged := make(map[string]string, len(hintParams)+len(whereParams))
	for k, v := range whereParams {
		if strings.TrimSpace(v) != "" {
			merged[k] = strings.TrimSpace(v)
		}
	}
	for k, v := range hintParams {
		if strings.TrimSpace(v) != "" {
			merged[k] = strings.TrimSpace(v)
		}
	}
	return merged
}

// splitSafeAndConjuncts splits a top-level WHERE clause along depth-0 AND boundaries (preserving BETWEEN ... AND ...).
// Returns (nil, false) if any top-level OR or boolean NOT appears (which could drop valid shards),
// keeps depth-1 literals so `col IN ('a', 'b')` works while nested parens/subqueries cannot pollute conjuncts.
func splitSafeAndConjuncts(whereClause string) ([]string, bool) {
	var conjuncts []string
	var cur strings.Builder
	n := len(whereClause)
	inSingle, inDouble, inBacktick := false, false, false
	depth := 0
	prevWord := ""
	inBetween := false

	flush := func() {
		s := strings.TrimSpace(cur.String())
		cur.Reset()
		if s != "" {
			conjuncts = append(conjuncts, s)
		}
		prevWord = ""
		inBetween = false
	}

	for i := 0; i < n; {
		c := whereClause[i]
		if inSingle {
			if depth <= 1 {
				cur.WriteByte(c)
			}
			if c == '\'' {
				if i+1 < n && whereClause[i+1] == '\'' {
					if depth <= 1 {
						cur.WriteByte('\'')
					}
					i += 2
					continue
				}
				inSingle = false
			} else if c == '\\' && i+1 < n {
				if depth <= 1 {
					cur.WriteByte(whereClause[i+1])
				}
				i += 2
				continue
			}
			i++
			continue
		}
		if inDouble {
			if depth <= 1 {
				cur.WriteByte(c)
			}
			if c == '"' {
				if i+1 < n && whereClause[i+1] == '"' {
					if depth <= 1 {
						cur.WriteByte('"')
					}
					i += 2
					continue
				}
				inDouble = false
			}
			i++
			continue
		}
		if inBacktick {
			if depth <= 1 {
				cur.WriteByte(c)
			}
			if c == '`' {
				if i+1 < n && whereClause[i+1] == '`' {
					if depth <= 1 {
						cur.WriteByte('`')
					}
					i += 2
					continue
				}
				inBacktick = false
			}
			i++
			continue
		}

		if c == '\'' {
			inSingle = true
			if depth <= 1 {
				cur.WriteByte(c)
			}
			i++
			continue
		}
		if c == '"' {
			inDouble = true
			if depth <= 1 {
				cur.WriteByte(c)
			}
			i++
			continue
		}
		if c == '`' {
			inBacktick = true
			if depth <= 1 {
				cur.WriteByte(c)
			}
			i++
			continue
		}
		if c == '(' {
			if depth == 0 {
				cur.WriteString(" (")
			} else if depth == 1 {
				// Mark nested parens inside depth 1 so parsePureLiteralList rejects nested expressions/subqueries.
				cur.WriteString(" (")
			}
			depth++
			i++
			continue
		}
		if c == ')' {
			if depth > 0 {
				depth--
				if depth <= 1 {
					cur.WriteString(") ")
				}
			}
			i++
			continue
		}

		if depth > 1 {
			i++
			continue
		}
		if depth == 1 {
			cur.WriteByte(c)
			i++
			continue
		}

		if isIdentStart(c) {
			j := i
			for j < n && isIdentPart(whereClause[j]) {
				j++
			}
			raw := whereClause[i:j]
			word := strings.ToUpper(raw)
			switch word {
			case "OR":
				return nil, false
			case "NOT":
				if prevWord != "IS" {
					return nil, false
				}
			case "BETWEEN":
				inBetween = true
			case "AND":
				if inBetween {
					inBetween = false
					cur.WriteString(raw)
					prevWord = word
					i = j
					continue
				}
				flush()
				i = j
				continue
			}
			cur.WriteString(raw)
			prevWord = word
			i = j
			continue
		}

		cur.WriteByte(c)
		i++
	}
	flush()
	return conjuncts, true
}

// extractTopLevelWhere strips SQL comments and returns the top-level WHERE clause (depth == 0)
// up to GROUP BY / ORDER BY / HAVING / LIMIT / OFFSET / FETCH / UNION / INTERSECT / EXCEPT / FOR / WINDOW / LOCK / ';'.
func extractTopLevelWhere(sqlText string) string {
	// Replace comments with spaces while keeping string literals intact.
	var clean strings.Builder
	clean.Grow(len(sqlText))
	n := len(sqlText)
	inSingle, inDouble, inBacktick := false, false, false
	depth := 0
	whereStart := -1

	for i := 0; i < n; {
		c := sqlText[i]
		if inSingle {
			clean.WriteByte(c)
			if c == '\'' {
				if i+1 < n && sqlText[i+1] == '\'' {
					clean.WriteByte('\'')
					i += 2
					continue
				}
				inSingle = false
			} else if c == '\\' && i+1 < n {
				clean.WriteByte(sqlText[i+1])
				i += 2
				continue
			}
			i++
			continue
		}
		if inDouble {
			clean.WriteByte(c)
			if c == '"' {
				if i+1 < n && sqlText[i+1] == '"' {
					clean.WriteByte('"')
					i += 2
					continue
				}
				inDouble = false
			}
			i++
			continue
		}
		if inBacktick {
			clean.WriteByte(c)
			if c == '`' {
				if i+1 < n && sqlText[i+1] == '`' {
					clean.WriteByte('`')
					i += 2
					continue
				}
				inBacktick = false
			}
			i++
			continue
		}

		// Line comment --
		if c == '-' && i+1 < n && sqlText[i+1] == '-' {
			clean.WriteByte(' ')
			i += 2
			for i < n && sqlText[i] != '\n' {
				i++
			}
			continue
		}
		// Block comment /* ... */
		if c == '/' && i+1 < n && sqlText[i+1] == '*' {
			clean.WriteByte(' ')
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
			clean.WriteByte(c)
			i++
			continue
		}
		if c == '"' {
			inDouble = true
			clean.WriteByte(c)
			i++
			continue
		}
		if c == '`' {
			inBacktick = true
			clean.WriteByte(c)
			i++
			continue
		}
		if c == '(' {
			depth++
			clean.WriteByte(c)
			i++
			continue
		}
		if c == ')' {
			if depth > 0 {
				depth--
			}
			clean.WriteByte(c)
			i++
			continue
		}

		if depth == 0 && isIdentStart(c) {
			j := i
			for j < n && isIdentPart(sqlText[j]) {
				j++
			}
			word := strings.ToUpper(sqlText[i:j])
			if whereStart < 0 {
				if word == "WHERE" {
					whereStart = clean.Len() + len("WHERE")
				}
			} else {
				switch word {
				case "GROUP", "ORDER", "HAVING", "LIMIT", "OFFSET", "FETCH", "UNION", "INTERSECT", "EXCEPT", "FOR", "WINDOW", "LOCK":
					return strings.TrimSpace(clean.String()[whereStart:])
				}
			}
			clean.WriteString(sqlText[i:j])
			i = j
			continue
		}
		if depth == 0 && c == ';' && whereStart >= 0 {
			return strings.TrimSpace(clean.String()[whereStart:])
		}

		clean.WriteByte(c)
		i++
	}

	if whereStart < 0 {
		return ""
	}
	return strings.TrimSpace(clean.String()[whereStart:])
}

func isIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isIdentPart(b byte) bool {
	return isIdentStart(b) || (b >= '0' && b <= '9')
}
