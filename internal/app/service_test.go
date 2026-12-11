package app

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/executor"
	"github.com/haloka/TableFold/internal/jobs"
	"github.com/haloka/TableFold/internal/sharding"
	"github.com/haloka/TableFold/internal/store"
)

func TestTableFoldService_EndToEnd(t *testing.T) {
	t.Setenv("TABLEFOLD_DATA_DIR", t.TempDir())
	t.Setenv("TABLEFOLD_VAULT_PASSPHRASE", "test-vault-pass")

	svc, err := NewTableFoldService("server", "0.1.0-test")
	if err != nil {
		t.Fatalf("NewTableFoldService: %v", err)
	}
	defer svc.Close()

	// 1. AppInfo
	info := svc.AppInfo()
	if info.License != "GPL-3.0-or-later" || info.Mode != "server" || info.CredBackend != "file-vault" {
		t.Fatalf("unexpected AppInfo: %+v", info)
	}

	// 2. Connections CRUD + secret preservation on empty password update
	saved, err := svc.SaveConnection(SaveConnectionRequest{
		Profile: driver.ConnectionProfile{
			Name:     "local-mysql-dev",
			Dialect:  driver.DialectMySQL,
			Env:      driver.EnvDev,
			Host:     "127.0.0.1",
			Port:     3306,
			User:     "root",
			Database: "app_core",
			ReadOnly: true,
		},
		Secrets: driver.Secrets{Password: "super-secret-123"},
	})
	if err != nil {
		t.Fatalf("SaveConnection: %v", err)
	}

	// Update name without re-supplying password; secret should stay intact.
	saved.Name = "local-mysql-dev-updated"
	updated, err := svc.SaveConnection(SaveConnectionRequest{
		Profile: saved,
		Secrets: driver.Secrets{},
	})
	if err != nil {
		t.Fatalf("SaveConnection update: %v", err)
	}
	if sec := svc.loadSecrets(updated.CredentialRef); sec.Password != "super-secret-123" {
		t.Fatalf("expected password preserved, got %q", sec.Password)
	}

	conns, err := svc.ListConnections()
	if err != nil || len(conns) != 1 || conns[0].Name != "local-mysql-dev-updated" {
		t.Fatalf("ListConnections mismatch: %+v err=%v", conns, err)
	}

	// 3. Rule pack YAML validate / save / preview (mod + goja script) / expand UNION ALL
	sampleYAML := `version: 1
name: "team-sharding"
rules:
  - id: wallet-mod
    logical_table: wallet_transactions
    group_pattern: '^wallet_transactions_(\d{3})$'
    strategy:
      type: mod
      params: [user_id]
      divisor: 128
      format: "wallet_transactions_%03d"
  - id: custom-js
    logical_table: tenant_events
    group_pattern: '^tenant_events_t\d+_\d{2}$'
    strategy:
      type: script
      params: [tenant_id, bucket]
      code: |
        function route(params) {
          var b = parseInt(params.bucket, 10) % 4;
          var pad = b < 10 ? "0" + b : "" + b;
          return ["tenant_events_t" + params.tenant_id + "_" + pad];
        }
`
	if _, err := svc.ValidateRulePackYAML(sampleYAML); err != nil {
		t.Fatalf("ValidateRulePackYAML: %v", err)
	}
	pack, err := svc.SaveRulePackYAML(saved.ID, "app_core", sampleYAML)
	if err != nil || len(pack.Rules) != 2 {
		t.Fatalf("SaveRulePackYAML: pack=%+v err=%v", pack, err)
	}
	rawBack, err := svc.GetRulePackYAML(saved.ID, "app_core")
	if err != nil || !strings.Contains(rawBack, "wallet_transactions") {
		t.Fatalf("GetRulePackYAML: err=%v", err)
	}
	otherRaw, err := svc.GetRulePackYAML(saved.ID, "other_db")
	if err != nil || otherRaw != "" {
		t.Fatalf("expected other_db rule pack empty, got %q err=%v", otherRaw, err)
	}
	if _, err := svc.PreviewRoute(RoutePreviewRequest{
		ConnID:       saved.ID,
		Schema:       "other_db",
		LogicalTable: "@wallet_transactions",
		Params:       map[string]string{"user_id": "1000037"},
	}); err == nil {
		t.Fatalf("expected PreviewRoute on unconfigured other_db to fail")
	}

	routeMod, err := svc.PreviewRoute(RoutePreviewRequest{
		ConnID:       saved.ID,
		Schema:       "app_core",
		LogicalTable: "@wallet_transactions",
		Params:       map[string]string{"user_id": "1000037"},
	})
	if err != nil || len(routeMod.Tables) != 1 || routeMod.Tables[0] != "wallet_transactions_101" {
		t.Fatalf("PreviewRoute mod mismatch: %+v err=%v", routeMod, err)
	}

	routeJS, err := svc.PreviewRoute(RoutePreviewRequest{
		ConnID:       saved.ID,
		Schema:       "app_core",
		LogicalTable: "@tenant_events",
		Params:       map[string]string{"tenant_id": "9", "bucket": "7"},
	})
	if err != nil || len(routeJS.Tables) != 1 || routeJS.Tables[0] != "tenant_events_t9_03" {
		t.Fatalf("PreviewRoute script mismatch: %+v err=%v", routeJS, err)
	}

	unionSQL, err := svc.ExpandUnionAll(ExpandUnionAllRequest{
		ConnID:       saved.ID,
		Schema:       "app_core",
		LogicalTable: "@wallet_transactions",
		SQL:          "SELECT id, amount FROM @wallet_transactions WHERE status = 'SETTLED' ORDER BY id DESC LIMIT 20;",
		Params:       map[string]string{"user_id": "1000037"},
	})
	if err != nil || !strings.Contains(unionSQL, "`wallet_transactions_101`") {
		t.Fatalf("ExpandUnionAll failed: sql=%s err=%v", unionSQL, err)
	}

	// 4. Lossless 64-bit Safe UPDATE generation
	upd := svc.GenerateSafeUpdateSQL(executor.UpdateSQLRequest{
		Dialect:      driver.DialectMySQL,
		Schema:       "app_core",
		Table:        "wallet_transactions_101",
		TargetColumn: "amount",
		NewValue:     "12345.67890123",
		HasNewValue:  true,
		RowValues: map[string]any{
			"id":     "9007199254740993123",
			"amount": "100.00",
		},
		PrimaryKeys:    []string{"id"},
		RawNumericCols: map[string]bool{"id": true, "amount": true},
	})
	if upd.KeySource != "primary_key" || !strings.Contains(upd.SQL, "WHERE `id` = 9007199254740993123") || !strings.Contains(upd.SQL, "SET `amount` = 12345.67890123") {
		t.Fatalf("lossless safe update SQL mismatch: %+v", upd)
	}

	// 5. Folding scale test (10,000 physical tables)
	names := make([]string, 0, 10000)
	for i := 0; i < 10000; i++ {
		names = append(names, fmt.Sprintf("event_log_%05d", i))
	}
	groups := svc.FoldTableNames(names, []sharding.Rule{})
	if len(groups) != 1 || groups[0].Count != 10000 {
		t.Fatalf("expected 1 folded group of 10000, got %+v", groups)
	}

	// 5b. ListGroups hydrates cached schema_templates columns and rule groupPattern
	ctx := context.Background()
	if err := svc.store.ReplaceCatalogTables(ctx, saved.ID, "app_core", []store.CatalogEntry{
		{TableName: "wallet_transactions_001", GroupKey: "@wallet_transactions", GroupKind: "rule", RuleID: "wallet-mod", DisplayName: "wallet_transactions"},
		{TableName: "roomcard_game_result", GroupKey: "roomcard_game_result", GroupKind: "single", DisplayName: "roomcard_game_result"},
	}); err != nil {
		t.Fatalf("ReplaceCatalogTables: %v", err)
	}
	if err := svc.store.SaveSchemaTemplate(ctx, saved.ID, "app_core", "roomcard_game_result", &driver.TableDetail{
		Schema:       "app_core",
		Table:        "roomcard_game_result",
		EstimatedRow: 42,
		Columns: []driver.ColumnMeta{
			{Name: "id", Type: "bigint", PrimaryKey: true},
			{Name: "period", Type: "varchar(32)", Nullable: false},
			{Name: "room_id", Type: "varchar(32)", Nullable: false},
		},
	}); err != nil {
		t.Fatalf("SaveSchemaTemplate: %v", err)
	}
	listedGroups, err := svc.ListGroups(saved.ID, "app_core")
	if err != nil || len(listedGroups) != 2 {
		t.Fatalf("ListGroups: %+v err=%v", listedGroups, err)
	}
	var foundWallet, foundRoom bool
	for _, g := range listedGroups {
		if g.Key == "@wallet_transactions" {
			foundWallet = true
			if g.GroupPattern != `^wallet_transactions_(\d{3})$` {
				t.Fatalf("expected GroupPattern hydrated, got %q", g.GroupPattern)
			}
		}
		if g.Key == "roomcard_game_result" {
			foundRoom = true
			if len(g.Columns) != 3 || g.Columns[1].Name != "period" || g.EstimatedRows != 42 {
				t.Fatalf("expected Columns hydrated, got %+v", g)
			}
		}
	}
	if !foundWallet || !foundRoom {
		t.Fatalf("missing expected groups: wallet=%v room=%v", foundWallet, foundRoom)
	}

	// 6. ExportStatus not found returns error
	if _, err := svc.ExportStatus("does-not-exist"); err == nil {
		t.Fatalf("expected error for unknown export job")
	}

	// 7. Delete connection cleans up store + vault
	if err := svc.DeleteConnection(saved.ID); err != nil {
		t.Fatalf("DeleteConnection: %v", err)
	}
	connsAfter, err := svc.ListConnections()
	if err != nil || len(connsAfter) != 0 {
		t.Fatalf("expected 0 connections after delete, got %+v err=%v", connsAfter, err)
	}
}

