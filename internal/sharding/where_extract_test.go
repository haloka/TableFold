package sharding

import "testing"

func TestExtractParamsFromWhereAndMerge(t *testing.T) {
	rule := Rule{
		ID:           "composite_test",
		LogicalTable: "metric_rollup",
		Strategy: Strategy{
			Type:   StrategyCompositeMod,
			Params: []string{"bucket", "tenant_id"},
			Branches: map[string]BranchRule{
				"1m": {Divisor: 128, Template: "metric_rollup_1m_%03d"},
			},
		},
		WhereBindings: []WhereBinding{
			{Param: "bucket", Column: "metric_bucket", Op: "=", ValueType: "string"},
			{Param: "tenant_id", Column: "tenant_id", Op: "=", ValueType: "number"},
		},
	}

	sqlText := `
		/*+ SHARD(bucket=, tenant_id=) */
		SELECT *
		FROM @metric_rollup
		WHERE metric_bucket = '1m'
		  AND tenant_id = 1000037
		ORDER BY id DESC
		LIMIT 200;
	`
	got := ExtractParamsFromWhere(sqlText, rule)
	if got["bucket"] != "1m" || got["tenant_id"] != "1000037" {
		t.Fatalf("unexpected WHERE extraction: %+v", got)
	}

	// Placeholder comment should NOT extract a bogus value.
	placeholderSQL := `SELECT * FROM @metric_rollup WHERE metric_bucket = '1m' AND tenant_id = /* 填 tenant_id */ ORDER BY id DESC;`
	got2 := ExtractParamsFromWhere(placeholderSQL, rule)
	if got2["bucket"] != "1m" || got2["tenant_id"] != "" {
		t.Fatalf("placeholder comment should not match: %+v", got2)
	}

	// Explicit SHARD hint wins over WHERE when non-empty.
	merged := MergeParams(map[string]string{"bucket": "3m", "tenant_id": ""}, got)
	if merged["bucket"] != "3m" || merged["tenant_id"] != "1000037" {
		t.Fatalf("MergeParams mismatch: %+v", merged)
	}

	// Top-level OR must abort extraction so no shard is dropped.
	orSQL := `SELECT * FROM @metric_rollup WHERE (metric_bucket = '1m' AND tenant_id = 1000037) OR tenant_id = 999;`
	if orGot := ExtractParamsFromWhere(orSQL, rule); len(orGot) != 0 {
		t.Fatalf("OR predicate should abort WHERE param extraction, got %+v", orGot)
	}

	// Top-level NOT must abort extraction.
	notSQL := `SELECT * FROM @metric_rollup WHERE NOT tenant_id = 1000037;`
	if notGot := ExtractParamsFromWhere(notSQL, rule); len(notGot) != 0 {
		t.Fatalf("NOT predicate should abort WHERE param extraction, got %+v", notGot)
	}

	// Nested subquery inside IN (...) must NOT leak tenant_id, while top-level AND metric_bucket still extracts.
	subSQL := `SELECT * FROM @metric_rollup WHERE metric_bucket = '1m' AND id IN (SELECT id FROM other_tbl WHERE tenant_id = 42);`
	subGot := ExtractParamsFromWhere(subSQL, rule)
	if subGot["bucket"] != "1m" || subGot["tenant_id"] != "" {
		t.Fatalf("subquery inside IN(...) leaked param: %+v", subGot)
	}

	// v1 rules must NOT receive pipe/range/wildcard encoded values from IN/BETWEEN/LIKE,
	// while single-item IN (...) is safe to unwrap as an exact equality.
	multiIn := ExtractParamsFromWhere(`SELECT * FROM @metric_rollup WHERE metric_bucket IN ('1m', '5m') AND tenant_id BETWEEN 10 AND 20;`, rule)
	if len(multiIn) != 0 {
		t.Fatalf("v1 rule should ignore multi-value IN and BETWEEN, got %+v", multiIn)
	}
	likeGot := ExtractParamsFromWhere(`SELECT * FROM @metric_rollup WHERE metric_bucket LIKE '1%';`, rule)
	if len(likeGot) != 0 {
		t.Fatalf("v1 rule should ignore LIKE prefix, got %+v", likeGot)
	}
	singleIn := ExtractParamsFromWhere(`SELECT * FROM @metric_rollup WHERE metric_bucket IN ('1m') AND tenant_id IN (1000037);`, rule)
	if singleIn["bucket"] != "1m" || singleIn["tenant_id"] != "1000037" {
		t.Fatalf("expected single-value IN unwrapped for v1 rule, got %+v", singleIn)
	}
}
