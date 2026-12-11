package executor

import (
	"strings"
	"testing"

	"github.com/haloka/TableFold/internal/driver"
)

func TestGuardDetectsSubqueryWhereBypass(t *testing.T) {
	// Critical P0 case: subquery has WHERE, outer UPDATE does NOT.
	bypassSQL := `UPDATE orders SET amount = (SELECT max(amount) FROM orders_bak WHERE id = 1)`
	meta := AnalyzeStatement(bypassSQL)
	if !meta.IsUnboundedWrite {
		t.Fatalf("expected IsUnboundedWrite=true for subquery WHERE bypass, got %+v", meta)
	}

	// Valid top-level WHERE must pass.
	safeSQL := `UPDATE orders SET amount = (SELECT max(amount) FROM orders_bak WHERE id = 1) WHERE id = 42`
	meta2 := AnalyzeStatement(safeSQL)
	if meta2.IsUnboundedWrite || !meta2.HasTopLevelWhere {
		t.Fatalf("expected safe top-level WHERE, got %+v", meta2)
	}

	// PostgreSQL dollar-quoted string containing WHERE must NOT fool the guard.
	pgBypass := `UPDATE notes SET body = $$hello WHERE id = 1$$`
	meta3 := AnalyzeStatement(pgBypass)
	if !meta3.IsUnboundedWrite {
		t.Fatalf("expected IsUnboundedWrite=true for PG dollar-quoted string, got %+v", meta3)
	}

	// TRUNCATE / DROP marked as high-risk DDL.
	dropMeta := AnalyzeStatement(`DROP TABLE orders_001;`)
	if dropMeta.Kind != KindDDL || !dropMeta.IsHighRiskDDL {
		t.Fatalf("expected high risk DDL, got %+v", dropMeta)
	}
}

func TestSplitStatementsHandlesShardHintAndDollarQuotes(t *testing.T) {
	script := `-- leading comment
/*+ SHARD(channel_id=101, start_date=20261201) */
SELECT id, amount FROM @biz_detail_log WHERE note <> $$a;b$$ LIMIT 200;

SELECT COUNT(*) FROM sys_config;
`
	stmts := SplitStatements(script)
	if len(stmts) != 2 {
		t.Fatalf("expected 2 statements, got %d: %+v", len(stmts), stmts)
	}
	meta := AnalyzeStatement(stmts[0].Text)
	if meta.LogicalTable != "@biz_detail_log" || meta.ShardHint["channel_id"] != "101" {
		t.Fatalf("unexpected logical/hint parse: %+v", meta)
	}
}

func TestGuardDetectsWithCTEWritesCommaJoinLimitAndPGQuotes(t *testing.T) {
	// 1. PG data-modifying CTE (WITH ... DELETE ... RETURNING ...)
	pgCTE := `WITH d AS (DELETE FROM orders RETURNING id) SELECT count(*) FROM d`
	m1 := AnalyzeStatementWithDialect(pgCTE, driver.DialectPostgres)
	if m1.Kind != KindWrite || !m1.IsUnboundedWrite {
		t.Fatalf("expected PG data-modifying CTE to be flagged as unbounded write, got %+v", m1)
	}

	// Safe PG CTE with WHERE inside DELETE
	pgSafeCTE := `WITH d AS (DELETE FROM orders WHERE status = 'old' RETURNING id) SELECT count(*) FROM d`
	m2 := AnalyzeStatementWithDialect(pgSafeCTE, driver.DialectPostgres)
	if m2.Kind != KindWrite || m2.IsUnboundedWrite {
		t.Fatalf("expected bounded PG CTE write, got %+v", m2)
	}

	// 2. MySQL 8 WITH ... DELETE without outer WHERE
	myCTE := `WITH x AS (SELECT 1) DELETE FROM orders`
	m3 := AnalyzeStatementWithDialect(myCTE, driver.DialectMySQL)
	if m3.Kind != KindWrite || !m3.IsUnboundedWrite {
		t.Fatalf("expected MySQL WITH DELETE to be flagged as unbounded write, got %+v", m3)
	}

	// 3. Comma join FROM a, b marked as HasJoin=true
	cj := AnalyzeStatementWithDialect(`SELECT o.id, u.id FROM orders o, users u WHERE o.user_id = u.id`, driver.DialectMySQL)
	if !cj.HasJoin || len(cj.ReferencedTables) < 2 {
		t.Fatalf("expected comma join HasJoin=true and 2 tables, got %+v", cj)
	}

	// 4. Column named credit_limit is NOT truncated by StripTrailingOrderLimit
	colSQL := `SELECT id, credit_limit FROM accounts WHERE region = 'cn' ORDER BY id DESC LIMIT 50;`
	stripped := StripTrailingOrderLimit(colSQL, driver.DialectPostgres)
	expected := `SELECT id, credit_limit FROM accounts WHERE region = 'cn'`
	if stripped != expected {
		t.Fatalf("StripTrailingOrderLimit truncated column or mismatched:\ngot:  %q\nwant: %q", stripped, expected)
	}

	// 5. PostgreSQL standard_conforming_strings: backslash before closing quote does NOT escape quote!
	pgScript := `SELECT 'C:\backup\'; DROP TABLE orders;`
	stmts := SplitStatementsWithDialect(pgScript, driver.DialectPostgres)
	if len(stmts) != 2 || !strings.Contains(stmts[1].Text, "DROP TABLE orders") {
		t.Fatalf("PG backslash quote split failed: got %d stmts: %+v", len(stmts), stmts)
	}
}
