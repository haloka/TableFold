package audit

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/haloka/TableFold/internal/store"
)

func TestRedactSecrets(t *testing.T) {
	cases := []struct {
		in      string
		mustNot string
		mustHas string
	}{
		{
			in:      `CREATE USER 'app'@'%' IDENTIFIED BY 'SuperSecret123!';`,
			mustNot: "SuperSecret123!",
			mustHas: "IDENTIFIED BY '***'",
		},
		{
			in:      `ALTER ROLE dba_user WITH PASSWORD 'pg_top_secret';`,
			mustNot: "pg_top_secret",
			mustHas: "WITH PASSWORD '***'",
		},
		{
			in:      `db.createUser({ user: "admin", pwd: "mongoPassword!", roles: [] })`,
			mustNot: "mongoPassword!",
			mustHas: `pwd: '***'`,
		},
		{
			in:      `ATTACH DATABASE 'file:/tmp/enc.db?hexkey=deadbeef1234' AS enc;`,
			mustNot: "deadbeef1234",
			mustHas: "hexkey=***",
		},
		{
			in:      `CREATE USER "app"@"%" IDENTIFIED BY "DoubleQuoteSecret!";`,
			mustNot: "DoubleQuoteSecret!",
			mustHas: "IDENTIFIED BY '***'",
		},
		{
			in:      `ALTER USER 'app'@'%' IDENTIFIED BY 'newSecret123' REPLACE 'oldSecret456';`,
			mustNot: "oldSecret456",
			mustHas: "REPLACE '***'",
		},
		{
			in:      `SET PASSWORD FOR 'app'@'%' = 'setPwdSecret';`,
			mustNot: "setPwdSecret",
			mustHas: "SET PASSWORD FOR 'app'@'%' = '***'",
		},
		{
			in:      `SET PASSWORD = PASSWORD('legacyFuncSecret');`,
			mustNot: "legacyFuncSecret",
			mustHas: "SET PASSWORD=***",
		},
		{
			in:      `ALTER ROLE dba WITH ENCRYPTED PASSWORD $pg$dollarSecret!$pg$;`,
			mustNot: "dollarSecret!",
			mustHas: "WITH ENCRYPTED PASSWORD '***'",
		},
		{
			in:      `PRAGMA key = 'sqliteKeySecret'; PRAGMA main.rekey('sqliteRekeySecret');`,
			mustNot: "sqliteKeySecret",
			mustHas: "PRAGMA key = '***'",
		},
		{
			in:      `PRAGMA main.rekey('sqliteRekeySecret');`,
			mustNot: "sqliteRekeySecret",
			mustHas: "PRAGMA main.rekey('***')",
		},
		{
			in:      `ATTACH DATABASE '/tmp/enc.db' AS enc KEY 'attachKeySecret';`,
			mustNot: "attachKeySecret",
			mustHas: "KEY '***'",
		},
		{
			in:      `SELECT * FROM mysql_fdw('postgres://admin:uriPass999@192.0.2.1:5432/prod?key=queryKey888');`,
			mustNot: "uriPass999",
			mustHas: "postgres://admin:***@192.0.2.1:5432/prod?key=***",
		},
		{
			in:      `db.getSiblingDB("admin").changeUserPassword("app", "mongoNewPwd!99")`,
			mustNot: "mongoNewPwd!99",
			mustHas: `changeUserPassword("app", '***')`,
		},
		{
			in:      `AUTH default myRedisPass999`,
			mustNot: "myRedisPass999",
			mustHas: "AUTH default '***'",
		},
		{
			in:      `HELLO 3 AUTH admin helloSecret!`,
			mustNot: "helloSecret!",
			mustHas: "HELLO 3 AUTH admin '***'",
		},
		{
			in:      `CONFIG SET requirepass "cfgSecret!1"`,
			mustNot: "cfgSecret!1",
			mustHas: "CONFIG SET requirepass '***'",
		},
		{
			in:      `ACL SETUSER app on >aclTopSecret! ~* +@all`,
			mustNot: "aclTopSecret!",
			mustHas: ">***",
		},
		{
			in:      `ACL SETUSER app on ">my secret \"pass\"!" ~* +@read`,
			mustNot: "secret",
			mustHas: ">***",
		},
		{
			in:      `MIGRATE 192.0.2.2 6379 k1 0 5000 AUTH2 repl passMig!`,
			mustNot: "passMig!",
			mustHas: "AUTH2 repl '***'",
		},
		{
			in:      `rediss://:uriRedisSecret@redis.internal:6379/0`,
			mustNot: "uriRedisSecret",
			mustHas: "rediss://:***@redis.internal:6379/0",
		},
	}

	for _, tc := range cases {
		got := RedactSecrets(tc.in)
		if strings.Contains(got, tc.mustNot) {
			t.Fatalf("secret %q leaked in %q", tc.mustNot, got)
		}
		if !strings.Contains(got, tc.mustHas) {
			t.Fatalf("expected masked pattern %q in %q", tc.mustHas, got)
		}
	}

	// Non-secret WHERE key = '...' queries must NOT be falsely redacted.
	benign := `SELECT * FROM app_config WHERE key = 'dark_mode';`
	if got := RedactSecrets(benign); got != benign {
		t.Fatalf("unexpected redaction of benign query: got %q want %q", got, benign)
	}
}

func TestClientAddrAndExportRecords(t *testing.T) {
	ctx := WithClientAddr(context.Background(), "198.51.100.14")
	if got := ClientAddrFromContext(ctx, "desktop"); got != "198.51.100.14" {
		t.Fatalf("got client addr %q, want 198.51.100.14", got)
	}
	if got := ClientAddrFromContext(context.Background(), "desktop"); got != "local" {
		t.Fatalf("got default client addr %q, want local", got)
	}

	recs := []store.AuditRecord{
		{
			ID:         1,
			At:         "2026-12-09 12:00:00",
			OSUser:     "dba",
			ClientAddr: "198.51.100.14",
			ConnID:     "prod-mysql",
			Env:        "PROD",
			Action:     "applyPlan:privilege_edit",
			Risk:       "high",
			Statement:  "ALTER USER 'app'@'%' IDENTIFIED BY '***';",
			StmtHash:   "abcdef01",
			Affected:   0,
			Result:     "ok",
			DurationMs: 12,
		},
	}

	csvOut, err := ExportRecords(recs, "csv")
	if err != nil {
		t.Fatalf("ExportRecords csv: %v", err)
	}
	if !strings.HasPrefix(csvOut, "\uFEFF") || !strings.Contains(csvOut, "198.51.100.14") {
		t.Fatalf("unexpected csv export: %q", csvOut)
	}

	jsonlOut, err := ExportRecords(recs, "jsonl")
	if err != nil {
		t.Fatalf("ExportRecords jsonl: %v", err)
	}
	var parsed store.AuditRecord
	if err := json.Unmarshal([]byte(strings.TrimSpace(jsonlOut)), &parsed); err != nil {
		t.Fatalf("unmarshal jsonl: %v", err)
	}
	if parsed.ClientAddr != "198.51.100.14" || parsed.Action != "applyPlan:privilege_edit" {
		t.Fatalf("unexpected jsonl parsed record: %+v", parsed)
	}
}
