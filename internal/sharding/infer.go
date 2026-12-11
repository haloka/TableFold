package sharding

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

var autoNumericSuffixRe = regexp.MustCompile(`(_[0-9][0-9.]*)+$`)

// RuleMatchSummary summarizes how many physical tables in a schema match one sharding rule.
type RuleMatchSummary struct {
	ID           string   `json:"id"`
	LogicalTable string   `json:"logicalTable"`
	DisplayName  string   `json:"displayName,omitempty"`
	GroupPattern string   `json:"groupPattern"`
	Strategy     string   `json:"strategy"`
	Params       []string `json:"params"`
	MatchedCount int      `json:"matchedCount"`
	SampleTables []string `json:"sampleTables,omitempty"`
}

// PackInspection reports per-rule match counts and uncovered sharded groups against a table catalog.
type PackInspection struct {
	Version                int                `json:"version"`
	Name                   string             `json:"name"`
	TotalTables            int                `json:"totalTables"`
	MatchedTables          int                `json:"matchedTables"`
	UnmatchedShardedGroups int                `json:"unmatchedShardedGroups"`
	UnmatchedShardedTables int                `json:"unmatchedShardedTables"`
	Rules                  []RuleMatchSummary `json:"rules"`
}

// RuleDraft represents an auto-inferred v2 sharding rule candidate derived from existing physical table names.
type RuleDraft struct {
	LogicalTable      string   `json:"logicalTable"`
	Template          string   `json:"template"`
	Kind              string   `json:"kind"` // "mod" | "date_day" | "date_month" | "dim_date" | "date_sub" | "dim"
	TableCount        int      `json:"tableCount"`
	SampleTables      []string `json:"sampleTables,omitempty"`
	InferredColumn    string   `json:"inferredColumn"`
	SecondaryColumn   string   `json:"secondaryColumn,omitempty"`
	CandidateColumns  []string `json:"candidateColumns,omitempty"`
	AlreadyConfigured bool     `json:"alreadyConfigured"`
}

// InspectPack evaluates every rule in pack against tables (first-match precedence) and counts uncovered auto-folded groups.
func InspectPack(tables []string, pack RulePack) PackInspection {
	type compiledEntry struct {
		idx int
		re  *regexp.Regexp
	}
	summaries := make([]RuleMatchSummary, len(pack.Rules))
	compiled := make([]compiledEntry, 0, len(pack.Rules))

	for i, r := range pack.Rules {
		params := r.Strategy.Params
		if params == nil {
			params = []string{}
		}
		summaries[i] = RuleMatchSummary{
			ID:           r.ID,
			LogicalTable: r.LogicalTable,
			DisplayName:  r.DisplayName,
			GroupPattern: r.GroupPattern,
			Strategy:     string(r.Strategy.Type),
			Params:       params,
		}
		if r.GroupPattern != "" {
			if re, err := regexp.Compile(r.GroupPattern); err == nil {
				compiled = append(compiled, compiledEntry{idx: i, re: re})
			}
		}
	}

	sortedTables := make([]string, 0, len(tables))
	for _, t := range tables {
		if t != "" {
			sortedTables = append(sortedTables, t)
		}
	}
	sort.Strings(sortedTables)

	matchedTotal := 0
	unmatchedBuckets := map[string]int{}

	for _, tbl := range sortedTables {
		hit := -1
		for _, ce := range compiled {
			if ce.re.MatchString(tbl) {
				hit = ce.idx
				break
			}
		}
		if hit >= 0 {
			matchedTotal++
			summaries[hit].MatchedCount++
			if len(summaries[hit].SampleTables) < 5 {
				summaries[hit].SampleTables = append(summaries[hit].SampleTables, tbl)
			}
			continue
		}
		folded := autoNumericSuffixRe.ReplaceAllString(tbl, "_*")
		if folded != tbl {
			unmatchedBuckets[folded]++
		}
	}

	unmatchedGroups := 0
	unmatchedTables := 0
	for _, cnt := range unmatchedBuckets {
		if cnt >= 2 {
			unmatchedGroups++
			unmatchedTables += cnt
		}
	}

	return PackInspection{
		Version:                pack.Version,
		Name:                   pack.Name,
		TotalTables:            len(sortedTables),
		MatchedTables:          matchedTotal,
		UnmatchedShardedGroups: unmatchedGroups,
		UnmatchedShardedTables: unmatchedTables,
		Rules:                  summaries,
	}
}

