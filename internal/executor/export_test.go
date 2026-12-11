package executor

import (
	"bytes"
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/haloka/TableFold/internal/driver"
	_ "modernc.org/sqlite"
)

func TestWriteStreamRows_CSV_JSONL_SQL(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	_, err = db.Exec(`CREATE TABLE t (id INTEGER, note TEXT); INSERT INTO t VALUES (1, 'a,b'), (2, NULL);`)
	if err != nil {
		t.Fatal(err)
	}

	cols := []driver.ResultColumn{
		{Name: "id", Kind: driver.CellInt, Numeric: true, RawNumeric: true},
		{Name: "note", Kind: driver.CellString},
	}

	// CSV with BOM
	rows, _ := db.Query(`SELECT id, note FROM t ORDER BY id`)
	var csvBuf bytes.Buffer
	n, err := WriteStreamRows(context.Background(), rows, cols, driver.DialectMySQL, ExportRequest{Format: ExportCSV, IncludeBOM: true}, &csvBuf, nil)
	rows.Close()
	if err != nil || n != 2 || !strings.Contains(csvBuf.String(), "\"a,b\"") {
		t.Fatalf("CSV export mismatch: n=%d err=%v out=%q", n, err, csvBuf.String())
	}

	// Batched SQL INSERT
	rows, _ = db.Query(`SELECT id, note FROM t ORDER BY id`)
	var sqlBuf bytes.Buffer
	n, err = WriteStreamRows(context.Background(), rows, cols, driver.DialectMySQL, ExportRequest{Format: ExportSQL, TableName: "orders_001", SQLBatchSize: 10}, &sqlBuf, nil)
	rows.Close()
	if err != nil || n != 2 || !strings.Contains(sqlBuf.String(), "INSERT INTO `orders_001` (`id`, `note`) VALUES") || !strings.Contains(sqlBuf.String(), "NULL") {
		t.Fatalf("SQL export mismatch: n=%d err=%v out=%q", n, err, sqlBuf.String())
	}
}
