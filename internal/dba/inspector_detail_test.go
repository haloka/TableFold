package dba

import (
	"context"
	"testing"

	"github.com/haloka/TableFold/internal/driver"
)

func TestHashMySQLCreateSQL(t *testing.T) {
	base := "CREATE TABLE `orders` (\n  `id` bigint NOT NULL AUTO_INCREMENT,\n  `amount` int NOT NULL,\n  PRIMARY KEY (`id`)\n) ENGINE=InnoDB AUTO_INCREMENT=1024 DEFAULT CHARSET=utf8mb4"
	bumpedAutoInc := "CREATE TABLE `orders` (\n  `id` bigint NOT NULL AUTO_INCREMENT,\n  `amount` int NOT NULL,\n  PRIMARY KEY (`id`)\n) ENGINE=InnoDB AUTO_INCREMENT=999999 DEFAULT CHARSET=utf8mb4\r\n"
	addedCol := "CREATE TABLE `orders` (\n  `id` bigint NOT NULL AUTO_INCREMENT,\n  `amount` int NOT NULL,\n  `note` varchar(255) DEFAULT NULL,\n  PRIMARY KEY (`id`)\n) ENGINE=InnoDB AUTO_INCREMENT=999999 DEFAULT CHARSET=utf8mb4"
	addedIdx := "CREATE TABLE `orders` (\n  `id` bigint NOT NULL AUTO_INCREMENT,\n  `amount` int NOT NULL,\n  PRIMARY KEY (`id`),\n  KEY `idx_amount` (`amount`)\n) ENGINE=InnoDB AUTO_INCREMENT=999999 DEFAULT CHARSET=utf8mb4"

	h1 := hashMySQLCreateSQL(base)
	h2 := hashMySQLCreateSQL(bumpedAutoInc)
	h3 := hashMySQLCreateSQL(addedCol)
	h4 := hashMySQLCreateSQL(addedIdx)

	if h1 == "" {
		t.Fatalf("expected non-empty hash")
	}
	if h1 != h2 {
		t.Fatalf("expected AUTO_INCREMENT bump to preserve fingerprint: %s != %s", h1, h2)
	}
	if h1 == h3 {
		t.Fatalf("expected added column to change fingerprint")
	}
	if h1 == h4 {
		t.Fatalf("expected added index to change fingerprint")
	}
}

func TestInspectObjectAndCheckStalenessSQLite(t *testing.T) {
	ctx := context.Background()
	_, drv, _ := openTestSQLiteEnv(t, `
		CREATE TABLE orders (
			id INTEGER PRIMARY KEY,
			user_id INTEGER NOT NULL,
			amount INTEGER NOT NULL
		) STRICT;
		CREATE INDEX idx_orders_user ON orders(user_id);
	`)

	path := driver.CatalogPath{Catalog: "main", Namespace: "main", Kind: driver.NodeTable, Name: "orders"}
	det, err := InspectObject(ctx, drv, path)
	if err != nil {
		t.Fatalf("InspectObject: %v", err)
	}
	if det.SchemaFingerprint == "" {
		t.Fatalf("expected non-empty SchemaFingerprint")
	}
	if !det.Strict {
		t.Fatalf("expected Strict=true from PRAGMA table_list(table)")
	}
	if len(det.Columns) != 3 || len(det.IndexStats) < 1 {
		t.Fatalf("unexpected detail columns=%d indexStats=%d", len(det.Columns), len(det.IndexStats))
	}

	// Unmodified table -> Changed=false
	st1, err := CheckObjectStaleness(ctx, drv, path, det.SchemaFingerprint)
	if err != nil {
		t.Fatalf("CheckObjectStaleness unmodified: %v", err)
	}
	if st1.Changed || st1.NotFound || st1.RemoteFingerprint != det.SchemaFingerprint {
		t.Fatalf("expected unchanged object, got %+v", st1)
	}

	// External ALTER TABLE ADD COLUMN -> Changed=true
	if _, err := drv.RawDB().ExecContext(ctx, `ALTER TABLE orders ADD COLUMN status TEXT DEFAULT 'new'`); err != nil {
		t.Fatalf("ALTER TABLE: %v", err)
	}
	st2, err := CheckObjectStaleness(ctx, drv, path, det.SchemaFingerprint)
	if err != nil {
		t.Fatalf("CheckObjectStaleness after alter: %v", err)
	}
	if !st2.Changed || st2.NotFound || st2.RemoteFingerprint == det.SchemaFingerprint {
		t.Fatalf("expected Changed=true after ALTER TABLE, got %+v", st2)
	}

	// Re-inspect updates fingerprint -> Changed=false, then CREATE INDEX -> Changed=true
	det2, err := InspectObject(ctx, drv, path)
	if err != nil {
		t.Fatalf("InspectObject 2: %v", err)
	}
	if _, err := drv.RawDB().ExecContext(ctx, `CREATE INDEX idx_orders_status ON orders(status)`); err != nil {
		t.Fatalf("CREATE INDEX: %v", err)
	}
	st3, err := CheckObjectStaleness(ctx, drv, path, det2.SchemaFingerprint)
	if err != nil {
		t.Fatalf("CheckObjectStaleness after index: %v", err)
	}
	if !st3.Changed || st3.NotFound {
		t.Fatalf("expected Changed=true after CREATE INDEX, got %+v", st3)
	}

	// External DROP TABLE -> NotFound=true, Changed=true
	if _, err := drv.RawDB().ExecContext(ctx, `DROP TABLE orders`); err != nil {
		t.Fatalf("DROP TABLE: %v", err)
	}
	st4, err := CheckObjectStaleness(ctx, drv, path, det2.SchemaFingerprint)
	if err != nil {
		t.Fatalf("CheckObjectStaleness after drop: %v", err)
	}
	if !st4.Changed || !st4.NotFound {
		t.Fatalf("expected NotFound=true and Changed=true after DROP TABLE, got %+v", st4)
	}
}