// InferRuleDrafts analyzes physical table names and optional known columns (keyed by logical prefix)
// to generate ready-to-use v2 sharding rule templates.
func InferRuleDrafts(tables []string, existingRules []Rule, knownColumns map[string][]string) []RuleDraft {
	configured := map[string]bool{}
	var compiledExisting []*regexp.Regexp
	for _, r := range existingRules {
		configured[r.LogicalTable] = true
		if r.GroupPattern != "" {
			if re, err := regexp.Compile(r.GroupPattern); err == nil {
				compiledExisting = append(compiledExisting, re)
			}
		}
	}

	type bucket struct {
		prefix   string
		members  []string
		suffixes []string
	}
	byPrefix := map[string]*bucket{}

	for _, name := range tables {
		if name == "" {
			continue
		}
		loc := autoNumericSuffixRe.FindStringIndex(name)
		if loc == nil || loc[0] == 0 {
			continue
		}
		prefix := name[:loc[0]]
		suffix := strings.TrimPrefix(name[loc[0]:], "_")
		b, ok := byPrefix[prefix]
		if !ok {
			b = &bucket{prefix: prefix}
			byPrefix[prefix] = b
		}
		b.members = append(b.members, name)
		b.suffixes = append(b.suffixes, suffix)
	}

	var drafts []RuleDraft
	for _, b := range byPrefix {
		if len(b.members) < 2 {
			continue
		}
		sort.Strings(b.members)
		sort.Strings(b.suffixes)

		cols := knownColumns[b.prefix]
		isConf := configured[b.prefix]
		if !isConf && len(compiledExisting) > 0 {
			for _, re := range compiledExisting {
				if re.MatchString(b.members[0]) {
					isConf = true
					break
				}
			}
		}

		draft := inferBucketDraft(b.prefix, b.members, b.suffixes, cols)
		draft.AlreadyConfigured = isConf
		drafts = append(drafts, draft)
	}

	sort.Slice(drafts, func(i, j int) bool {
		if drafts[i].AlreadyConfigured != drafts[j].AlreadyConfigured {
			return !drafts[i].AlreadyConfigured
		}
		if drafts[i].TableCount != drafts[j].TableCount {
			return drafts[i].TableCount > drafts[j].TableCount
		}
		return drafts[i].LogicalTable < drafts[j].LogicalTable
	})
	return drafts
}

