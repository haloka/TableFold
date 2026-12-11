package dba

import (
	"testing"

	"github.com/haloka/TableFold/internal/driver"
)

func TestNormalizeSettingValue(t *testing.T) {
	cases := []struct {
		name    string
		valA    string
		unitA   string
		valB    string
		unitB   string
		dialect driver.Dialect
		wantEq  bool
	}{
		{
			name:    "PG 8kB vs 16GB bytes equivalence",
			valA:    "2097152", unitA: "8kB",
			valB:    "16GB", unitB: "",
			dialect: driver.DialectPostgres,
			wantEq:  true,
		},
		{
			name:    "PG 2000ms vs 2s time equivalence",
			valA:    "2000", unitA: "ms",
			valB:    "2", unitB: "s",
			dialect: driver.DialectPostgres,
			wantEq:  true,
		},
		{
			name:    "MySQL ON vs 1 boolean equivalence",
			valA:    "ON", unitA: "",
			valB:    "1", unitB: "",
			dialect: driver.DialectMySQL,
			wantEq:  true,
		},
		{
			name:    "Different work_mem triggers diff",
			valA:    "64", unitA: "MB",
			valB:    "128", unitB: "MB",
			dialect: driver.DialectPostgres,
			wantEq:  false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := NormalizeSettingValue("innodb_print_all_deadlocks", tc.valA, tc.unitA, tc.dialect)
			b := NormalizeSettingValue("innodb_print_all_deadlocks", tc.valB, tc.unitB, tc.dialect)
			if (a == b) != tc.wantEq {
				t.Fatalf("normA=%q normB=%q, wantEq=%v", a, b, tc.wantEq)
			}
		})
	}

	t.Run("Arbitrary boolean setting ON vs 1 pair equivalence", func(t *testing.T) {
		a, b := normalizeSettingPair("performance_schema_show_processlist", "ON", "", driver.DialectMySQL, "1", "", driver.DialectMySQL)
		if a != b {
			t.Fatalf("expected pair equivalence, got normA=%q normB=%q", a, b)
		}
		a2, b2 := normalizeSettingPair("performance_schema_show_processlist", "OFF", "", driver.DialectMySQL, "1", "", driver.DialectMySQL)
		if a2 == b2 {
			t.Fatalf("expected mismatch for OFF vs 1, got both %q", a2)
		}
	})
}