func TestRedisScanStateAndDeduplication(t *testing.T) {
	t.Setenv("TABLEFOLD_DATA_DIR", t.TempDir())
	t.Setenv("TABLEFOLD_VAULT_PASSPHRASE", "test-vault-pass")

	svc, err := NewTableFoldService("server", "0.1.0-test")
	if err != nil {
		t.Fatalf("NewTableFoldService: %v", err)
	}
	defer svc.Close()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen failed: %v", err)
	}
	defer ln.Close()

	scanEntered := make(chan struct{})
	releaseScan := make(chan struct{})
	var notifyOnce = make(chan struct{}, 1)
	notifyOnce <- struct{}{}

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				r := bufio.NewReader(conn)
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					line = strings.TrimRight(line, "\r\n")
					var args []string
					if strings.HasPrefix(line, "*") {
						n, _ := strconv.Atoi(line[1:])
						for i := 0; i < n; i++ {
							hdr, _ := r.ReadString('\n')
							hdr = strings.TrimRight(hdr, "\r\n")
							sz, _ := strconv.Atoi(strings.TrimPrefix(hdr, "$"))
							buf := make([]byte, sz+2)
							_, _ = io.ReadFull(r, buf)
							args = append(args, string(buf[:sz]))
						}
					}
					if len(args) == 0 {
						return
					}
					switch strings.ToUpper(args[0]) {
					case "CLIENT", "SELECT", "QUIT":
						_, _ = conn.Write([]byte("+OK\r\n"))
					case "HELLO":
						_, _ = conn.Write([]byte("-ERR unknown command\r\n"))
					case "PING":
						_, _ = conn.Write([]byte("+PONG\r\n"))
					case "SCAN":
						select {
						case <-notifyOnce:
							close(scanEntered)
							<-releaseScan
						default:
						}
						_, _ = conn.Write([]byte("*2\r\n$1\r\n0\r\n*1\r\n$10\r\nuser:1:key\r\n"))
					case "TYPE":
						_, _ = conn.Write([]byte("+string\r\n"))
					case "MEMORY":
						_, _ = conn.Write([]byte(":256\r\n"))
					case "PTTL":
						_, _ = conn.Write([]byte(":-1\r\n"))
					case "STRLEN":
						_, _ = conn.Write([]byte(":128\r\n"))
					default:
						_, _ = conn.Write([]byte("+OK\r\n"))
					}
				}
			}(c)
		}
	}()

	addr := ln.Addr().(*net.TCPAddr)
	saved, err := svc.SaveConnection(SaveConnectionRequest{
		Profile: driver.ConnectionProfile{
			Name:     "local-redis-test",
			Dialect:  driver.DialectRedis,
			Env:      driver.EnvDev,
			Host:     addr.IP.String(),
			Port:     addr.Port,
			Database: "db0",
			Redis:    &driver.RedisConfig{Mode: "standalone", RESPProtocol: 2},
		},
	})
	if err != nil {
		t.Fatalf("SaveConnection: %v", err)
	}

	job1, err := svc.StartRedisBigKeyScan(saved.ID, "db0", "*", 100, 10)
	if err != nil {
		t.Fatalf("StartRedisBigKeyScan #1 failed: %v", err)
	}
	<-scanEntered

	job2, err := svc.StartRedisBigKeyScan(saved.ID, "db0", "*", 100, 10)
	if err != nil {
		t.Fatalf("StartRedisBigKeyScan #2 failed: %v", err)
	}
	if job2.ID != job1.ID {
		t.Fatalf("expected deduplicated job ID %q, got %q", job1.ID, job2.ID)
	}

	stRunning, err := svc.RedisScanState(saved.ID, "db0")
	if err != nil {
		t.Fatalf("RedisScanState(db0) failed: %v", err)
	}
	if stRunning.BigKeyJob == nil || stRunning.BigKeyJob.ID != job1.ID || stRunning.BigKeyJob.State != jobs.StateRunning {
		t.Fatalf("expected active running BigKeyJob on db0, got %+v", stRunning.BigKeyJob)
	}

	stOtherDB, err := svc.RedisScanState(saved.ID, "db2")
	if err != nil {
		t.Fatalf("RedisScanState(db2) failed: %v", err)
	}
	if stOtherDB.BigKeyJob != nil || stOtherDB.BigKeyReport != nil || stOtherDB.ProfileReport != nil {
		t.Fatalf("expected empty scan state on db2, got %+v", stOtherDB)
	}

	close(releaseScan)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		j, ok := svc.jobs.Get(job1.ID)
		if ok && j.State == jobs.StateDone {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	stDone, err := svc.RedisScanState(saved.ID, "db0")
	if err != nil {
		t.Fatalf("RedisScanState(db0) after completion failed: %v", err)
	}
	if stDone.BigKeyJob != nil {
		t.Fatalf("expected no active BigKeyJob after completion, got %+v", stDone.BigKeyJob)
	}
	if stDone.BigKeyReport == nil || stDone.ProfileReport == nil {
		t.Fatalf("expected both BigKeyReport and unified ProfileReport cached on db0, got big=%v prof=%v", stDone.BigKeyReport != nil, stDone.ProfileReport != nil)
	}
	if len(stDone.BigKeyReport.TopByBytes) != 1 || stDone.BigKeyReport.TopByBytes[0].Key != "user:1:key" {
		t.Fatalf("unexpected BigKeyReport: %+v", stDone.BigKeyReport)
	}

	stOtherAfter, err := svc.RedisScanState(saved.ID, "db2")
	if err != nil {
		t.Fatalf("RedisScanState(db2) after completion failed: %v", err)
	}
	if stOtherAfter.BigKeyReport != nil || stOtherAfter.ProfileReport != nil {
		t.Fatalf("expected db2 still isolated, got %+v", stOtherAfter)
	}
}
