package driver

import (
	"testing"
)

func TestSQLiteAffinityMatrix5x5(t *testing.T) {
	affinities := []struct {
		decl     string
		expected string
	}{
		{"INT", "INTEGER"},
		{"BIGINT", "INTEGER"},
		{"VARCHAR(64)", "TEXT"},
		{"BLOB", "BLOB"},
		{"", "BLOB"},
		{"DOUBLE PRECISION", "REAL"},
		{"DECIMAL(10,2)", "NUMERIC"},
	}
	for _, a := range affinities {
		if got := SQLiteColumnAffinity(a.decl); got != a.expected {
			t.Fatalf("SQLiteColumnAffinity(%q) = %q, want %q", a.decl, got, a.expected)
		}
	}

	// Exhaustive 5 affinities x 5 SQLite runtime storage classes matrix.
	types := []string{"INTEGER", "REAL", "NUMERIC", "TEXT", "BLOB"}
	samples := []struct {
		class string
		raw   any
	}{
		{"NULL", nil},
		{"INTEGER", int64(42)},
		{"REAL", float64(3.14)},
		{"TEXT", "not-a-number"},
		{"BLOB", []byte{0xde, 0xad}},
	}

	wantDrift := map[string]string{
		"INTEGER:TEXT": "TEXT≠INT",
		"INTEGER:BLOB": "BLOB≠INT",
		"REAL:TEXT":    "TEXT≠REAL",
		"REAL:BLOB":    "BLOB≠REAL",
		"NUMERIC:TEXT": "TEXT≠NUM",
		"NUMERIC:BLOB": "BLOB≠NUM",
	}

	for _, aff := range types {
		for _, smp := range samples {
			sc, drift := DetectSQLiteAffinityDrift(aff, smp.raw)
			if sc != smp.class {
				t.Fatalf("storageClass(%#v) = %q, want %q", smp.raw, sc, smp.class)
			}
			expected := wantDrift[aff+":"+smp.class]
			if drift != expected {
				t.Fatalf("matrix[%s x %s]: got drift=%q, want %q", aff, smp.class, drift, expected)
			}
		}
	}

	// Verify full CellEnvelope wrapping and unwrapping when decoding drifted cell.
	col := ResultColumn{Name: "amount", Type: "INT", Kind: CellInt, Numeric: true, Affinity: "INTEGER"}
	opts := DecodeOptions{Dialect: DialectSQLite, EnableEnvelopes: true}
	v, _ := decodeCellValueWithOptions("12.34abc", col, opts)
	env, ok := v.(CellEnvelope)
	if !ok {
		t.Fatalf("expected CellEnvelope for drifted SQLite cell, got %T (%#v)", v, v)
	}
	if env.Raw != "TEXT" || env.M["drift"] != "TEXT≠INT" || UnwrapCellValue(env) != "12.34abc" {
		t.Fatalf("unexpected CellEnvelope contents: %+v", env)
	}

	// Numeric value on INTEGER column stays bare without drift envelope.
	v2, _ := decodeCellValueWithOptions(int64(100), col, opts)
	if _, isEnv := v2.(CellEnvelope); isEnv {
		t.Fatalf("did not expect envelope for matching INTEGER cell: %+v", v2)
	}
	if v2 != int64(100) {
		t.Fatalf("expected int64(100), got %#v", v2)
	}

	// TEXT affinity column storing digits stays bare without drift.
	txtCol := ResultColumn{Name: "code", Type: "TEXT", Kind: CellString, Affinity: "TEXT"}
	v3, _ := decodeCellValueWithOptions(int64(100), txtCol, opts)
	if _, isEnv := v3.(CellEnvelope); isEnv {
		t.Fatalf("TEXT affinity column must never flag drift")
	}
}

func TestClassifyAndDecodeGeometryEnumAndTruncation(t *testing.T) {
	enumCol := ClassifyColumnType("status", "enum('pending','settled','failed')")
	if enumCol.Kind != CellEnum || len(enumCol.EnumValues) != 3 || enumCol.EnumValues[1] != "settled" {
		t.Fatalf("unexpected ENUM decode: %+v", enumCol)
	}

	uuidCol := ClassifyColumnType("trace_uuid", "binary(16)")
	if uuidCol.Kind != CellUUID {
		t.Fatalf("expected CellUUID for binary(16) trace_uuid, got %v", uuidCol.Kind)
	}

	// MySQL GEOMETRY encoding: [4-byte LE SRID=4326][1-byte LE][uint32 type=1][float64 116.4][float64 39.9]
	geomBytes := []byte{
		0xe6, 0x10, 0x00, 0x00, // SRID 4326 LE
		0x01,                   // NDR little endian
		0x01, 0x00, 0x00, 0x00, // Point (1)
		0x9a, 0x99, 0x99, 0x99, 0x99, 0x19, 0x5d, 0x40, // 116.4
		0x33, 0x33, 0x33, 0x33, 0x33, 0xf3, 0x43, 0x40, // 39.9
	}
	geomCol := ClassifyColumnType("loc", "POINT")
	v, _ := decodeCellValueWithOptions(geomBytes, geomCol, DecodeOptions{Dialect: DialectMySQL, EnableEnvelopes: true})
	env, ok := v.(CellEnvelope)
	if !ok || env.K != CellGeometry || env.V != "POINT(116.4 39.9)" || env.M["srid"] != 4326 {
		t.Fatalf("unexpected Geometry CellEnvelope: %#v", v)
	}

	// Oversized BLOB gets truncation envelope when EnableEnvelopes is true.
	bigBlob := make([]byte, 200)
	bigBlob[0] = 0xab
	blobCol := ClassifyColumnType("payload", "BLOB")
	vBlob, _ := decodeCellValueWithOptions(bigBlob, blobCol, DecodeOptions{Dialect: DialectPostgres, EnableEnvelopes: true})
	bEnv, ok := vBlob.(CellEnvelope)
	if !ok || bEnv.K != CellBinary || bEnv.M["truncated"] != true || bEnv.M["len"] != 200 {
		t.Fatalf("expected truncated BLOB CellEnvelope, got %#v", vBlob)
	}
}