func inferBucketDraft(prefix string, members, suffixes, cols []string) RuleDraft {
	samples := members
	if len(samples) > 5 {
		samples = []string{members[0], members[1], members[len(members)-2], members[len(members)-1]}
	}

	dateCol := pickPreferredColumn(cols, []string{"created_at", "stat_date", "bill_time", "log_date", "drawn_at", "order_time", "event_time", "updated_at"}, isLikelyDateColumn, "created_at")
	keyCol := pickPreferredColumn(cols, []string{"user_id", "tenant_id", "account_id", "member_id", "order_id", "uid", "id"}, isLikelyKeyColumn, "user_id")
	dimCol := pickPreferredColumn(cols, []string{"channel_id", "tenant_id", "app_id", "region_id", "biz_id"}, isLikelyKeyColumn, "channel_id")

	// Split suffixes by '_' to inspect segment count and shapes.
	segCounts := map[int]int{}
	for _, s := range suffixes {
		segCounts[len(strings.Split(s, "_"))]++
	}

	// Case 1: Single-segment suffixes (e.g. _000.._127, _20261207, _202612)
	if segCounts[1] == len(suffixes) {
		if countValidDates(suffixes, "20060102")*5 >= len(suffixes)*4 {
			return RuleDraft{
				LogicalTable:     prefix,
				Template:         fmt.Sprintf("~_{%s:yyyyMMdd}", dateCol),
				Kind:             "date_day",
				TableCount:       len(members),
				SampleTables:     samples,
				InferredColumn:   dateCol,
				CandidateColumns: cols,
			}
		}
		if countValidYearMonths(suffixes)*5 >= len(suffixes)*4 {
			return RuleDraft{
				LogicalTable:     prefix,
				Template:         fmt.Sprintf("~_{%s:yyyyMM}", dateCol),
				Kind:             "date_month",
				TableCount:       len(members),
				SampleTables:     samples,
				InferredColumn:   dateCol,
				CandidateColumns: cols,
			}
		}

		// Numeric shard suffixes: check zero-padding, min, max.
		minVal, maxVal, fixedWidth, hasLeadingZero, allInts := analyzeIntSuffixes(suffixes)
		if allInts {
			if minVal <= 1 && maxVal >= 1 && maxVal < 100000 {
				div := inferModDivisor(len(members), maxVal)
				fmtPart := ""
				if fixedWidth >= 2 && hasLeadingZero {
					fmtPart = ":" + strings.Repeat("0", fixedWidth)
				}
				return RuleDraft{
					LogicalTable:     prefix,
					Template:         fmt.Sprintf("~_{%s %% %d%s}", keyCol, div, fmtPart),
					Kind:             "mod",
					TableCount:       len(members),
					SampleTables:     samples,
					InferredColumn:   keyCol,
					CandidateColumns: cols,
				}
			}
			return RuleDraft{
				LogicalTable:     prefix,
				Template:         fmt.Sprintf("~_{%s:0}", dimCol),
				Kind:             "dim",
				TableCount:       len(members),
				SampleTables:     samples,
				InferredColumn:   dimCol,
				CandidateColumns: cols,
			}
		}
	}

	// Case 2: Two-segment suffixes (e.g. _2026_12, _101_20261207, _20261207_01)
	if segCounts[2] == len(suffixes) {
		seg0 := make([]string, len(suffixes))
		seg1 := make([]string, len(suffixes))
		for i, s := range suffixes {
			parts := strings.SplitN(s, "_", 2)
			seg0[i], seg1[i] = parts[0], parts[1]
		}

		// yyyy_MM
		if countValidYearMonthsJoined(seg0, seg1)*5 >= len(suffixes)*4 {
			return RuleDraft{
				LogicalTable:     prefix,
				Template:         fmt.Sprintf("~_{%s:yyyy_MM}", dateCol),
				Kind:             "date_month",
				TableCount:       len(members),
				SampleTables:     samples,
				InferredColumn:   dateCol,
				CandidateColumns: cols,
			}
		}

		// <dim>_<yyyyMMdd> (e.g. biz_detail_log_101_20261207)
		if countValidDates(seg1, "20060102")*5 >= len(suffixes)*4 {
			return RuleDraft{
				LogicalTable:     prefix,
				Template:         fmt.Sprintf("~_{%s:0}_{%s:yyyyMMdd}", dimCol, dateCol),
				Kind:             "dim_date",
				TableCount:       len(members),
				SampleTables:     samples,
				InferredColumn:   dimCol,
				SecondaryColumn:  dateCol,
				CandidateColumns: cols,
			}
		}

		// <yyyyMMdd>_<sub_seq> (e.g. biz_log_20261207_01)
		if countValidDates(seg0, "20060102")*5 >= len(suffixes)*4 {
			_, _, w, leadZero, _ := analyzeIntSuffixes(seg1)
			wildFmt := ":0"
			if w >= 2 && leadZero {
				wildFmt = ":" + strings.Repeat("0", w)
			}
			return RuleDraft{
				LogicalTable:     prefix,
				Template:         fmt.Sprintf("~_{%s:yyyyMMdd}_{*%s}", dateCol, wildFmt),
				Kind:             "date_sub",
				TableCount:       len(members),
				SampleTables:     samples,
				InferredColumn:   dateCol,
				CandidateColumns: cols,
			}
		}
	}

	// Case 3: Three-segment yyyy_MM_dd (e.g. report_2026_12_07)
	if segCounts[3] == len(suffixes) {
		joined := make([]string, len(suffixes))
		for i, s := range suffixes {
			joined[i] = strings.ReplaceAll(s, "_", "")
		}
		if countValidDates(joined, "20060102")*5 >= len(suffixes)*4 {
			return RuleDraft{
				LogicalTable:     prefix,
				Template:         fmt.Sprintf("~_{%s:yyyy_MM_dd}", dateCol),
				Kind:             "date_day",
				TableCount:       len(members),
				SampleTables:     samples,
				InferredColumn:   dateCol,
				CandidateColumns: cols,
			}
		}
	}

	return RuleDraft{
		LogicalTable:     prefix,
		Template:         fmt.Sprintf("~_{%s}", dimCol),
		Kind:             "dim",
		TableCount:       len(members),
		SampleTables:     samples,
		InferredColumn:   dimCol,
		CandidateColumns: cols,
	}
}

