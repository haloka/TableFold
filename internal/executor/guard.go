package executor

import (
	"regexp"
	"strings"

	"github.com/haloka/TableFold/internal/driver"
)

// Statement represents one executable SQL statement extracted from a multi-statement script.
type Statement struct {
	Index     int    `json:"index"`
	From      int    `json:"from"`
	To        int    `json:"to"`
	StartLine int    `json:"startLine"`
	Text      string `json:"text"`
}

// StatementKind categorizes SQL intent for read-only & PROD safety guards.
type StatementKind string

const (
	KindQuery StatementKind = "query"
	KindWrite StatementKind = "write"
	KindDDL   StatementKind = "ddl"
	KindOther StatementKind = "other"
)

// StatementMeta summarizes lexical properties of one SQL statement (depth-aware, safe against subquery bypasses).
type StatementMeta struct {
	Kind             StatementKind     `json:"kind"`
	Head             string            `json:"head"`
	HasTopLevelWhere bool              `json:"hasTopLevelWhere"`
	IsUnboundedWrite bool              `json:"isUnboundedWrite"`
	IsHighRiskDDL    bool              `json:"isHighRiskDdl"`
	IsMutatingPragma bool              `json:"isMutatingPragma,omitempty"`
	HasJoin          bool              `json:"hasJoin"`
	HasGroupBy       bool              `json:"hasGroupBy"`
	HasDistinct      bool              `json:"hasDistinct"`
	HasOrderBy       bool              `json:"hasOrderBy"`
	HasLimit         bool              `json:"hasLimit"`
	HasOffset        bool              `json:"hasOffset"`
	HasSubquery      bool              `json:"hasSubquery"`
	LogicalTable     string            `json:"logicalTable,omitempty"`
	ReferencedTables []string          `json:"referencedTables,omitempty"`
	ShardHint        map[string]string `json:"shardHint,omitempty"`
}

// SplitStatements splits a SQL script on top-level semicolons (MySQL-compatible escaping).
func SplitStatements(text string) []Statement {
	return SplitStatementsWithDialect(text, driver.DialectMySQL)
}

// SplitStatementsWithDialect splits a SQL script on top-level semicolons with dialect-aware string rules.
// In PostgreSQL, ordinary '...' strings do not treat \' as an escape unless prefixed with E'...'.
func SplitStatementsWithDialect(text string, dialect driver.Dialect) []Statement {
	var out []Statement
	n := len(text)
	start := 0
	i := 0

	push := func(end int) {
		from := skipLeadingNoise(text, start, end)
		if from < end {
			seg := text[from:end]
			if hasExecutableTokens(seg, dialect) {
				out = append(out, Statement{
					Index:     len(out),
					From:      from,
					To:        end,
					StartLine: LineOfOffset(text, from),
					Text:      seg,
				})
			}
		}
	}

	for i < n {
		c := text[i]
		if c == '-' && i+1 < n && text[i+1] == '-' {
			i = skipToNewline(text, i)
		} else if c == '#' && dialect.IsMySQLFamily() && isLineStart(text, i) {
			i = skipToNewline(text, i)
		} else if c == '/' && i+1 < n && text[i+1] == '*' {
			end := strings.Index(text[i+2:], "*/")
			if end < 0 {
				i = n
			} else {
				i += 2 + end + 2
			}
		} else if c == '\'' || c == '"' || c == '`' {
			i = skipQuotedWithDialect(text, i, c, dialect)
		} else if c == '$' {
			if next, ok := skipDollarQuoted(text, i); ok {
				i = next
			} else {
				i++
			}
		} else if c == ';' {
			push(i + 1)
			start = i + 1
			i++
		} else {
			i++
		}
	}
	if start < n {
		push(n)
	}
	return out
}

// LineOfOffset returns the 1-based line number for byte offset in text.
func LineOfOffset(text string, offset int) int {
	if offset > len(text) {
		offset = len(text)
	}
	return 1 + strings.Count(text[:offset], "\n")
}

