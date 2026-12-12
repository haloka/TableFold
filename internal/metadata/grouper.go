package metadata

import (
	"regexp"
	"sort"
	"strings"

	"github.com/haloka/TableFold/internal/sharding"
)

var defaultSuffixPattern = regexp.MustCompile(`(_[0-9][0-9.]*)+$`)

// RouteSpec exposes routing metadata for rule-backed logical table groups to the UI.
type RouteSpec struct {
	Strategy      string                  `json:"strategy"`
	Params        []string                `json:"params"`
	Branches      []string                `json:"branches,omitempty"`
	WhereBindings []sharding.WhereBinding `json:"whereBindings,omitempty"`
}

// GroupColumn exposes lightweight cached column metadata for SQL autocomplete without heavy DDL/indexes.
type GroupColumn struct {
	Name       string `json:"name"`
	Type       string `json:"type"`
	PrimaryKey bool   `json:"pk,omitempty"`
	Nullable   bool   `json:"nullable,omitempty"`
}

// TableGroup represents a folded logical group of 1 or more physical tables.
type TableGroup struct {
	Key           string        `json:"key"`
	DisplayName   string        `json:"displayName"`
	Kind          string        `json:"kind"` // "rule" | "auto" | "single"
	RuleID        string        `json:"ruleId,omitempty"`
	GroupPattern  string        `json:"groupPattern,omitempty"`
	TemplateName  string        `json:"templateName"`
	Count         int           `json:"count"`
	SampleTables  []string      `json:"sampleTables,omitempty"`
	Route         *RouteSpec    `json:"route,omitempty"`
	Columns         []GroupColumn `json:"columns,omitempty"`
	NoPK            bool          `json:"noPK,omitempty"`
	EstimatedRows   int64         `json:"estimatedRows,omitempty"`
	Badges          []string      `json:"badges,omitempty"`
	CollectionType  string        `json:"collectionType,omitempty"`
	HasValidator    bool          `json:"hasValidator,omitempty"`
	ValidationLevel string        `json:"validationLevel,omitempty"`
	IndexCount      int           `json:"indexCount,omitempty"`
}

// TableClassification maps a single physical table to its logical group.
type TableClassification struct {
	TableName   string
	GroupKey    string
	GroupKind   string
	RuleID      string
	DisplayName string
}

type compiledRule struct {
	rule sharding.Rule
	re   *regexp.Regexp
}

func compileRules(rules []sharding.Rule) []compiledRule {
	compiled := make([]compiledRule, 0, len(rules))
	for _, r := range rules {
		if r.GroupPattern == "" {
			continue
		}
		if re, err := regexp.Compile(r.GroupPattern); err == nil {
			compiled = append(compiled, compiledRule{rule: r, re: re})
		}
	}
	return compiled
}

// ClassifyTables maps every physical table to its logical group key/kind for SQLite catalog ingestion.
func ClassifyTables(tables []string, rules []sharding.Rule) []TableClassification {
	compiled := compileRules(rules)
	out := make([]TableClassification, 0, len(tables))
	counts := make(map[string]int, len(tables)/4+1)

	for _, name := range tables {
		if name == "" {
			continue
		}
		key, displayName, ruleID, kind := classifyTable(name, compiled)
		counts[key]++
		out = append(out, TableClassification{
			TableName:   name,
			GroupKey:    key,
			GroupKind:   kind,
			RuleID:      ruleID,
			DisplayName: displayName,
		})
	}
	// Normalize auto-folded buckets with only 1 member back to single tables.
	for i := range out {
		if out[i].GroupKind == "auto" && counts[out[i].GroupKey] == 1 {
			out[i].GroupKey = out[i].TableName
			out[i].DisplayName = out[i].TableName
			out[i].GroupKind = "single"
		}
	}
	return out
}

