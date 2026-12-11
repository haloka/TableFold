package driver

import (
	"strings"
	"testing"
	"time"
)

func TestLosslessBigIntAndDecimalDecoding(t *testing.T) {
	// 64-bit snowflake ID exceeding 2^53 - 1 must remain exact string with rawNumeric=true.
	bigCol := ClassifyColumnType("id", "BIGINT")
	v, rawNum := decodeCellValue(int64(1844674407370955161), bigCol)
	if !rawNum || v != "1844674407370955161" {
		t.Fatalf("expected lossless bigint string, got v=%#v rawNum=%v", v, rawNum)
	}

	// Byte-encoded uint64 exceeding MaxInt64.
	uCol := ClassifyColumnType("uid", "UNSIGNED BIGINT")
	v, rawNum = decodeCellValue([]byte("18446744073709551615"), uCol)
	if !rawNum || v != "18446744073709551615" {
		t.Fatalf("expected lossless uint64 string, got v=%#v rawNum=%v", v, rawNum)
	}

	// DECIMAL(18,6) preserves exact trailing zeroes.
	decCol := ClassifyColumnType("amount", "DECIMAL(18,6)")
	if !decCol.RawNumeric || decCol.Scale == nil || *decCol.Scale != 6 {
		t.Fatalf("unexpected decimal column meta: %+v", decCol)
	}
	v, rawNum = decodeCellValue([]byte("123456789012.340000"), decCol)
	if !rawNum || v != "123456789012.340000" {
		t.Fatalf("expected lossless decimal string, got v=%#v rawNum=%v", v, rawNum)
	}

	// Large BLOB truncated safely.
	blobCol := ClassifyColumnType("payload", "LONGBLOB")
	bigBlob := make([]byte, 200)
	bigBlob[0] = 0xde
	bigBlob[1] = 0xad
	v, _ = decodeCellValue(bigBlob, blobCol)
	s, ok := v.(string)
	if !ok || !strings.HasPrefix(s, "[BLOB 200 bytes: 0xdead") {
		t.Fatalf("unexpected blob preview: %#v", v)
	}

	// MySQL BIT(1) raw bytes [0x01]/[0x00] decoded as bool.
	bitCol := ClassifyColumnType("enabled", "BIT(1)")
	if b1, _ := decodeCellValue([]byte{0x01}, bitCol); b1 != true {
		t.Fatalf("expected BIT(1) 0x01 -> true, got %#v", b1)
	}
	if b0, _ := decodeCellValue([]byte{0x00}, bitCol); b0 != false {
		t.Fatalf("expected BIT(1) 0x00 -> false, got %#v", b0)
	}

	// Timestamp with microseconds & TZ preserved.
	tsCol := ClassifyColumnType("updated_at", "TIMESTAMPTZ")
	loc := time.FixedZone("UTC+8", 8*3600)
	ts := time.Date(2026, 12, 7, 10, 20, 30, 123456000, loc)
	if tv, _ := decodeCellValue(ts, tsCol); tv != "2026-12-07 10:20:30.123456+08:00" {
		t.Fatalf("expected microsecond+tz timestamp, got %#v", tv)
	}

	// Duplicate column names deduplicated without overwrite.
	dupCols := []ResultColumn{{Name: "id"}, {Name: "id"}, {Name: "id_2"}, {Name: "id"}}
	DeduplicateColumnNames(dupCols)
	if dupCols[0].Name != "id" || dupCols[1].Name != "id_2" || dupCols[2].Name != "id_2_2" || dupCols[3].Name != "id_3" {
		t.Fatalf("unexpected column deduplication: %+v", dupCols)
	}
}
