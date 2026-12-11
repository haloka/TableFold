package executor

import (
	"strings"
	"testing"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/i18n"
)

func TestGenerateSafeUpdateSQL_PrimaryKey(t *testing.T) {
	res := GenerateSafeUpdateSQL(UpdateSQLRequest{
		Dialect:      driver.DialectMySQL,
		Schema:       "app_db",
		Table:        "orders_042",
		TargetColumn: "status",
		HasNewValue:  true,
		NewValue:     "paid",
		RowValues: map[string]any{
			"id":     int64(10086),
			"status": "pending",
		},
		PrimaryKeys: []string{"id"},
	})

	if res.KeySource != "primary_key" || res.NeedsManualWhere {
		t.Fatalf("unexpected result metadata: %+v", res)
	}
	expected := "UPDATE `app_db`.`orders_042`\nSET `status` = 'paid'\nWHERE `id` = 10086\nLIMIT 1;"
	if res.SQL != expected {
		t.Fatalf("expected:\n%s\ngot:\n%s", expected, res.SQL)
	}
}

func TestGenerateSafeUpdateSQL_CompositeUniqueFallbackPG(t *testing.T) {
	res := GenerateSafeUpdateSQL(UpdateSQLRequest{
		Dialect:      driver.DialectPostgres,
		Schema:       "public",
		Table:        "ledger_001",
		TargetColumn: "memo",
		HasNewValue:  true,
		NewValue:     "O'Reilly",
		RowValues: map[string]any{
			"tenant_id": 7,
			"seq_no":    "TX-99",
			"memo":      "old",
		},
		UniqueKeys: [][]string{{"tenant_id", "seq_no"}},
	})

	if res.KeySource != "unique_key" || res.NeedsManualWhere {
		t.Fatalf("unexpected result metadata: %+v", res)
	}
	expected := "UPDATE \"public\".\"ledger_001\"\nSET \"memo\" = 'O''Reilly'\nWHERE \"tenant_id\" = 7 AND \"seq_no\" = 'TX-99';"
	if res.SQL != expected {
		t.Fatalf("expected:\n%s\ngot:\n%s", expected, res.SQL)
	}
}

func TestGenerateSafeUpdateSQL_NoKeyLeavesManualWhere(t *testing.T) {
	res := GenerateSafeUpdateSQL(UpdateSQLRequest{
		Dialect:      driver.DialectMySQL,
		Table:        "audit_log_20261207",
		TargetColumn: "note",
		RowValues: map[string]any{
			"note": "hello",
		},
	})

	if res.KeySource != "manual" || !res.NeedsManualWhere {
		t.Fatalf("expected manual fallback, got: %+v", res)
	}
	if !strings.Contains(res.SQL, "WHERE /* enter precise condition manually") {
		t.Fatalf("missing manual WHERE placeholder in SQL:\n%s", res.SQL)
	}
	resZh := GenerateSafeUpdateSQL(UpdateSQLRequest{
		Dialect:      driver.DialectMySQL,
		Table:        "audit_log_20261207",
		TargetColumn: "note",
		RowValues: map[string]any{
			"note": "hello",
		},
		Locale: i18n.LocaleZhCN,
	})
	if !strings.Contains(resZh.SQL, "WHERE /* 请手动填写精确条件（当前表无主键/唯一键） */") {
		t.Fatalf("missing zh-CN manual WHERE placeholder in SQL:\n%s", resZh.SQL)
	}
}

func TestGenerateSafeUpdateSQL_DialectBackslashEscaping(t *testing.T) {
	pgRes := GenerateSafeUpdateSQL(UpdateSQLRequest{
		Dialect:      driver.DialectPostgres,
		Schema:       "public",
		Table:        "files_001",
		TargetColumn: "path",
		HasNewValue:  true,
		NewValue:     `D:\backup`,
		RowValues:    map[string]any{"id": int64(1), "path": `C:\old`},
		PrimaryKeys:  []string{"id"},
	})
	if !strings.Contains(pgRes.SQL, `SET "path" = 'D:\backup'`) {
		t.Fatalf("PG must not double-escape backslashes, got:\n%s", pgRes.SQL)
	}

	myRes := GenerateSafeUpdateSQL(UpdateSQLRequest{
		Dialect:      driver.DialectMySQL,
		Schema:       "app_db",
		Table:        "files_001",
		TargetColumn: "path",
		HasNewValue:  true,
		NewValue:     `D:\backup`,
		RowValues:    map[string]any{"id": int64(1), "path": `C:\old`},
		PrimaryKeys:  []string{"id"},
	})
	if !strings.Contains(myRes.SQL, "SET `path` = 'D:\\\\backup'") {
		t.Fatalf("MySQL must escape backslashes, got:\n%s", myRes.SQL)
	}
}