func countValidDates(list []string, layout string) int {
	valid := 0
	for _, s := range list {
		if len(s) != len(layout) || !isDigits(s) {
			continue
		}
		if tm, err := time.Parse(layout, s); err == nil && tm.Year() >= 1990 && tm.Year() <= 2099 {
			valid++
		}
	}
	return valid
}

func countValidYearMonths(list []string) int {
	valid := 0
	for _, s := range list {
		if len(s) != 6 || !isDigits(s) {
			continue
		}
		if tm, err := time.Parse("200601", s); err == nil && tm.Year() >= 1990 && tm.Year() <= 2099 {
			valid++
		}
	}
	return valid
}

func countValidYearMonthsJoined(years, months []string) int {
	valid := 0
	for i := range years {
		if len(years[i]) != 4 || len(months[i]) != 2 {
			continue
		}
		if tm, err := time.Parse("200601", years[i]+months[i]); err == nil && tm.Year() >= 1990 && tm.Year() <= 2099 {
			valid++
		}
	}
	return valid
}

func analyzeIntSuffixes(list []string) (minVal, maxVal int, fixedWidth int, hasLeadingZero bool, allInts bool) {
	if len(list) == 0 {
		return 0, 0, 0, false, false
	}
	fixedWidth = len(list[0])
	allInts = true
	for i, s := range list {
		if !isDigits(s) {
			return 0, 0, 0, false, false
		}
		if len(s) != fixedWidth {
			fixedWidth = 0
		}
		if len(s) > 1 && s[0] == '0' {
			hasLeadingZero = true
		}
		v, err := strconv.Atoi(s)
		if err != nil {
			return 0, 0, 0, false, false
		}
		if i == 0 || v < minVal {
			minVal = v
		}
		if i == 0 || v > maxVal {
			maxVal = v
		}
	}
	return minVal, maxVal, fixedWidth, hasLeadingZero, allInts
}

func inferModDivisor(count, maxVal int) int {
	candidate := maxVal + 1
	if count > candidate {
		candidate = count
	}
	for _, common := range []int{2, 4, 8, 10, 16, 32, 64, 100, 128, 256, 512, 1000, 1024, 2048, 4096} {
		if candidate <= common && maxVal >= common/2 {
			return common
		}
	}
	return candidate
}

func pickPreferredColumn(cols []string, preferred []string, pred func(string) bool, fallback string) string {
	if len(cols) == 0 {
		return fallback
	}
	lowerMap := make(map[string]string, len(cols))
	for _, c := range cols {
		lowerMap[strings.ToLower(c)] = c
	}
	for _, p := range preferred {
		if actual, ok := lowerMap[p]; ok {
			return actual
		}
	}
	for _, c := range cols {
		if pred(strings.ToLower(c)) {
			return c
		}
	}
	return fallback
}

func isLikelyDateColumn(lower string) bool {
	return strings.HasSuffix(lower, "_at") || strings.Contains(lower, "date") || strings.Contains(lower, "time") || lower == "dt"
}

func isLikelyKeyColumn(lower string) bool {
	return strings.HasSuffix(lower, "_id") || lower == "id" || strings.HasSuffix(lower, "_no")
}