type lexToken struct {
	upper string
	raw   string
	depth int
	start int
	end   int
}

// AnalyzeStatement performs depth-aware lexical inspection (default MySQL escaping).
func AnalyzeStatement(stmt string) StatementMeta {
	return AnalyzeStatementWithDialect(stmt, driver.DialectMySQL)
}

// AnalyzeStatementWithDialect performs depth-aware lexical inspection of stmt to drive safety checks and pagination.
func AnalyzeStatementWithDialect(stmt string, dialect driver.Dialect) StatementMeta {
	meta := StatementMeta{
		ShardHint: ParseShardHint(stmt),
	}

	tokens := tokenizeWithOffsets(stmt, dialect)
	if len(tokens) == 0 {
		meta.Kind = KindOther
		return meta
	}

	meta.Head = tokens[0].upper
	switch meta.Head {
	case "SELECT", "WITH", "SHOW", "EXPLAIN", "DESC", "DESCRIBE", "VALUES", "TABLE":
		meta.Kind = KindQuery
	case "PRAGMA":
		// PRAGMA queries without top-level '=' (except mutating actions) are read-only queries returning rows.
		if isSQLitePragmaAssignment(stmt, dialect) {
			meta.Kind = KindWrite
		} else if isMutatingPragmaCall(tokens) {
			meta.Kind = KindQuery
			meta.IsMutatingPragma = true
		} else {
			meta.Kind = KindQuery
		}
	case "UPDATE", "DELETE", "INSERT", "REPLACE", "MERGE", "ANALYZE":
		meta.Kind = KindWrite
	case "CREATE", "ALTER", "DROP", "TRUNCATE", "RENAME", "GRANT", "REVOKE", "VACUUM", "REINDEX", "ATTACH", "DETACH":
		meta.Kind = KindDDL
	default:
		meta.Kind = KindOther
	}
	if meta.Head == "DROP" || meta.Head == "TRUNCATE" {
		meta.IsHighRiskDDL = true
	}

	type parenWriteState struct {
		depth              int
		hasInsert          bool
		hasUnboundedTarget bool
		hasWhere           bool
	}
	var pStack []parenWriteState
	hasNestedWrite := false
	unboundedCTEWrite := false
	mainVerbAfterWith := ""
	inFromClause := false
	seenTable := map[string]bool{}

	for idx, tok := range tokens {
		// Reconcile paren stack against current token depth.
		for len(pStack) > 0 && pStack[len(pStack)-1].depth > tok.depth {
			top := pStack[len(pStack)-1]
			pStack = pStack[:len(pStack)-1]
			if top.hasUnboundedTarget && !top.hasWhere {
				unboundedCTEWrite = true
			}
		}
		if tok.depth > 0 && (len(pStack) == 0 || pStack[len(pStack)-1].depth < tok.depth) {
			pStack = append(pStack, parenWriteState{depth: tok.depth})
		}

		if tok.depth > 0 {
			switch tok.upper {
			case "SELECT":
				meta.HasSubquery = true
			case "INSERT", "REPLACE", "MERGE":
				hasNestedWrite = true
				if len(pStack) > 0 {
					pStack[len(pStack)-1].hasInsert = true
				}
			case "UPDATE", "DELETE":
				hasNestedWrite = true
				if len(pStack) > 0 {
					pStack[len(pStack)-1].hasUnboundedTarget = true
				}
			case "WHERE":
				if len(pStack) > 0 && pStack[len(pStack)-1].depth == tok.depth {
					pStack[len(pStack)-1].hasWhere = true
				}
			}
		}

		if tok.depth == 0 {
			if meta.Head == "WITH" && mainVerbAfterWith == "" && idx > 0 {
				switch tok.upper {
				case "SELECT", "UPDATE", "DELETE", "INSERT", "REPLACE", "MERGE", "VALUES", "TABLE":
					mainVerbAfterWith = tok.upper
				}
			}

			switch tok.upper {
			case "FROM":
				inFromClause = true
			case "WHERE":
				meta.HasTopLevelWhere = true
				inFromClause = false
			case "JOIN":
				meta.HasJoin = true
			case "DISTINCT":
				meta.HasDistinct = true
			case "LIMIT":
				meta.HasLimit = true
				inFromClause = false
			case "OFFSET":
				meta.HasOffset = true
				inFromClause = false
			case "GROUP":
				inFromClause = false
				if idx+1 < len(tokens) && tokens[idx+1].depth == 0 && tokens[idx+1].upper == "BY" {
					meta.HasGroupBy = true
				}
			case "ORDER":
				inFromClause = false
				if idx+1 < len(tokens) && tokens[idx+1].depth == 0 && tokens[idx+1].upper == "BY" {
					meta.HasOrderBy = true
				}
			case "HAVING", "UNION", "INTERSECT", "EXCEPT", "SET", "INTO", "VALUES", "RETURNING", "FOR", "WINDOW":
				inFromClause = false
			case ",":
				if inFromClause {
					meta.HasJoin = true
					if idx+1 < len(tokens) && tokens[idx+1].depth == 0 && tokens[idx+1].raw != "," && tokens[idx+1].raw != "(" {
						tName := cleanTableIdent(tokens[idx+1].raw)
						if tName != "" && !seenTable[tName] {
							seenTable[tName] = true
							meta.ReferencedTables = append(meta.ReferencedTables, tName)
						}
						if strings.HasPrefix(tName, "@") && meta.LogicalTable == "" {
							meta.LogicalTable = tName
						}
					}
				}
			}

			// Extract table references after FROM / JOIN / UPDATE / INTO / DESC
			if (tok.upper == "FROM" || tok.upper == "JOIN" || tok.upper == "UPDATE" || tok.upper == "INTO" || tok.upper == "DESC" || tok.upper == "DESCRIBE") && idx+1 < len(tokens) {
				next := tokens[idx+1]
				if next.depth == 0 && next.raw != "(" && next.raw != "," {
					tName := cleanTableIdent(next.raw)
					if tName != "" && !seenTable[tName] {
						seenTable[tName] = true
						meta.ReferencedTables = append(meta.ReferencedTables, tName)
					}
					if strings.HasPrefix(tName, "@") && meta.LogicalTable == "" {
						meta.LogicalTable = tName
					}
				}
			}
		}

		if strings.HasPrefix(tok.raw, "@") && !strings.HasPrefix(tok.raw, "@@") && meta.LogicalTable == "" {
			if idx > 0 && (tokens[idx-1].upper == "FROM" || tokens[idx-1].upper == "JOIN" || tokens[idx-1].upper == "UPDATE" || tokens[idx-1].upper == "INTO" || tokens[idx-1].raw == ",") {
				meta.LogicalTable = tok.raw
			}
		}
	}

	// Drain any remaining paren states (in case of trailing closing parens at end of input).
	for len(pStack) > 0 {
		top := pStack[len(pStack)-1]
		pStack = pStack[:len(pStack)-1]
		if top.hasUnboundedTarget && !top.hasWhere {
			unboundedCTEWrite = true
		}
	}

	if meta.Head == "WITH" {
		if hasNestedWrite || mainVerbAfterWith == "UPDATE" || mainVerbAfterWith == "DELETE" || mainVerbAfterWith == "INSERT" || mainVerbAfterWith == "REPLACE" || mainVerbAfterWith == "MERGE" {
			meta.Kind = KindWrite
		}
		if unboundedCTEWrite || ((mainVerbAfterWith == "UPDATE" || mainVerbAfterWith == "DELETE") && !meta.HasTopLevelWhere) {
			meta.IsUnboundedWrite = true
		}
	} else if (meta.Head == "UPDATE" || meta.Head == "DELETE") && !meta.HasTopLevelWhere {
		meta.IsUnboundedWrite = true
	}

	return meta
}

