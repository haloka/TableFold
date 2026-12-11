package executor

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/i18n"
)

// UpdateSQLRequest carries the row context from a double-clicked grid cell.
type UpdateSQLRequest struct {
	Dialect        driver.Dialect  `json:"dialect"`
	Schema         string          `json:"schema"`
	Table          string          `json:"table"`
	TargetColumn   string          `json:"targetColumn"`
	NewValue       any             `json:"newValue"`
	HasNewValue    bool            `json:"hasNewValue"`
	RowValues      map[string]any  `json:"rowValues"`
	PrimaryKeys    []string        `json:"primaryKeys"`
	UniqueKeys     [][]string      `json:"uniqueKeys"`
	RawNumericCols map[string]bool `json:"rawNumericCols,omitempty"`
	Locale         i18n.Locale     `json:"-"`
}

// DeleteSQLRequest carries the row context for generating a safe single-row DELETE statement.
type DeleteSQLRequest struct {
	Dialect        driver.Dialect  `json:"dialect"`
	Schema         string          `json:"schema"`
	Table          string          `json:"table"`
	RowValues      map[string]any  `json:"rowValues"`
	PrimaryKeys    []string        `json:"primaryKeys"`
	UniqueKeys     [][]string      `json:"uniqueKeys"`
	RawNumericCols map[string]bool `json:"rawNumericCols,omitempty"`
	Locale         i18n.Locale     `json:"-"`
}

// UpdateSQLResult returns the generated SQL statement and safety metadata.
type UpdateSQLResult struct {
	SQL              string `json:"sql"`
	KeySource        string `json:"keySource"` // "primary_key" | "unique_key" | "manual"
	NeedsManualWhere bool   `json:"needsManualWhere"`
}

var reStrictNumeric = regexp.MustCompile(`^-?\d+(\.\d+)?$`)

func isTruncatedCell(v any) bool {
	switch e := v.(type) {
	case driver.CellEnvelope:
		if e.M == nil {
			return false
		}
		tr, _ := e.M["truncated"].(bool)
		return tr
	case *driver.CellEnvelope:
		if e == nil || e.M == nil {
			return false
		}
		tr, _ := e.M["truncated"].(bool)
		return tr
	case map[string]any:
		if _, hasV := e["v"]; !hasV {
			return false
		}
		if _, hasK := e["k"]; !hasK {
			return false
		}
		if m, ok := e["m"].(map[string]any); ok {
			tr, _ := m["truncated"].(bool)
			return tr
		}
	}
	return false
}

// GenerateSafeUpdateSQL builds a reviewable UPDATE statement when a user double-clicks a cell.
// Resolution order: Primary Key -> non-null Unique Key -> explicit blank WHERE comment placeholder.
func GenerateSafeUpdateSQL(req UpdateSQLRequest) UpdateSQLResult {
	dialect := req.Dialect
	if dialect == "" {
		dialect = driver.DialectMySQL
	}

	targetTruncated := false
	if req.HasNewValue {
		targetTruncated = isTruncatedCell(req.NewValue)
	} else if cur, ok := req.RowValues[req.TargetColumn]; ok {
		targetTruncated = isTruncatedCell(cur)
	}
	truncatedKeys := make(map[string]bool)
	for k, v := range req.RowValues {
		if isTruncatedCell(v) {
			truncatedKeys[k] = true
		}
	}

	// Unwrap any CellEnvelope values in Request/RowValues before formatting literals.
	rawVal := req.NewValue
	if req.HasNewValue {
		rawVal = driver.UnwrapCellValue(req.NewValue)
	}
	unwrappedRow := make(map[string]any, len(req.RowValues))
	for k, v := range req.RowValues {
		unwrappedRow[k] = driver.UnwrapCellValue(v)
	}
	req.NewValue = rawVal
	req.RowValues = unwrappedRow

	schemaName := req.Schema
	if dialect == driver.DialectPostgres && schemaName != "" {
		schemaName = driver.PostgresNamespace(schemaName)
	}
	target := quoteIdent(dialect, req.Table)
	if schemaName != "" {
		target = quoteIdent(dialect, schemaName) + "." + target
	}

	valLiteral := i18n.TLocale(req.Locale, "executor.sqlgen_new_value")
	isTargetRawNum := req.RawNumericCols != nil && req.RawNumericCols[req.TargetColumn]
	if targetTruncated {
		valLiteral = i18n.TLocale(req.Locale, "executor.sqlgen_truncated_comment")
	} else if req.HasNewValue {
		valLiteral = formatLiteral(dialect, req.NewValue, isTargetRawNum)
	} else if current, ok := req.RowValues[req.TargetColumn]; ok {
		valLiteral = formatLiteral(dialect, current, isTargetRawNum)
	}

	setClause := fmt.Sprintf("SET %s = %s", quoteIdent(dialect, req.TargetColumn), valLiteral)

	if conds, ok := buildWhereFromCols(dialect, req.PrimaryKeys, req.RowValues, req.RawNumericCols, truncatedKeys); ok {
		sql := buildStatement(dialect, target, setClause, strings.Join(conds, " AND "), true, req.Locale)
		return UpdateSQLResult{
			SQL:              sql,
			KeySource:        "primary_key",
			NeedsManualWhere: targetTruncated,
		}
	}

	for _, ukCols := range req.UniqueKeys {
		if conds, ok := buildWhereFromCols(dialect, ukCols, req.RowValues, req.RawNumericCols, truncatedKeys); ok {
			sql := buildStatement(dialect, target, setClause, strings.Join(conds, " AND "), true, req.Locale)
			return UpdateSQLResult{
				SQL:              sql,
				KeySource:        "unique_key",
				NeedsManualWhere: targetTruncated,
			}
		}
	}

	placeholder := i18n.TLocale(req.Locale, "executor.sqlgen_manual_where")
	sql := buildStatement(dialect, target, setClause, placeholder, false, req.Locale)
	return UpdateSQLResult{
		SQL:              sql,
		KeySource:        "manual",
		NeedsManualWhere: true,
	}
}

