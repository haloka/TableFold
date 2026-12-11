package app

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/i18n"
)

func TestInspectorCacheAndStalenessDetection(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("TABLEFOLD_DATA_DIR", dataDir)
	t.Setenv("TABLEFOLD_VAULT_PASSPHRASE", "test-vault-pass")

	svc, err := NewTableFoldService("server", "0.1.0-test")
	if err != nil {
		t.Fatalf("NewTableFoldService: %v", err)
	}
	defer svc.Close()

	dbPath := filepath.Join(dataDir, "sqlite", "app_inspect.db")
	saved, err := svc.SaveConnection(SaveConnectionRequest{
		Profile: driver.ConnectionProfile{
			Name:    "sqlite-inspect-test",
			Dialect: driver.DialectSQLite,
			Env:     driver.EnvDev,
			SQLite:  &driver.SQLiteConfig{FilePath: dbPath, Mode: "rw"},
		},
	})
	if err != nil {
		t.Fatalf("SaveConnection: %v", err)
	}

	ctx := context.Background()
	drv, err := svc.getDriver(ctx, saved.ID)
	if err != nil {
		t.Fatalf("getDriver: %v", err)
	}
	if _, err := drv.RawDB().ExecContext(ctx, `
		CREATE TABLE items (
			id INTEGER PRIMARY KEY,
			title TEXT NOT NULL
		);
	`); err != nil {
		t.Fatalf("create table items: %v", err)
	}

	path := driver.CatalogPath{Catalog: "main", Namespace: "main", Kind: driver.NodeTable, Name: "items"}

	// Initially no cache
	cached, err := svc.GetCachedObjectDetail(saved.ID, path)
	if err != nil {
		t.Fatalf("GetCachedObjectDetail initial: %v", err)
	}
	if cached != nil {
		t.Fatalf("expected nil cache initially, got %+v", cached)
	}

	// InspectObject populates cache
	fresh, err := svc.InspectObject(saved.ID, path)
	if err != nil {
		t.Fatalf("InspectObject: %v", err)
	}
	if fresh.FromCache || fresh.SchemaFingerprint == "" {
		t.Fatalf("expected live InspectObject with fingerprint, got fromCache=%v fp=%q", fresh.FromCache, fresh.SchemaFingerprint)
	}

	// Cache hit
	cached, err = svc.GetCachedObjectDetail(saved.ID, path)
	if err != nil || cached == nil {
		t.Fatalf("GetCachedObjectDetail hit failed: cached=%+v err=%v", cached, err)
	}
	if !cached.FromCache || cached.PartialCache || cached.SchemaFingerprint != fresh.SchemaFingerprint {
		t.Fatalf("unexpected cached detail: fromCache=%v partial=%v fp=%q", cached.FromCache, cached.PartialCache, cached.SchemaFingerprint)
	}

	// Unchanged remote -> Changed=false
	stale, err := svc.CheckObjectStaleness(saved.ID, path, cached.SchemaFingerprint)
	if err != nil {
		t.Fatalf("CheckObjectStaleness unmodified: %v", err)
	}
	if stale.Changed || stale.NotFound {
		t.Fatalf("expected unchanged, got %+v", stale)
	}

	// External modification -> Changed=true
	if _, err := drv.RawDB().ExecContext(ctx, `ALTER TABLE items ADD COLUMN qty INTEGER NOT NULL DEFAULT 0`); err != nil {
		t.Fatalf("ALTER TABLE: %v", err)
	}
	stale, err = svc.CheckObjectStaleness(saved.ID, path, cached.SchemaFingerprint)
	if err != nil {
		t.Fatalf("CheckObjectStaleness modified: %v", err)
	}
	if !stale.Changed || stale.NotFound {
		t.Fatalf("expected Changed=true after external DDL, got %+v", stale)
	}

	// Re-InspectObject refreshes cache -> Changed=false again
	refreshed, err := svc.InspectObject(saved.ID, path)
	if err != nil {
		t.Fatalf("InspectObject refresh: %v", err)
	}
	if len(refreshed.Columns) != 3 {
		t.Fatalf("expected 3 columns after refresh, got %d", len(refreshed.Columns))
	}
	cached2, err := svc.GetCachedObjectDetail(saved.ID, path)
	if err != nil || cached2 == nil || cached2.SchemaFingerprint != refreshed.SchemaFingerprint || len(cached2.Columns) != 3 {
		t.Fatalf("expected updated cache after refresh, got %+v err=%v", cached2, err)
	}
	stale2, err := svc.CheckObjectStaleness(saved.ID, path, cached2.SchemaFingerprint)
	if err != nil {
		t.Fatalf("CheckObjectStaleness after refresh: %v", err)
	}
	if stale2.Changed || stale2.NotFound {
		t.Fatalf("expected Changed=false after refresh, got %+v", stale2)
	}

	// Cache entries are locale-scoped: a cached EN inspection must not satisfy a zh-CN request.
	if cached2.Locale != string(i18n.LocaleEN) {
		t.Fatalf("expected cached Locale %q, got %q", i18n.LocaleEN, cached2.Locale)
	}
	zhCtx := i18n.WithLocale(context.Background(), i18n.LocaleZhCN)
	if zhMiss, err := svc.GetCachedObjectDetailCtx(zhCtx, saved.ID, path); err != nil {
		t.Fatalf("GetCachedObjectDetailCtx(zh-CN): %v", err)
	} else if zhMiss != nil && !zhMiss.PartialCache {
		t.Fatalf("expected full cache miss across locales, got %+v", zhMiss)
	}
	zhDet, err := svc.InspectObjectCtx(zhCtx, saved.ID, path)
	if err != nil {
		t.Fatalf("InspectObjectCtx(zh-CN): %v", err)
	}
	if zhDet.Locale != string(i18n.LocaleZhCN) {
		t.Fatalf("expected zhDet.Locale %q, got %q", i18n.LocaleZhCN, zhDet.Locale)
	}
	zhHit, err := svc.GetCachedObjectDetailCtx(zhCtx, saved.ID, path)
	if err != nil || zhHit == nil || zhHit.PartialCache || zhHit.Locale != string(i18n.LocaleZhCN) {
		t.Fatalf("expected zh-CN cache hit after zh-CN inspect, got %+v err=%v", zhHit, err)
	}
}
