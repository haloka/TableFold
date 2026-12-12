package store

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/stats"
)

func TestStoreConnectionsAndCatalogScale(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	conn := driver.ConnectionProfile{
		ID:            "prod-mysql-01",
		Name:          "prod-mysql-01",
		Dialect:       driver.DialectMySQL,
		Env:           driver.EnvProd,
		Host:          "127.0.0.1",
		Port:          3306,
		User:          "readonly",
		Database:      "app_db",
		ReadOnly:      true,
		CredentialRef: "prod-mysql-01",
	}
	if err := st.SaveConnection(ctx, conn); err != nil {
		t.Fatalf("SaveConnection failed: %v", err)
	}
	list, err := st.ListConnections(ctx)
	if err != nil || len(list) != 1 || list[0].Env != driver.EnvProd {
		t.Fatalf("ListConnections mismatch: %+v err=%v", list, err)
	}

	// Simulate 5,000 sharded tables to validate batch speed and search accuracy.
	entries := make([]CatalogEntry, 0, 5000)
	for i := 0; i < 5000; i++ {
		entries = append(entries, CatalogEntry{
			TableName:   fmt.Sprintf("biz_detail_log_%03d_20261207", i),
			GroupKey:    "@biz_detail_log",
			GroupKind:   "rule",
			RuleID:      "detail_log",
			DisplayName: "biz_detail_log",
		})
	}
	if err := st.ReplaceCatalogTables(ctx, conn.ID, "app_db", entries); err != nil {
		t.Fatalf("ReplaceCatalogTables failed: %v", err)
	}
	if err := st.SaveCatalogMeta(ctx, conn.ID, "app_db", 5000, "abc123"); err != nil {
		t.Fatalf("SaveCatalogMeta failed: %v", err)
	}
	meta, err := st.GetCatalogMeta(ctx, conn.ID, "app_db")
	if err != nil || meta == nil || meta.TableCount != 5000 || meta.Fingerprint != "abc123" {
		t.Fatalf("GetCatalogMeta mismatch: %+v err=%v", meta, err)
	}
	cnt, err := st.CountCatalogTables(ctx, conn.ID, "app_db")
	if err != nil || cnt != 5000 {
		t.Fatalf("CountCatalogTables mismatch: %d err=%v", cnt, err)
	}

	groups, err := st.ListCatalogGroups(ctx, conn.ID, "app_db")
	if err != nil || len(groups) != 1 || groups[0].Count != 5000 {
		t.Fatalf("ListCatalogGroups mismatch: %+v err=%v", groups, err)
	}

	shards, total, err := st.ListGroupShards(ctx, conn.ID, "app_db", "@biz_detail_log", "123", 0, 20)
	if err != nil || total == 0 || len(shards) == 0 {
		t.Fatalf("ListGroupShards failed: shards=%v total=%d err=%v", shards, total, err)
	}

	hits, hitTotal, err := st.SearchCatalog(ctx, conn.ID, "app_db", "detail 4999", 10)
	if err != nil || hitTotal != 1 || hits[0].TableName != "biz_detail_log_4999_20261207" {
		t.Fatalf("SearchCatalog mismatch: hits=%+v total=%d err=%v", hits, hitTotal, err)
	}

	// Capacity snapshot history & before-lookup
	now := time.Now().UTC()
	snapOld := &stats.CapacitySnapshot{
		ConnectionID: conn.ID,
		Schema:       "app_db",
		CollectedAt:  now.Add(-25 * time.Hour),
		DataBytes:    1000,
		IndexBytes:   500,
	}
	if err := st.SaveCapacitySnapshot(ctx, snapOld); err != nil {
		t.Fatalf("SaveCapacitySnapshot failed: %v", err)
	}
	found, err := st.FindSnapshotBefore(ctx, conn.ID, "app_db", now.Add(-24*time.Hour))
	if err != nil || found == nil || found.DataBytes != 1000 {
		t.Fatalf("FindSnapshotBefore mismatch: %+v err=%v", found, err)
	}
}