// FindTrailingOrderOrLimitOffset returns the byte offset where top-level trailing ORDER BY / LIMIT / OFFSET starts,
// safely ignoring column names (like credit_limit), strings, comments, and parenthesized subqueries. Returns -1 if absent.
func FindTrailingOrderOrLimitOffset(sqlText string, dialect driver.Dialect) int {
	tokens := tokenizeWithOffsets(sqlText, dialect)
	cut := -1
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if tok.depth != 0 {
			continue
		}
		switch tok.upper {
		case "UNION", "INTERSECT", "EXCEPT":
			cut = -1
		case "ORDER":
			if i+1 < len(tokens) && tokens[i+1].depth == 0 && tokens[i+1].upper == "BY" {
				if cut < 0 {
					cut = tok.start
				}
			}
		case "LIMIT", "FETCH":
			if cut < 0 {
				cut = tok.start
			}
		case "OFFSET":
			if cut < 0 {
				cut = tok.start
			}
		}
	}
	return cut
}

// StripTrailingOrderLimit removes trailing top-level ORDER BY / LIMIT / OFFSET clauses using lexical token boundaries.
func StripTrailingOrderLimit(sqlText string, dialect driver.Dialect) string {
	trimmed := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(sqlText), ";"))
	cut := FindTrailingOrderOrLimitOffset(trimmed, dialect)
	if cut >= 0 && cut <= len(trimmed) {
		return strings.TrimSpace(trimmed[:cut])
	}
	return trimmed
}