func TestGenerateSafeUpdateSQL_RejectsTruncatedEnvelopeWriteback(t *testing.T) {
	truncEnv := driver.CellEnvelope{
		V: "truncated-64kb-prefix",
		K: driver.CellString,
		M: map[string]any{"truncated": true, "len": 120000},
	}
	res := GenerateSafeUpdateSQL(UpdateSQLRequest{
		Dialect:      driver.DialectSQLite,
		Schema:       "main",
		Table:        "docs",
		TargetColumn: "body",
		HasNewValue:  true,
		NewValue:     truncEnv,
		RowValues:    map[string]any{"id": int64(1), "body": truncEnv},
		PrimaryKeys:  []string{"id"},
	})
	if !res.NeedsManualWhere || strings.Contains(res.SQL, "truncated-64kb-prefix") || !strings.Contains(res.SQL, "exceeded 64KB and was truncated") {
		t.Fatalf("expected truncated target cell not to emit truncated literal, got %+v", res)
	}
	resZh := GenerateSafeUpdateSQL(UpdateSQLRequest{
		Dialect:      driver.DialectSQLite,
		Schema:       "main",
		Table:        "docs",
		TargetColumn: "body",
		HasNewValue:  true,
		NewValue:     truncEnv,
		RowValues:    map[string]any{"id": int64(1), "body": truncEnv},
		PrimaryKeys:  []string{"id"},
		Locale:       i18n.LocaleZhCN,
	})
	if !strings.Contains(resZh.SQL, "原值超过 64KB 已截断") {
		t.Fatalf("expected zh-CN truncated placeholder in SQL, got %+v", resZh)
	}

	// Truncated PK column must not be used in WHERE clause either.
	resKey := GenerateSafeUpdateSQL(UpdateSQLRequest{
		Dialect:      driver.DialectSQLite,
		Schema:       "main",
		Table:        "docs",
		TargetColumn: "title",
		HasNewValue:  true,
		NewValue:     "updated",
		RowValues: map[string]any{
			"id":    map[string]any{"v": "prefix", "k": "string", "m": map[string]any{"truncated": true}},
			"title": "old",
		},
		PrimaryKeys: []string{"id"},
	})
	if !resKey.NeedsManualWhere || resKey.KeySource != "manual" {
		t.Fatalf("expected truncated PK to fall back to manual WHERE, got %+v", resKey)
	}
}

func TestGenerateSafeUpdateSQL_PostgresCompositeScope(t *testing.T) {
	res := GenerateSafeUpdateSQL(UpdateSQLRequest{
		Dialect:      driver.DialectPostgres,
		Schema:       "orders_db/audit",
		Table:        "orders",
		TargetColumn: "status",
		HasNewValue:  true,
		NewValue:     "settled",
		RowValues: map[string]any{
			"id":     int64(42),
			"status": "open",
		},
		PrimaryKeys: []string{"id"},
	})

	if res.KeySource != "primary_key" || res.NeedsManualWhere {
		t.Fatalf("unexpected result metadata: %+v", res)
	}
	if strings.Contains(res.SQL, "orders_db/audit") {
		t.Fatalf("generated SQL must strip database prefix and not quote composite scope: %s", res.SQL)
	}
	expected := "UPDATE \"audit\".\"orders\"\nSET \"status\" = 'settled'\nWHERE \"id\" = 42;"
	if res.SQL != expected {
		t.Fatalf("expected:\n%s\ngot:\n%s", expected, res.SQL)
	}
}