// FoldTableNames collapses tens of thousands of physical shard tables into logical groups in O(N).
// Custom rule group_pattern regexes take precedence over the default numeric/date suffix folder.
func FoldTableNames(tables []string, rules []sharding.Rule, maxSamples int) []TableGroup {
	if maxSamples <= 0 {
		maxSamples = 50
	}
	compiled := compileRules(rules)

	type acc struct {
		group   TableGroup
		members []string
	}
	buckets := make(map[string]*acc)

	for _, name := range tables {
		if name == "" {
			continue
		}
		key, displayName, ruleID, kind := classifyTable(name, compiled)
		b, ok := buckets[key]
		if !ok {
			b = &acc{
				group: TableGroup{
					Key:         key,
					DisplayName: displayName,
					Kind:        kind,
					RuleID:      ruleID,
				},
			}
			buckets[key] = b
		}
		b.group.Count++
		b.members = append(b.members, name)
	}

	out := make([]TableGroup, 0, len(buckets))
	for _, b := range buckets {
		sort.Strings(b.members)
		b.group.TemplateName = b.members[0]
		if b.group.Count == 1 && b.group.RuleID == "" {
			b.group.DisplayName = b.members[0]
			b.group.Key = b.members[0]
			b.group.Kind = "single"
		}
		limit := min(maxSamples, len(b.members))
		b.group.SampleTables = b.members[:limit]
		out = append(out, b.group)
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return strings.Compare(out[i].Key, out[j].Key) < 0
	})
	return out
}

// ClassifyRedisKeys maps sampled Redis keys into rule-backed or heuristically folded Logical Key Groups.
func ClassifyRedisKeys(keys []string, rules []sharding.Rule, seps string) []TableClassification {
	if strings.TrimSpace(seps) == "" {
		seps = ":"
	}
	compiled := compileRules(rules)
	out := make([]TableClassification, 0, len(keys))
	counts := make(map[string]int, len(keys)/4+1)

	for _, name := range keys {
		if name == "" {
			continue
		}
		key, displayName, ruleID, kind := classifyRedisKey(name, compiled, seps)
		counts[key]++
		out = append(out, TableClassification{
			TableName:   name,
			GroupKey:    key,
			GroupKind:   kind,
			RuleID:      ruleID,
			DisplayName: displayName,
		})
	}
	for i := range out {
		if out[i].GroupKind == "auto" && counts[out[i].GroupKey] == 1 {
			out[i].GroupKey = out[i].TableName
			out[i].DisplayName = out[i].TableName
			out[i].GroupKind = "single"
		}
	}
	return out
}

func classifyRedisKey(name string, rules []compiledRule, seps string) (key, displayName, ruleID, kind string) {
	for _, cr := range rules {
		if cr.re.MatchString(name) {
			display := cr.rule.DisplayName
			if display == "" {
				display = cr.rule.LogicalTable
			}
			return "@" + cr.rule.LogicalTable, display, cr.rule.ID, "rule"
		}
	}
	folded := foldRedisTokens(name, seps)
	if folded != name {
		return folded, folded, "", "auto"
	}
	return name, name, "", "single"
}

func foldRedisTokens(name, seps string) string {
	var out strings.Builder
	i := 0
	n := len(name)
	changed := false
	for i < n {
		if strings.IndexByte(seps, name[i]) >= 0 {
			out.WriteByte(name[i])
			i++
			continue
		}
		j := i
		for j < n && strings.IndexByte(seps, name[j]) < 0 {
			j++
		}
		tok := name[i:j]
		if isVariableRedisToken(tok) {
			out.WriteByte('*')
			changed = true
		} else {
			out.WriteString(tok)
		}
		i = j
	}
	if !changed {
		return name
	}
	return out.String()
}

func isVariableRedisToken(tok string) bool {
	if tok == "" {
		return false
	}
	allDigits := true
	allHex := true
	hexDigits := 0
	for i := 0; i < len(tok); i++ {
		c := tok[i]
		if c < '0' || c > '9' {
			allDigits = false
		}
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if isHex {
			hexDigits++
		} else if c != '-' {
			allHex = false
		}
	}
	if allDigits {
		return true
	}
	// UUID (36 chars with hyphens) or long hex/ULID token >= 16 chars.
	if allHex && hexDigits >= 16 {
		return true
	}
	if len(tok) == 26 && isULIDChars(tok) {
		return true
	}
	return false
}

func isULIDChars(s string) bool {
	hasDigit := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= '0' && c <= '9' {
			hasDigit = true
		} else if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')) {
			return false
		}
	}
	return hasDigit
}

func classifyTable(name string, rules []compiledRule) (key, displayName, ruleID, kind string) {
	for _, cr := range rules {
		if cr.re.MatchString(name) {
			display := cr.rule.DisplayName
			if display == "" {
				display = cr.rule.LogicalTable
			}
			return "@" + cr.rule.LogicalTable, display, cr.rule.ID, "rule"
		}
	}

	folded := defaultSuffixPattern.ReplaceAllString(name, "_*")
	if folded != name {
		return folded, folded, "", "auto"
	}
	return name, name, "", "single"
}