// SplitTopLevelWhere splits sqlText at the top-level (depth=0) WHERE clause so Keyset pagination can safely parenthesize OR predicates.
func SplitTopLevelWhere(sqlText string, dialect driver.Dialect) (beforeWhere, whereExpr, afterWhere string, hasWhere bool) {
	tokens := tokenizeWithOffsets(sqlText, dialect)
	whereEnd := -1
	exprStart := -1
	exprEnd := len(sqlText)

	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if tok.depth != 0 {
			continue
		}
		if whereEnd < 0 {
			if tok.upper == "WHERE" {
				whereEnd = tok.start
				if i+1 < len(tokens) {
					exprStart = tokens[i+1].start
				} else {
					exprStart = tok.end
				}
			}
			continue
		}
		switch tok.upper {
		case "GROUP", "ORDER", "HAVING", "LIMIT", "OFFSET", "FETCH", "UNION", "INTERSECT", "EXCEPT", "FOR", "WINDOW", "LOCK":
			exprEnd = tok.start
			goto done
		}
	}
done:
	if whereEnd < 0 {
		return strings.TrimSpace(sqlText), "", "", false
	}
	beforeWhere = strings.TrimSpace(sqlText[:whereEnd])
	if exprStart <= exprEnd && exprStart >= 0 {
		whereExpr = strings.TrimSpace(sqlText[exprStart:exprEnd])
	}
	if exprEnd < len(sqlText) {
		afterWhere = strings.TrimSpace(sqlText[exprEnd:])
	}
	return beforeWhere, whereExpr, afterWhere, whereExpr != ""
}