// GenerateSafeDeleteSQL builds a reviewable single-row DELETE statement for a grid row.
// Resolution order: Primary Key -> non-null Unique Key -> explicit blank WHERE comment placeholder.
func GenerateSafeDeleteSQL(req DeleteSQLRequest) UpdateSQLResult {
	dialect := req.Dialect
	if dialect == "" {
		dialect = driver.DialectMySQL
	}

	truncatedKeys := make(map[string]bool)
	unwrappedRow := make(map[string]any, len(req.RowValues))
	for k, v := range req.RowValues {
		if isTruncatedCell(v) {
			truncatedKeys[k] = true
		}
		unwrappedRow[k] = driver.UnwrapCellValue(v)
	}

	schemaName := req.Schema
	if dialect == driver.DialectPostgres && schemaName != "" {
		schemaName = driver.PostgresNamespace(schemaName)
	}
	target := quoteIdent(dialect, req.Table)
	if schemaName != "" {
		target = quoteIdent(dialect, schemaName) + "." + target
	}

	if conds, ok := buildWhereFromCols(dialect, req.PrimaryKeys, unwrappedRow, req.RawNumericCols, truncatedKeys); ok {
		return UpdateSQLResult{
			SQL:              buildDeleteStatement(dialect, target, strings.Join(conds, " AND "), true, req.Locale, unwrappedRow, req.RawNumericCols, truncatedKeys),
			KeySource:        "primary_key",
			NeedsManualWhere: false,
		}
	}

	for _, ukCols := range req.UniqueKeys {
		if conds, ok := buildWhereFromCols(dialect, ukCols, unwrappedRow, req.RawNumericCols, truncatedKeys); ok {
			return UpdateSQLResult{
				SQL:              buildDeleteStatement(dialect, target, strings.Join(conds, " AND "), true, req.Locale, unwrappedRow, req.RawNumericCols, truncatedKeys),
				KeySource:        "unique_key",
				NeedsManualWhere: false,
			}
		}
	}

	placeholder := i18n.TLocale(req.Locale, "executor.sqlgen_manual_where")
	return UpdateSQLResult{
		SQL:              buildDeleteStatement(dialect, target, placeholder, false, req.Locale, unwrappedRow, req.RawNumericCols, truncatedKeys),
		KeySource:        "manual",
		NeedsManualWhere: true,
	}
}

func buildDeleteStatement(dialect driver.Dialect, target, whereClause string, hasKey bool, loc i18n.Locale, rowValues map[string]any, rawNumericCols, truncatedKeys map[string]bool) string {
	var b strings.Builder
	b.WriteString("DELETE FROM ")
	b.WriteString(target)
	b.WriteString("\nWHERE ")
	b.WriteString(whereClause)
	if dialect.IsMySQLFamily() {
		b.WriteString("\nLIMIT 1")
	}
	b.WriteString(";")
	if !hasKey {
		b.WriteString(i18n.TLocale(loc, "executor.sqlgen_no_key_tip"))
		if ref := formatRowRefComment(dialect, rowValues, rawNumericCols, truncatedKeys); ref != "" {
			b.WriteString("\n-- ref: ")
			b.WriteString(ref)
		}
	}
	return b.String()
}