func TestPerSchemaRulePackIsolationAndDelete(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	conn := driver.ConnectionProfile{
		ID:            "mysql-002",
		Name:          "002 mysql",
		Dialect:       driver.DialectMySQL,
		Env:           driver.EnvStaging,
		Host:          "127.0.0.1",
		Port:          3306,
		User:          "dev",
		Database:      "analytics_hub",
		CredentialRef: "mysql-stg",
	}
	if err := st.SaveConnection(ctx, conn); err != nil {
		t.Fatalf("SaveConnection: %v", err)
	}

	yamlBilling := "name: billing-ledger-team\ntables:\n  billing_ledger: ~_{user_id % 128:000}\n"
	yamlAnalytics := "name: analytics-hub-rules\ntables:\n  tenant_session: ~_{tenant_id % 16:00}\n"

	if err := st.SaveRulePackYAML(ctx, conn.ID, "billing_ledger", yamlBilling); err != nil {
		t.Fatalf("SaveRulePackYAML billing_ledger: %v", err)
	}
	if err := st.SaveRulePackYAML(ctx, conn.ID, "analytics_hub", yamlAnalytics); err != nil {
		t.Fatalf("SaveRulePackYAML analytics_hub: %v", err)
	}

	gotBilling, err := st.GetRulePackYAML(ctx, conn.ID, "billing_ledger")
	if err != nil || gotBilling != yamlBilling {
		t.Fatalf("GetRulePackYAML billing_ledger mismatch: %q err=%v", gotBilling, err)
	}
	gotAnalytics, err := st.GetRulePackYAML(ctx, conn.ID, "analytics_hub")
	if err != nil || gotAnalytics != yamlAnalytics {
		t.Fatalf("GetRulePackYAML analytics_hub mismatch: %q err=%v", gotAnalytics, err)
	}
	gotOther, err := st.GetRulePackYAML(ctx, conn.ID, "other_db")
	if err != nil || gotOther != "" {
		t.Fatalf("GetRulePackYAML other_db expected empty, got %q err=%v", gotOther, err)
	}

	savedList, err := st.ListSavedRulePacks(ctx)
	if err != nil || len(savedList) != 2 {
		t.Fatalf("ListSavedRulePacks expected 2, got %+v err=%v", savedList, err)
	}

	if err := st.DeleteRulePackYAML(ctx, conn.ID, "analytics_hub"); err != nil {
		t.Fatalf("DeleteRulePackYAML: %v", err)
	}
	gotAnalyticsAfter, err := st.GetRulePackYAML(ctx, conn.ID, "analytics_hub")
	if err != nil || gotAnalyticsAfter != "" {
		t.Fatalf("expected analytics_hub empty after delete, got %q err=%v", gotAnalyticsAfter, err)
	}
	gotBillingAfter, err := st.GetRulePackYAML(ctx, conn.ID, "billing_ledger")
	if err != nil || gotBillingAfter != yamlBilling {
		t.Fatalf("expected billing_ledger intact after deleting analytics_hub, got %q err=%v", gotBillingAfter, err)
	}
}