// ExtractSingleTopLevelOrderBy returns (col, desc, true) ONLY when there is a top-level ORDER BY with a single column expression.
// Multi-column ORDER BY (e.g. ORDER BY status, id) returns single=false so Keyset pagination cannot drop or duplicate rows.
func ExtractSingleTopLevelOrderBy(sqlText string, dialect driver.Dialect) (col string, desc bool, single bool) {
	tokens := tokenizeWithOffsets(sqlText, dialect)
	orderIdx := -1
	for i := 0; i < len(tokens)-1; i++ {
		if tokens[i].depth == 0 && tokens[i].upper == "ORDER" && tokens[i+1].depth == 0 && tokens[i+1].upper == "BY" {
			orderIdx = i + 2
		} else if tokens[i].depth == 0 && (tokens[i].upper == "UNION" || tokens[i].upper == "INTERSECT" || tokens[i].upper == "EXCEPT") {
			orderIdx = -1
		}
	}
	if orderIdx < 0 || orderIdx >= len(tokens) {
		return "", false, false
	}

	var exprToks []lexToken
	for i := orderIdx; i < len(tokens); i++ {
		tok := tokens[i]
		if tok.depth == 0 {
			switch tok.upper {
			case "LIMIT", "OFFSET", "FETCH", "FOR", "LOCK":
				goto check
			case ",":
				return "", false, false
			}
		}
		exprToks = append(exprToks, tok)
	}
check:
	if len(exprToks) == 0 || len(exprToks) > 3 {
		return "", false, false
	}
	col = cleanTableIdent(exprToks[0].raw)
	if col == "" {
		return "", false, false
	}
	if len(exprToks) == 1 {
		return col, false, true
	}
	if exprToks[1].upper == "ASC" && len(exprToks) == 2 {
		return col, false, true
	}
	if exprToks[1].upper == "DESC" && len(exprToks) == 2 {
		return col, true, true
	}
	return "", false, false
}

var reShardHint = regexp.MustCompile(`(?is)/\*\+\s*SHARD\s*\(([^)]*)\)\s*\*/`)