func formatRowRefComment(dialect driver.Dialect, rowValues map[string]any, rawNumericCols, truncatedKeys map[string]bool) string {
	if len(rowValues) == 0 {
		return ""
	}
	keys := make([]string, 0, len(rowValues))
	for k, v := range rowValues {
		if k == "_shard_table" || truncatedKeys[k] || v == nil {
			continue
		}
		switch v.(type) {
		case map[string]any, []any:
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if len(keys) > 3 {
		keys = keys[:3]
	}
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		v := rowValues[k]
		if s, ok := v.(string); ok {
			runes := []rune(s)
			if len(runes) > 40 {
				v = string(runes[:40]) + "..."
			}
		}
		isRawNum := rawNumericCols != nil && rawNumericCols[k]
		parts = append(parts, fmt.Sprintf("%s = %s", k, formatLiteral(dialect, v, isRawNum)))
	}
	return strings.Join(parts, ", ")
}

func buildStatement(dialect driver.Dialect, target, setClause, whereClause string, hasKey bool, loc i18n.Locale) string {
	var b strings.Builder
	b.WriteString("UPDATE ")
	b.WriteString(target)
	b.WriteString("\n")
	b.WriteString(setClause)
	b.WriteString("\nWHERE ")
	b.WriteString(whereClause)
	if dialect.IsMySQLFamily() {
		b.WriteString("\nLIMIT 1")
	}
	b.WriteString(";")
	if !hasKey {
		b.WriteString(i18n.TLocale(loc, "executor.sqlgen_no_key_tip"))
	}
	return b.String()
}

func buildWhereFromCols(dialect driver.Dialect, cols []string, row map[string]any, rawNumericCols map[string]bool, truncatedCols map[string]bool) ([]string, bool) {
	if len(cols) == 0 {
		return nil, false
	}
	conds := make([]string, 0, len(cols))
	for _, col := range cols {
		if truncatedCols[col] {
			return nil, false
		}
		v, ok := row[col]
		if !ok || v == nil {
			return nil, false
		}
		isRawNum := rawNumericCols != nil && rawNumericCols[col]
		conds = append(conds, fmt.Sprintf("%s = %s", quoteIdent(dialect, col), formatLiteral(dialect, v, isRawNum)))
	}
	return conds, true
}

func quoteIdent(dialect driver.Dialect, ident string) string {
	if dialect.UsesDoubleQuoteIdent() {
		return `"` + strings.ReplaceAll(ident, `"`, `""`) + `"`
	}
	return "`" + strings.ReplaceAll(ident, "`", "``") + "`"
}

func formatLiteral(dialect driver.Dialect, v any, rawNumeric bool) string {
	v = driver.UnwrapCellValue(v)
	if v == nil {
		return "NULL"
	}
	switch x := v.(type) {
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return fmt.Sprintf("%v", x)
	case bool:
		if dialect == driver.DialectSQLite {
			if x {
				return "1"
			}
			return "0"
		}
		if x {
			return "TRUE"
		}
		return "FALSE"
	case string:
		trimmed := strings.TrimSpace(x)
		if rawNumeric && reStrictNumeric.MatchString(trimmed) {
			// Lossless 64-bit BIGINT / DECIMAL string emitted as unquoted numeric literal.
			return trimmed
		}
		escaped := x
		// Only MySQL/MariaDB treats backslash as an escape inside standard '...' string literals.
		// PostgreSQL and SQLite treat '\' literally inside standard strings.
		if dialect.IsMySQLFamily() {
			escaped = strings.ReplaceAll(escaped, `\`, `\\`)
		}
		escaped = strings.ReplaceAll(escaped, `'`, `''`)
		return "'" + escaped + "'"
	default:
		keys := make([]string, 0)
		if m, ok := v.(map[string]any); ok {
			for k := range m {
				keys = append(keys, k)
			}
			sort.Strings(keys)
		}
		raw := fmt.Sprintf("%v", v)
		escaped := strings.ReplaceAll(raw, `'`, `''`)
		return "'" + escaped + "'"
	}
}
