package dba

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/i18n"
)

// SettingDiffItem compares one setting parameter between instance A and instance B.
type SettingDiffItem struct {
	Name            string `json:"name"`
	ValueA          string `json:"valueA"`
	UnitA           string `json:"unitA,omitempty"`
	ValueB          string `json:"valueB"`
	UnitB           string `json:"unitB,omitempty"`
	NormalizedA     string `json:"normalizedA,omitempty"`
	NormalizedB     string `json:"normalizedB,omitempty"`
	Different       bool   `json:"different"`
	UnitEquivalent  bool   `json:"unitEquivalent,omitempty"` // raw text differs (e.g. 2097152*8kB vs 16GB) yet normalized equals
	MissingInA      bool   `json:"missingInA,omitempty"`
	MissingInB      bool   `json:"missingInB,omitempty"`
	Ignored         bool   `json:"ignored,omitempty"`
	Description     string `json:"description,omitempty"`
}

// SettingsDiffReport bundles a dual-instance configuration comparison.
type SettingsDiffReport struct {
	ConnA      string            `json:"connA"`
	ConnB      string            `json:"connB"`
	Engine     driver.Dialect    `json:"engine"`
	TotalCount int               `json:"totalCount"`
	DiffCount  int               `json:"diffCount"`
	IgnoreList []string          `json:"ignoreList"`
	Items      []SettingDiffItem `json:"items"`
}

// DefaultSettingsIgnoreList returns host/identity parameters ignored during instance-to-instance config comparison.
func DefaultSettingsIgnoreList() []string {
	return []string{
		"server_id",
		"server_uuid",
		"hostname",
		"port",
		"datadir",
		"basedir",
		"socket",
		"pid_file",
		"gtid_executed",
		"gtid_purged",
		"data_directory",
		"hba_file",
		"ident_file",
		"config_file",
		"external_pid_file",
		"cluster_name",
	}
}

// CompareSettings compares live parameters of two same-engine connections with unit normalization and ignore filtering.
func CompareSettings(ctx context.Context, drvA, drvB driver.DBDriver, onlyDiff bool, ignoreList []string) (*SettingsDiffReport, error) {
	if drvA.Dialect() != drvB.Dialect() &&
		!((drvA.Dialect() == driver.DialectMySQL || drvA.Dialect() == driver.DialectMariaDB) &&
			(drvB.Dialect() == driver.DialectMySQL || drvB.Dialect() == driver.DialectMariaDB)) {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.sdiff_engine_mismatch", drvA.Dialect(), drvB.Dialect()))
	}

	if ignoreList == nil {
		ignoreList = DefaultSettingsIgnoreList()
	}
	ignoreSet := make(map[string]bool, len(ignoreList))
	for _, k := range ignoreList {
		clean := strings.ToLower(strings.TrimSpace(k))
		if clean != "" {
			ignoreSet[clean] = true
		}
	}

	listA, err := ListSettings(ctx, drvA, "")
	if err != nil {
		return nil, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.sdiff_read_a_failed"), err)
	}
	listB, err := ListSettings(ctx, drvB, "")
	if err != nil {
		return nil, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.sdiff_read_b_failed"), err)
	}

	mapA := make(map[string]Setting, len(listA))
	for _, s := range listA {
		mapA[s.Name] = s
	}
	mapB := make(map[string]Setting, len(listB))
	for _, s := range listB {
		mapB[s.Name] = s
	}

	keysMap := make(map[string]bool, len(mapA)+len(mapB))
	for k := range mapA {
		keysMap[k] = true
	}
	for k := range mapB {
		keysMap[k] = true
	}
	keys := make([]string, 0, len(keysMap))
	for k := range keysMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	rep := &SettingsDiffReport{
		ConnA:      drvA.Profile().Name,
		ConnB:      drvB.Profile().Name,
		Engine:     drvA.Dialect(),
		IgnoreList: ignoreList,
		Items:      []SettingDiffItem{},
	}

	for _, k := range keys {
		ignored := ignoreSet[strings.ToLower(k)]
		sA, okA := mapA[k]
		sB, okB := mapB[k]
		normA, normB := normalizeSettingPair(k, sA.Value, sA.Unit, drvA.Dialect(), sB.Value, sB.Unit, drvB.Dialect())

		rawDiff := !okA || !okB || strings.TrimSpace(sA.Value) != strings.TrimSpace(sB.Value) || strings.TrimSpace(sA.Unit) != strings.TrimSpace(sB.Unit)
		diff := (!okA || !okB || normA != normB) && !ignored
		unitEq := okA && okB && rawDiff && normA == normB

		if !ignored {
			rep.TotalCount++
			if diff {
				rep.DiffCount++
			}
		}
		if onlyDiff && !diff {
			continue
		}

		desc := sA.Description
		if desc == "" {
			desc = sB.Description
		}
		rep.Items = append(rep.Items, SettingDiffItem{
			Name:           k,
			ValueA:         sA.Value,
			UnitA:          sA.Unit,
			ValueB:         sB.Value,
			UnitB:          sB.Unit,
			NormalizedA:    normA,
			NormalizedB:    normB,
			Different:      diff,
			UnitEquivalent: unitEq,
			MissingInA:     !okA,
			MissingInB:     !okB,
			Ignored:        ignored,
			Description:    desc,
		})
	}
	return rep, nil
}