func TestGenerateSafeDeleteSQL_PrimaryKeyAndShards(t *testing.T) {
	res := GenerateSafeDeleteSQL(DeleteSQLRequest{
		Dialect: driver.DialectMySQL,
		Schema:  "lottery_credit",
		Table:   "roomcard_game_result",
		RowValues: map[string]any{
			"id":      "213110168401458",
			"room_id": "60201",
		},
		PrimaryKeys: []string{"id"},
		RawNumericCols: map[string]bool{
			"id": true,
		},
	})
	if res.KeySource != "primary_key" || res.NeedsManualWhere {
		t.Fatalf("unexpected result metadata: %+v", res)
	}
	expected := "DELETE FROM `lottery_credit`.`roomcard_game_result`\nWHERE `id` = 213110168401458\nLIMIT 1;"
	if res.SQL != expected {
		t.Fatalf("expected:\n%s\ngot:\n%s", expected, res.SQL)
	}

	// Sharded physical table name + BIGINT string rawNumeric preserved without quoting
	shardRes := GenerateSafeDeleteSQL(DeleteSQLRequest{
		Dialect: driver.DialectMySQL,
		Schema:  "app_core",
		Table:   "biz_detail_log_20261205",
		RowValues: map[string]any{
			"id": "9007199254740993",
		},
		PrimaryKeys:    []string{"id"},
		RawNumericCols: map[string]bool{"id": true},
	})
	expectedShard := "DELETE FROM `app_core`.`biz_detail_log_20261205`\nWHERE `id` = 9007199254740993\nLIMIT 1;"
	if shardRes.SQL != expectedShard {
		t.Fatalf("expected:\n%s\ngot:\n%s", expectedShard, shardRes.SQL)
	}
}

func TestGenerateSafeDeleteSQL_CompositeUKPostgresAndFallbacks(t *testing.T) {
	pgRes := GenerateSafeDeleteSQL(DeleteSQLRequest{
		Dialect: driver.DialectPostgres,
		Schema:  "orders_db/audit",
		Table:   "orders",
		RowValues: map[string]any{
			"tenant_id": 7,
			"seq_no":    "TX-99",
		},
		UniqueKeys: [][]string{{"tenant_id", "seq_no"}},
	})
	if pgRes.KeySource != "unique_key" || pgRes.NeedsManualWhere {
		t.Fatalf("unexpected metadata: %+v", pgRes)
	}
	expectedPG := "DELETE FROM \"audit\".\"orders\"\nWHERE \"tenant_id\" = 7 AND \"seq_no\" = 'TX-99';"
	if pgRes.SQL != expectedPG {
		t.Fatalf("expected:\n%s\ngot:\n%s", expectedPG, pgRes.SQL)
	}

	// No-PK manual fallback with deterministic ref comment in en & zh-CN
	enNoKey := GenerateSafeDeleteSQL(DeleteSQLRequest{
		Dialect: driver.DialectMySQL,
		Table:   "tmp_audit_log",
		RowValues: map[string]any{
			"room_id": "60201",
			"note":    "hello",
		},
	})
	if enNoKey.KeySource != "manual" || !enNoKey.NeedsManualWhere {
		t.Fatalf("expected manual fallback, got: %+v", enNoKey)
	}
	if !strings.Contains(enNoKey.SQL, "WHERE /* enter precise condition manually") || !strings.Contains(enNoKey.SQL, "-- ref: note = 'hello', room_id = '60201'") {
		t.Fatalf("unexpected en manual delete SQL:\n%s", enNoKey.SQL)
	}

	zhNoKey := GenerateSafeDeleteSQL(DeleteSQLRequest{
		Dialect: driver.DialectMySQL,
		Table:   "tmp_audit_log",
		RowValues: map[string]any{
			"room_id": "60201",
		},
		Locale: i18n.LocaleZhCN,
	})
	if !strings.Contains(zhNoKey.SQL, "WHERE /* 请手动填写精确条件（当前表无主键/唯一键） */") {
		t.Fatalf("missing zh-CN manual WHERE placeholder:\n%s", zhNoKey.SQL)
	}

	// Truncated PK must fall back to manual WHERE
	truncKey := GenerateSafeDeleteSQL(DeleteSQLRequest{
		Dialect: driver.DialectSQLite,
		Schema:  "main",
		Table:   "docs",
		RowValues: map[string]any{
			"id":   map[string]any{"v": "prefix", "k": "string", "m": map[string]any{"truncated": true}},
			"note": "keep",
		},
		PrimaryKeys: []string{"id"},
	})
	if !truncKey.NeedsManualWhere || truncKey.KeySource != "manual" {
		t.Fatalf("expected truncated PK to fall back to manual, got: %+v", truncKey)
	}
}
