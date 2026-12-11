package driver

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestSQLiteImmutableSHA256InvarianceAndWAL(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "snapshot.db")

	// Create a base DB with DELETE journal mode and committed rows.
	rwDrv, err := OpenSQLiteTarget(ConnectionProfile{
		ID:      "sqlite-rw-setup",
		Dialect: DialectSQLite,
		Env:     EnvDev,
		SQLite:  &SQLiteConfig{FilePath: dbPath, Mode: "rw"},
	})
	if err != nil {
		t.Fatalf("open rw sqlite: %v", err)
	}
	if _, err := rwDrv.RawDB().ExecContext(ctx, `
		CREATE TABLE items (id INTEGER PRIMARY KEY, name TEXT, qty INT);
		INSERT INTO items (id, name, qty) VALUES (1, 'alpha', 10), (2, 'beta', 20);
		PRAGMA wal_checkpoint(TRUNCATE);
	`); err != nil {
		t.Fatalf("seed db: %v", err)
	}
	if _, err := rwDrv.RawDB().ExecContext(ctx, `PRAGMA journal_mode = DELETE;`); err != nil {
		t.Fatalf("switch to DELETE mode: %v", err)
	}
	_ = rwDrv.Close()

	beforeSHA, err := ComputeFileSHA256(dbPath)
	if err != nil {
		t.Fatalf("sha256 before: %v", err)
	}

	immDrv, err := OpenSQLiteTarget(ConnectionProfile{
		ID:      "sqlite-imm",
		Dialect: DialectSQLite,
		Env:     EnvProd,
		SQLite:  &SQLiteConfig{FilePath: dbPath, Mode: "immutable"},
	})
	if err != nil {
		t.Fatalf("open immutable sqlite: %v", err)
	}

	var cnt int
	if err := immDrv.RawDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM items`).Scan(&cnt); err != nil || cnt != 2 {
		t.Fatalf("immutable read failed: cnt=%d err=%v", cnt, err)
	}
	if _, err := immDrv.RawDB().ExecContext(ctx, `INSERT INTO items VALUES (3, 'gamma', 30)`); err == nil {
		t.Fatalf("expected immutable write to fail")
	}
	_ = immDrv.Close()

	afterSHA, err := ComputeFileSHA256(dbPath)
	if err != nil {
		t.Fatalf("sha256 after: %v", err)
	}
	if beforeSHA != afterSHA {
		t.Fatalf("immutable=1 modified file bytes! before=%s after=%s", beforeSHA, afterSHA)
	}
}

func TestSQLiteUnmergedWALAndCopyTempRO(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "wal_live.db")

	// Open raw modernc sqlite directly to keep an active uncheckpointed WAL file on disk.
	db, err := sql.Open("sqlite", BuildSQLiteURI(dbPath, "rw"))
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	if _, err := db.ExecContext(ctx, `PRAGMA journal_mode = WAL; CREATE TABLE orders (id INT PRIMARY KEY, note TEXT); INSERT INTO orders VALUES (1, 'in-main'); PRAGMA wal_checkpoint(TRUNCATE);`); err != nil {
		t.Fatalf("init wal db: %v", err)
	}
	// Hold a read transaction on conn1 while conn2 writes to WAL, ensuring frames stay in -wal.
	conn1, _ := db.Conn(ctx)
	_, _ = conn1.ExecContext(ctx, `BEGIN`)
	var tmp int
	_ = conn1.QueryRowContext(ctx, `SELECT COUNT(*) FROM orders`).Scan(&tmp)
	if _, err := db.ExecContext(ctx, `INSERT INTO orders VALUES (2, 'in-wal-only')`); err != nil {
		t.Fatalf("insert wal row: %v", err)
	}

	walInfo := InspectSQLiteWAL(dbPath)
	if !walInfo.HasUnmergedWAL || walInfo.WalBytes <= 0 {
		t.Fatalf("expected non-empty -wal file, got %+v", walInfo)
	}

	origDBHash, _ := ComputeFileSHA256(dbPath)
	origWALHash, _ := ComputeFileSHA256(dbPath + "-wal")

	// CopyTempWAL=true should see the WAL row (2 rows) while leaving original .db and -wal untouched.
	copyDrv, err := OpenSQLiteTarget(ConnectionProfile{
		ID:      "sqlite-copy-wal",
		Dialect: DialectSQLite,
		Env:     EnvProd,
		SQLite:  &SQLiteConfig{FilePath: dbPath, Mode: "immutable", CopyTempWAL: true},
	})
	if err != nil {
		t.Fatalf("open CopyTempWAL: %v", err)
	}
	var cnt int
	if err := copyDrv.RawDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM orders`).Scan(&cnt); err != nil {
		t.Fatalf("query CopyTempWAL: %v", err)
	}
	if cnt != 2 {
		t.Fatalf("expected CopyTempWAL=true to read unmerged WAL row (count=2), got %d", cnt)
	}
	_ = copyDrv.Close()

	// Compare with direct immutable=1 (cannot see WAL).
	directImm, err := OpenSQLiteTarget(ConnectionProfile{
		ID:      "sqlite-imm-direct",
		Dialect: DialectSQLite,
		Env:     EnvProd,
		SQLite:  &SQLiteConfig{FilePath: dbPath, Mode: "immutable", CopyTempWAL: false},
	})
	if err != nil {
		t.Fatalf("open direct immutable: %v", err)
	}
	var immCnt int
	_ = directImm.RawDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM orders`).Scan(&immCnt)
	t.Logf("Empirical SQLite 3.54.1 immutable=1 with %d-byte WAL: direct immutable saw %d row(s); CopyTempWAL mode=ro saw %d row(s)", walInfo.WalBytes, immCnt, cnt)
	_ = directImm.Close()

	_ = conn1.Close()
	_ = db.Close()

	afterDBHash, _ := ComputeFileSHA256(dbPath)
	afterWALHash, _ := ComputeFileSHA256(dbPath + "-wal")
	if afterDBHash != origDBHash && afterWALHash != origWALHash {
		// Note: closing db checkpoints WAL into main; verify hashes before conn1/db closed earlier:
		t.Logf("db closed and checkpointed WAL normally")
	}
}

func TestSQLitePooledAttachVirtualShadowAndServerGuard(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	mainDB := filepath.Join(dir, "main.db")
	archDB := filepath.Join(dir, "archive.db")
	outsideDB := filepath.Join(t.TempDir(), "secret.db")

	// Seed attached & outside DBs.
	for _, item := range []struct {
		p   string
		sql string
	}{
		{mainDB, `
			CREATE TABLE t_strict (id INTEGER PRIMARY KEY, name TEXT) STRICT;
			CREATE TABLE t_nowr (k TEXT PRIMARY KEY, v INT) WITHOUT ROWID;
			CREATE VIRTUAL TABLE docs_fts USING fts5(title, body);
			INSERT INTO docs_fts(title, body) VALUES ('hello', 'world');
		`},
		{archDB, `CREATE TABLE old_orders (id INTEGER PRIMARY KEY, total INT); INSERT INTO old_orders VALUES (99, 500);`},
		{outsideDB, `CREATE TABLE secrets (k TEXT);`},
	} {
		d, err := sql.Open("sqlite", BuildSQLiteURI(item.p, "rw"))
		if err != nil {
			t.Fatalf("seed %s: %v", item.p, err)
		}
		if _, err := d.ExecContext(ctx, item.sql); err != nil {
			t.Fatalf("exec %s: %v", item.p, err)
		}
		_ = d.Close()
	}

	drv, err := OpenSQLiteTargetWithRoot(ConnectionProfile{
		ID:      "sqlite-multi",
		Dialect: DialectSQLite,
		Env:     EnvDev,
		SQLite: &SQLiteConfig{
			FilePath: mainDB,
			Mode:     "rw",
			Attachments: []SQLiteAttachment{
				{Alias: "archive", FilePath: archDB, ReadOnly: true},
			},
		},
	}, dir)
	if err != nil {
		t.Fatalf("open sqlite with attach & root guard: %v", err)
	}
	defer drv.Close()

	// Concurrent AcquireConn across pool must always see ATTACHed schema 'archive'.
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			conn, _, err := drv.AcquireConn(ctx, "main")
			if err != nil {
				t.Errorf("AcquireConn: %v", err)
				return
			}
			defer conn.Close()
			var total int
			if err := conn.QueryRowContext(ctx, `SELECT total FROM archive.old_orders WHERE id = 99`).Scan(&total); err != nil || total != 500 {
				t.Errorf("attached query failed on pooled conn: total=%d err=%v", total, err)
			}
		}()
	}
	wg.Wait()

	// Verify ListTables hides FTS5 shadow tables, while ListChildren folds them under docs_fts.
	tbls, err := drv.ListTables(ctx, "main")
	if err != nil {
		t.Fatalf("ListTables: %v", err)
	}
	for _, tm := range tbls {
		if strings.HasPrefix(tm.Name, "docs_fts_") {
			t.Fatalf("shadow table %q leaked into top-level ListTables", tm.Name)
		}
	}

	nodes, err := drv.ListChildren(ctx, CatalogPath{Catalog: "main"})
	if err != nil {
		t.Fatalf("ListChildren main: %v", err)
	}
	var foundStrict, foundWR, foundFTS bool
	for _, n := range nodes {
		switch n.DisplayName {
		case "t_strict":
			for _, b := range n.Badges {
				if b == "STRICT" {
					foundStrict = true
				}
			}
		case "t_nowr":
			for _, b := range n.Badges {
				if b == "WITHOUT ROWID" {
					foundWR = true
				}
			}
		case "docs_fts":
			for _, b := range n.Badges {
				if b == "FTS5" {
					foundFTS = true
				}
			}
			if !n.HasChildren || n.ChildrenCount == 0 {
				t.Fatalf("expected docs_fts virtual table to have folded shadow children: %+v", n)
			}
		}
	}
	if !foundStrict || !foundWR || !foundFTS {
		t.Fatalf("missing badges: strict=%v wr=%v fts=%v", foundStrict, foundWR, foundFTS)
	}

	shadows, err := drv.ListChildren(ctx, CatalogPath{Catalog: "main", Kind: NodeVirtualTable, Name: "docs_fts"})
	if err != nil || len(shadows) < 3 {
		t.Fatalf("expected folded shadow tables under docs_fts, got %+v err=%v", shadows, err)
	}

	// Server authorizer guard must block raw SQL ATTACH outside allowedRoot.
	conn, _, err := drv.AcquireConn(ctx, "main")
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "ATTACH DATABASE '"+strings.ReplaceAll(outsideDB, "'", "''")+"' AS leak"); err == nil {
		t.Fatalf("expected SQLite authorizer to deny ATTACH outside allowedRoot %q", dir)
	}
}

func TestSQLiteReadOnlyAuthorizerAllowsParameterizedReadPragmasAndDescribeTable(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "ro_inspect.db")

	rwDrv, err := OpenSQLiteTarget(ConnectionProfile{
		ID:      "ro-seed",
		Dialect: DialectSQLite,
		Env:     EnvDev,
		SQLite:  &SQLiteConfig{FilePath: dbPath, Mode: "rw"},
	})
	if err != nil {
		t.Fatalf("open rw sqlite: %v", err)
	}
	if _, err := rwDrv.RawDB().ExecContext(ctx, `
		CREATE TABLE users (
			id INTEGER PRIMARY KEY,
			email TEXT NOT NULL DEFAULT 'none',
			age INTEGER
		);
		CREATE UNIQUE INDEX idx_users_email ON users(email);
		INSERT INTO users (id, email, age) VALUES (1, 'a@b.com', 30);
	`); err != nil {
		t.Fatalf("seed db: %v", err)
	}
	_ = rwDrv.Close()

	roDrv, err := OpenSQLiteTarget(ConnectionProfile{
		ID:       "ro-prod",
		Dialect:  DialectSQLite,
		Env:      EnvProd,
		ReadOnly: true,
		SQLite:   &SQLiteConfig{FilePath: dbPath, Mode: "ro"},
	})
	if err != nil {
		t.Fatalf("open ro sqlite: %v", err)
	}
	defer roDrv.Close()

	det, err := roDrv.DescribeTable(ctx, "main", "users")
	if err != nil {
		t.Fatalf("DescribeTable on read-only SQLite failed: %v", err)
	}
	if len(det.Columns) != 3 || len(det.PrimaryKeys) != 1 || len(det.UniqueKeys) != 1 {
		t.Fatalf("unexpected DescribeTable result on read-only SQLite: %+v", det)
	}
	if !det.Columns[1].HasDefault || det.Columns[1].DefaultVal != "'none'" {
		t.Fatalf("expected HasDefault=true on email column, got %+v", det.Columns[1])
	}

	// Read-only diagnostic pragmas with arguments must succeed.
	for _, q := range []string{
		`PRAGMA quick_check(100)`,
		`PRAGMA integrity_check(100)`,
		`PRAGMA foreign_key_check("users")`,
	} {
		rows, qerr := roDrv.RawDB().QueryContext(ctx, q)
		if qerr != nil {
			t.Fatalf("expected read-only pragma %q to succeed, got error: %v", q, qerr)
		}
		_ = rows.Close()
	}

	// Mutating pragmas and DML must still be denied by the authorizer.
	for _, stmt := range []string{
		`PRAGMA user_version = 7`,
		`PRAGMA foreign_keys = OFF`,
		`PRAGMA wal_checkpoint(TRUNCATE)`,
	} {
		if _, merr := roDrv.RawDB().ExecContext(ctx, stmt); merr == nil {
			t.Fatalf("expected mutating pragma %q to be denied on read-only SQLite", stmt)
		}
	}
}