// normalizeSettingPair normalizes both sides and coerces "1"/"0" to bool when paired with an explicit bool ("ON"/"OFF"/"true"/"false").
func normalizeSettingPair(name, valA, unitA string, dA driver.Dialect, valB, unitB string, dB driver.Dialect) (string, string) {
	normA := NormalizeSettingValue(name, valA, unitA, dA)
	normB := NormalizeSettingValue(name, valB, unitB, dB)
	isBool := func(s string) bool { return s == "bool:true" || s == "bool:false" }
	coerceNumericBool := func(s string) string {
		if s == "1" {
			return "bool:true"
		}
		if s == "0" {
			return "bool:false"
		}
		return s
	}
	if isBool(normA) && (normB == "1" || normB == "0") {
		normB = coerceNumericBool(normB)
	} else if isBool(normB) && (normA == "1" || normA == "0") {
		normA = coerceNumericBool(normA)
	}
	return normA, normB
}

var reHumanUnit = regexp.MustCompile(`^\s*(-?\d+(?:\.\d+)?)\s*([A-Za-z]+)?\s*$`)

// NormalizeSettingValue canonicalizes PG units (8kB, MB, ms, s) and boolean values for accurate instance comparison.
func NormalizeSettingValue(name, value, unit string, dialect driver.Dialect) string {
	v := strings.TrimSpace(value)
	u := strings.TrimSpace(unit)

	switch strings.ToLower(v) {
	case "on", "true":
		return "bool:true"
	case "off", "false":
		return "bool:false"
	case "1":
		if isLikelyBooleanSetting(name) {
			return "bool:true"
		}
	case "0":
		if isLikelyBooleanSetting(name) {
			return "bool:false"
		}
	}

	// Numeric value with explicit PG unit (e.g. shared_buffers setting="2097152", unit="8kB")
	if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		if mult, kind := unitMultiplier(u); kind != "" {
			return fmt.Sprintf("%s:%d", kind, n*mult)
		}
	}

	// Inline unit suffix e.g. "16GB", "256MB", "500ms", "2s"
	if m := reHumanUnit.FindStringSubmatch(v); len(m) >= 3 && m[2] != "" {
		if f, err := strconv.ParseFloat(m[1], 64); err == nil {
			if mult, kind := unitMultiplier(m[2]); kind != "" {
				return fmt.Sprintf("%s:%d", kind, int64(f*float64(mult)))
			}
		}
	}

	return strings.TrimSpace(v)
}

func unitMultiplier(unit string) (int64, string) {
	switch strings.ToLower(strings.TrimSpace(unit)) {
	case "b":
		return 1, "bytes"
	case "8kb":
		return 8192, "bytes"
	case "kb":
		return 1024, "bytes"
	case "mb":
		return 1024 * 1024, "bytes"
	case "gb":
		return 1024 * 1024 * 1024, "bytes"
	case "tb":
		return 1024 * 1024 * 1024 * 1024, "bytes"
	case "ms":
		return 1, "ms"
	case "s":
		return 1000, "ms"
	case "min":
		return 60 * 1000, "ms"
	case "h":
		return 3600 * 1000, "ms"
	case "d":
		return 86400 * 1000, "ms"
	default:
		return 1, ""
	}
}

func isLikelyBooleanSetting(name string) bool {
	lower := strings.ToLower(name)
	for _, prefix := range []string{"innodb_print_all_", "innodb_strict_", "autocommit", "read_only", "super_read_only", "slow_query_log", "general_log", "log_bin", "gtid_mode", "enforce_gtid_consistency"} {
		if strings.HasPrefix(lower, prefix) || lower == prefix {
			return true
		}
	}
	return false
}