// ParseShardHint extracts key=value routing parameters from a /*+ SHARD(...) */ hint.
func ParseShardHint(stmt string) map[string]string {
	m := reShardHint.FindStringSubmatch(stmt)
	if len(m) < 2 {
		return nil
	}
	out := map[string]string{}
	for _, part := range strings.Split(m[1], ",") {
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if k != "" {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func cleanTableIdent(raw string) string {
	s := strings.Trim(raw, "`\"")
	if dot := strings.LastIndexByte(s, '.'); dot >= 0 {
		s = strings.Trim(s[dot+1:], "`\"")
	}
	return s
}

func tokenizeWithOffsets(text string, dialect driver.Dialect) []lexToken {
	var tokens []lexToken
	n := len(text)
	depth := 0
	i := 0
	for i < n {
		c := text[i]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == ';' {
			i++
			continue
		}
		if c == ',' {
			tokens = append(tokens, lexToken{raw: ",", upper: ",", depth: depth, start: i, end: i + 1})
			i++
			continue
		}
		if c == '-' && i+1 < n && text[i+1] == '-' {
			i = skipToNewline(text, i)
			continue
		}
		if c == '#' && dialect.IsMySQLFamily() && isLineStart(text, i) {
			i = skipToNewline(text, i)
			continue
		}
		if c == '/' && i+1 < n && text[i+1] == '*' {
			end := strings.Index(text[i+2:], "*/")
			if end < 0 {
				break
			}
			i += 2 + end + 2
			continue
		}
		if c == '\'' {
			i = skipQuotedWithDialect(text, i, '\'', dialect)
			continue
		}
		if c == '$' {
			if next, ok := skipDollarQuoted(text, i); ok {
				i = next
				continue
			}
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
		if c == '`' || c == '"' {
			end := skipQuotedWithDialect(text, i, c, dialect)
			raw := text[i:end]
			tokens = append(tokens, lexToken{raw: raw, upper: strings.ToUpper(raw), depth: depth, start: i, end: end})
			i = end
			continue
		}
		if isWordStart(c) {
			j := i + 1
			for j < n && isWordPart(text[j]) {
				j++
			}
			raw := text[i:j]
			tokens = append(tokens, lexToken{raw: raw, upper: strings.ToUpper(raw), depth: depth, start: i, end: j})
			i = j
			continue
		}
		i++
	}
	return tokens
}

func isWordStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' || c == '@'
}

func isWordPart(c byte) bool {
	return isWordStart(c) || (c >= '0' && c <= '9') || c == '.' || c == '`' || c == '"'
}

func hasExecutableTokens(s string, dialect driver.Dialect) bool {
	return len(tokenizeWithOffsets(s, dialect)) > 0
}

func isLineStart(text string, i int) bool {
	for j := i - 1; j >= 0; j-- {
		if text[j] == '\n' {
			return true
		}
		if text[j] != ' ' && text[j] != '\t' && text[j] != '\r' {
			return false
		}
	}
	return true
}

func skipToNewline(text string, i int) int {
	nl := strings.IndexByte(text[i:], '\n')
	if nl < 0 {
		return len(text)
	}
	return i + nl + 1
}

func skipLeadingNoise(text string, from, to int) int {
	i := from
	for i < to {
		c := text[i]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			i++
		} else if c == '-' && i+1 < to && text[i+1] == '-' {
			i = min(to, skipToNewline(text, i))
		} else if c == '#' && isLineStart(text, i) {
			i = min(to, skipToNewline(text, i))
		} else {
			break
		}
	}
	return i
}

func skipQuotedWithDialect(text string, i int, q byte, dialect driver.Dialect) int {
	allowBackslash := false
	if q == '\'' {
		if dialect.IsMySQLFamily() {
			allowBackslash = true
		} else if dialect == driver.DialectPostgres && i > 0 && (text[i-1] == 'E' || text[i-1] == 'e') && (i == 1 || !isWordPart(text[i-2])) {
			allowBackslash = true
		}
	}

	j := i + 1
	n := len(text)
	for j < n {
		if allowBackslash && text[j] == '\\' {
			j += 2
			continue
		}
		if text[j] == q {
			if j+1 < n && text[j+1] == q {
				j += 2
				continue
			}
			return j + 1
		}
		j++
	}
	return n
}

func isSQLitePragmaAssignment(stmt string, dialect driver.Dialect) bool {
	// Detect top-level '=' outside strings, comments, and parentheses in a PRAGMA statement.
	depth := 0
	n := len(stmt)
	for i := 0; i < n; i++ {
		c := stmt[i]
		if c == '-' && i+1 < n && stmt[i+1] == '-' {
			i = skipToNewline(stmt, i) - 1
			continue
		}
		if c == '/' && i+1 < n && stmt[i+1] == '*' {
			end := strings.Index(stmt[i+2:], "*/")
			if end < 0 {
				return false
			}
			i += 2 + end + 1
			continue
		}
		if c == '\'' || c == '"' || c == '`' {
			i = skipQuotedWithDialect(stmt, i, c, dialect) - 1
			continue
		}
		if c == '(' {
			depth++
		} else if c == ')' && depth > 0 {
			depth--
		} else if c == '=' && depth == 0 {
			return true
		}
	}
	return false
}

func isMutatingPragmaCall(tokens []lexToken) bool {
	for _, tok := range tokens[1:] {
		u := tok.upper
		if strings.Contains(u, "WAL_CHECKPOINT") || strings.Contains(u, "INCREMENTAL_VACUUM") || strings.Contains(u, "OPTIMIZE") {
			return true
		}
	}
	return false
}

func skipDollarQuoted(text string, i int) (int, bool) {
	// Match PostgreSQL $tag$...$tag$ where tag is empty or [A-Za-z_][A-Za-z0-9_]*
	n := len(text)
	j := i + 1
	for j < n && ((text[j] >= 'a' && text[j] <= 'z') || (text[j] >= 'A' && text[j] <= 'Z') || (text[j] >= '0' && text[j] <= '9') || text[j] == '_') {
		j++
	}
	if j >= n || text[j] != '$' {
		return i, false
	}
	tag := text[i : j+1]
	end := strings.Index(text[j+1:], tag)
	if end < 0 {
		return n, true
	}
	return j + 1 + end + len(tag), true
}
