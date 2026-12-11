package executor

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/haloka/TableFold/internal/driver"
	_ "modernc.org/sqlite"
)

type testSQLiteDriver struct {
	driver.DBDriver
	db      *sql.DB
	profile driver.ConnectionProfile
}

func (d *testSQLiteDriver) Dialect() driver.Dialect {
	return driver.DialectSQLite
}

func (d *testSQLiteDriver) Profile() driver.ConnectionProfile {
	return d.profile
}

func (d *testSQLiteDriver) AcquireConn(ctx context.Context, _ string) (*sql.Conn, int64, error) {
	c, err := d.db.Conn(ctx)
	return c, 0, err
}

func openTestSQLiteEngine(t *testing.T, readOnly bool) (*Engine, *testSQLiteDriver) {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	_, err = db.Exec(`
		CREATE TABLE items (id INTEGER PRIMARY KEY, grp TEXT NOT NULL, note TEXT);
		INSERT INTO items (id, grp, note) VALUES
			(1, 'a', 'first'),
			(2, 'b', 'second'),
			(3, 'b', 'third');
	`)
	if err != nil {
		t.Fatal(err)
	}

	drv := &testSQLiteDriver{
		db: db,
		profile: driver.ConnectionProfile{
			ID:       "test-sqlite",
			Name:     "test-sqlite",
			Dialect:  driver.DialectSQLite,
			Env:      driver.EnvDev,
			ReadOnly: readOnly,
		},
	}
	return &Engine{}, drv
}

func TestApplyEdits_DeleteAndMixedTransaction(t *testing.T) {
	eng, drv := openTestSQLiteEngine(t, false)
	ctx := context.Background()

	// Single DELETE generated via GenerateSafeDeleteSQL (schema-qualified)
	gen := GenerateSafeDeleteSQL(DeleteSQLRequest{
		Dialect:     driver.DialectSQLite,
		Schema:      "main",
		Table:       "items",
		RowValues:   map[string]any{"id": int64(1)},
		PrimaryKeys: []string{"id"},
	})
	if gen.NeedsManualWhere || gen.KeySource != "primary_key" {
		t.Fatalf("unexpected generated delete metadata: %+v", gen)
	}
	msg, err := eng.ApplyEdits(ctx, drv, "main", []string{gen.SQL})
	if err != nil {
		t.Fatalf("single DELETE failed: %v", err)
	}
	if msg.Level != "ok" || !strings.Contains(msg.Text, "DELETE") {
		t.Fatalf("unexpected success message: %+v", msg)
	}

	// Mixed UPDATE + DELETE
	msg, err = eng.ApplyEdits(ctx, drv, "main", []string{
		`UPDATE "items" SET "note" = 'updated-2' WHERE "id" = 2;`,
		`DELETE FROM "items" WHERE "id" = 3;`,
	})
	if err != nil {
		t.Fatalf("mixed ApplyEdits failed: %v", err)
	}
	if !strings.Contains(msg.Text, "UPDATE") || !strings.Contains(msg.Text, "DELETE") {
		t.Fatalf("expected mixed summary message, got: %+v", msg)
	}

	var count int
	var note2 string
	if err := drv.db.QueryRow(`SELECT COUNT(*) FROM items`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("expected 1 remaining row, got %d", count)
	}
	if err := drv.db.QueryRow(`SELECT note FROM items WHERE id = 2`).Scan(&note2); err != nil {
		t.Fatal(err)
	}
	if note2 != "updated-2" {
		t.Fatalf("expected note 'updated-2', got %q", note2)
	}
}

func TestApplyEdits_CircuitBreakerRollsBackEntireTransaction(t *testing.T) {
	ctx := context.Background()

	// Case 1: DELETE matches 0 rows -> rolls back preceding UPDATE
	eng, drv := openTestSQLiteEngine(t, false)
	_, err := eng.ApplyEdits(ctx, drv, "main", []string{
		`UPDATE "items" SET "note" = 'should-rollback' WHERE "id" = 1;`,
		`DELETE FROM "items" WHERE "id" = 999;`,
	})
	if !errors.Is(err, ErrGuardRejected) {
		t.Fatalf("expected ErrGuardRejected for 0-row delete, got %v", err)
	}
	var note1 string
	if err := drv.db.QueryRow(`SELECT note FROM items WHERE id = 1`).Scan(&note1); err != nil {
		t.Fatal(err)
	}
	if note1 != "first" {
		t.Fatalf("expected UPDATE to be rolled back, got %q", note1)
	}

	// Case 2: DELETE matches 2 rows -> rolls back entire transaction
	_, err = eng.ApplyEdits(ctx, drv, "main", []string{
		`DELETE FROM "items" WHERE "grp" = 'b';`,
	})
	if !errors.Is(err, ErrGuardRejected) {
		t.Fatalf("expected ErrGuardRejected for 2-row delete, got %v", err)
	}
	var count int
	if err := drv.db.QueryRow(`SELECT COUNT(*) FROM items`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 3 {
		t.Fatalf("expected all 3 rows preserved after rollback, got %d", count)
	}
}

func TestApplyEdits_RejectsUnsafeAndReadOnly(t *testing.T) {
	ctx := context.Background()
	eng, drv := openTestSQLiteEngine(t, false)

	unsafeCases := []string{
		`DELETE FROM "items";`,
		`DELETE FROM "items" WHERE "id" = 1; DROP TABLE items;`,
		`INSERT INTO "items" (id, grp, note) VALUES (9, 'x', 'y');`,
	}
	for _, sqlText := range unsafeCases {
		_, err := eng.ApplyEdits(ctx, drv, "main", []string{sqlText})
		if !errors.Is(err, ErrGuardRejected) {
			t.Fatalf("expected ErrGuardRejected for %q, got %v", sqlText, err)
		}
	}

	roEng, roDrv := openTestSQLiteEngine(t, true)
	_, err := roEng.ApplyEdits(ctx, roDrv, "main", []string{`DELETE FROM "items" WHERE "id" = 1;`})
	if !errors.Is(err, ErrReadOnly) {
		t.Fatalf("expected ErrReadOnly on read-only driver, got %v", err)
	}
}