func TestMigrateLegacyShardingRulesPerSchema(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy.db")
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	legacyDDL := `
	CREATE TABLE connections (
		id TEXT PRIMARY KEY,
		name TEXT NOT NULL,
		dialect TEXT NOT NULL,
		env TEXT NOT NULL DEFAULT 'DEV',
		host TEXT NOT NULL,
		port INTEGER NOT NULL,
		username TEXT NOT NULL,
		database_name TEXT NOT NULL DEFAULT '',
		ssl_mode TEXT NOT NULL DEFAULT 'preferred',
		read_only INTEGER NOT NULL DEFAULT 1,
		credential_ref TEXT NOT NULL,
		ssh_json TEXT NOT NULL DEFAULT '{}',
		server_version TEXT NOT NULL DEFAULT '',
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	);
	CREATE TABLE databases_cache (
		connection_id TEXT NOT NULL,
		db_name TEXT NOT NULL,
		synced_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		PRIMARY KEY (connection_id, db_name)
	);
	CREATE TABLE table_catalog (
		connection_id TEXT NOT NULL,
		schema_name TEXT NOT NULL,
		table_name TEXT NOT NULL,
		group_key TEXT NOT NULL,
		group_kind TEXT NOT NULL DEFAULT 'single',
		rule_id TEXT NOT NULL DEFAULT '',
		display_name TEXT NOT NULL DEFAULT '',
		synced_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		PRIMARY KEY (connection_id, schema_name, table_name)
	);
	CREATE VIRTUAL TABLE table_catalog_fts USING fts5(
		connection_id UNINDEXED,
		schema_name UNINDEXED,
		table_name,
		group_key,
		tokenize = 'unicode61 tokenchars _'
	);
	CREATE TABLE sharding_rules (
		connection_id TEXT PRIMARY KEY,
		yaml_body TEXT NOT NULL,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	);`
	if _, err := rawDB.Exec(legacyDDL); err != nil {
		rawDB.Close()
		t.Fatalf("create legacy schema: %v", err)
	}

	legacyYAML := "name: billing-ledger-team\ntables:\n  billing_ledger: ~_{user_id % 128:000}\n"
	_, err = rawDB.Exec(`
		INSERT INTO connections (id, name, dialect, env, host, port, username, database_name, credential_ref)
		VALUES ('conn-stg', 'staging-mysql', 'mysql', 'STAGING', '127.0.0.1', 3306, 'dev', 'analytics_hub', 'conn-stg');
		INSERT INTO databases_cache (connection_id, db_name) VALUES ('conn-stg', 'analytics_hub'), ('conn-stg', 'billing_ledger');
		INSERT INTO table_catalog (connection_id, schema_name, table_name, group_key, group_kind)
		VALUES
			('conn-stg', 'analytics_hub', 'event_tag', 'event_tag', 'single'),
			('conn-stg', 'billing_ledger', 'billing_ledger_000', '@billing_ledger', 'rule'),
			('conn-stg', 'billing_ledger', 'billing_ledger_001', '@billing_ledger', 'rule');
		INSERT INTO sharding_rules (connection_id, yaml_body) VALUES ('conn-stg', ?);
	`, legacyYAML)
	if err != nil {
		rawDB.Close()
		t.Fatalf("seed legacy data: %v", err)
	}
	rawDB.Close()

	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open migrated store failed: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	gotBilling, err := st.GetRulePackYAML(ctx, "conn-stg", "billing_ledger")
	if err != nil || !strings.Contains(gotBilling, "billing_ledger") {
		t.Fatalf("expected legacy rule pack migrated to billing_ledger, got %q err=%v", gotBilling, err)
	}
	gotAnalytics, err := st.GetRulePackYAML(ctx, "conn-stg", "analytics_hub")
	if err != nil || gotAnalytics != "" {
		t.Fatalf("expected analytics_hub not to receive billing_ledger rule pack, got %q err=%v", gotAnalytics, err)
	}

	list, err := st.ListSavedRulePacks(ctx)
	if err != nil || len(list) != 1 || list[0].Schema != "billing_ledger" || list[0].RuleCount != 1 {
		t.Fatalf("ListSavedRulePacks mismatch after migration: %+v err=%v", list, err)
	}
}

func TestListDatabasesNaturalRedisOrder(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	conn := driver.ConnectionProfile{
		ID:            "redis-order",
		Name:          "redis-order",
		Dialect:       driver.DialectRedis,
		Env:           driver.EnvDev,
		Host:          "192.0.2.10",
		Port:          6379,
		Database:      "db0",
		CredentialRef: "redis-order",
	}
	if err := st.SaveConnection(ctx, conn); err != nil {
		t.Fatalf("SaveConnection failed: %v", err)
	}
	input := []string{"db10", "db2", "db0", "db15", "db1", "db11"}
	if err := st.SaveDatabases(ctx, conn.ID, input); err != nil {
		t.Fatalf("SaveDatabases failed: %v", err)
	}
	got, err := st.ListDatabases(ctx, conn.ID)
	if err != nil {
		t.Fatalf("ListDatabases failed: %v", err)
	}
	want := []string{"db0", "db1", "db2", "db10", "db11", "db15"}
	if len(got) != len(want) {
		t.Fatalf("len mismatch: got %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order mismatch at %d: got %v want %v", i, got, want)
		}
	}
}

func TestPinnedCollectionsCRUD(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	pinned, err := st.TogglePinCollection(ctx, "conn-mongo", "shop_mongo", "orders")
	if err != nil || !pinned {
		t.Fatalf("expected pin=true, got pinned=%v err=%v", pinned, err)
	}
	_, err = st.TogglePinCollection(ctx, "conn-mongo", "shop_mongo", "payments")
	if err != nil {
		t.Fatalf("second TogglePinCollection failed: %v", err)
	}

	list, err := st.ListPinnedCollections(ctx, "conn-mongo", "shop_mongo")
	if err != nil || len(list) != 2 {
		t.Fatalf("expected 2 pinned collections, got %v err=%v", list, err)
	}

	pinned, err = st.TogglePinCollection(ctx, "conn-mongo", "shop_mongo", "orders")
	if err != nil || pinned {
		t.Fatalf("expected unpin=false, got pinned=%v err=%v", pinned, err)
	}

	list, err = st.ListPinnedCollections(ctx, "conn-mongo", "shop_mongo")
	if err != nil || len(list) != 1 || list[0] != "payments" {
		t.Fatalf("expected only payments remaining, got %v err=%v", list, err)
	}
}
