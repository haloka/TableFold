package driver

import (
	"fmt"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestMongoBSONLosslessEnvelopesAndShellLiterals(t *testing.T) {
	oid, _ := bson.ObjectIDFromHex("6754f1a98c12e40019b82a10")
	dec, _ := bson.ParseDecimal128("499.00")
	uuidBytes := []byte{0x12, 0x34, 0x56, 0x78, 0x9a, 0xbc, 0x4d, 0xef, 0x80, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77}
	ts := bson.Timestamp{T: 1733700000, I: 3}
	dt := bson.NewDateTimeFromTime(time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC))

	doc := bson.D{
		{Key: "_id", Value: oid},
		{Key: "i32", Value: int32(42)},
		{Key: "i64", Value: int64(9007199254740993)}, // > 2^53 - 1
		{Key: "dblWhole", Value: float64(12.0)},
		{Key: "dec", Value: dec},
		{Key: "flag", Value: true},
		{Key: "str", Value: "hello \"world\""},
		{Key: "dt", Value: dt},
		{Key: "ts", Value: ts},
		{Key: "uuid", Value: bson.Binary{Subtype: 0x04, Data: uuidBytes}},
		{Key: "bin", Value: bson.Binary{Subtype: 0x00, Data: []byte{0x0a, 0x0b}}},
		{Key: "rx", Value: bson.Regex{Pattern: "^ord_[0-9]+$", Options: "i"}},
		{Key: "mink", Value: bson.MinKey{}},
		{Key: "maxk", Value: bson.MaxKey{}},
		{Key: "nul", Value: nil},
		{Key: "arr", Value: bson.A{int32(1), "two"}},
		{Key: "dbref", Value: bson.D{{Key: "$ref", Value: "users"}, {Key: "$id", Value: oid}}},
	}

	rawBytes, err := bson.Marshal(doc)
	if err != nil {
		t.Fatalf("bson.Marshal failed: %v", err)
	}
	raw := bson.Raw(rawBytes)

	checks := []struct {
		key      string
		wantKind CellKind
		wantRaw  string
		wantLit  string
	}{
		{"_id", CellObjectID, "ObjectId", `ObjectId("6754f1a98c12e40019b82a10")`},
		{"i32", CellInt, "Int32", `NumberInt(42)`},
		{"i64", CellInt, "Int64", `NumberLong("9007199254740993")`},
		{"dblWhole", CellFloat, "Double", `NumberDouble("12.0")`},
		{"dec", CellDecimal, "Decimal128", `NumberDecimal("499.00")`},
		{"flag", CellBool, "Boolean", `true`},
		{"str", CellString, "String", `"hello \"world\""`},
		{"dt", CellTime, "Date", `ISODate("2026-12-08T10:00:00Z")`},
		{"ts", CellBSONTimestamp, "Timestamp", `Timestamp(1733700000, 3)`},
		{"uuid", CellUUID, "UUID", `UUID("12345678-9abc-4def-8011-223344556677")`},
		{"bin", CellBinary, "Binary", `BinData(0, "Cgs=")`},
		{"rx", CellRegex, "Regex", `RegExp("^ord_[0-9]+$", "i")`},
		{"mink", CellMinMaxKey, "MinKey", `MinKey`},
		{"maxk", CellMinMaxKey, "MaxKey", `MaxKey`},
		{"nul", CellNull, "Null", `null`},
		{"arr", CellArray, "Array", `[NumberInt(1), "two"]`},
		{"dbref", CellDBRef, "DBRef", ""},
	}

	for _, tc := range checks {
		rv := raw.Lookup(tc.key)
		env := BSONRawValueToEnvelope(rv)
		if env.K != tc.wantKind || env.Raw != tc.wantRaw {
			t.Errorf("%s: got kind=%q raw=%q, want kind=%q raw=%q", tc.key, env.K, env.Raw, tc.wantKind, tc.wantRaw)
		}
		if tc.key == "i64" {
			if s, ok := env.V.(string); !ok || s != "9007199254740993" {
				t.Fatalf("Int64 must be lossless string, got %T %v", env.V, env.V)
			}
		}
		if tc.wantLit != "" {
			lit, _, err := BSONRawValueToShellLiteral(rv)
			if err != nil {
				t.Fatalf("%s BSONRawValueToShellLiteral error: %v", tc.key, err)
			}
			if lit != tc.wantLit {
				t.Errorf("%s literal: got %q, want %q", tc.key, lit, tc.wantLit)
			}
		}
	}
}

func TestFlattenMongoDocumentsTriStateAndCap(t *testing.T) {
	d1, _ := bson.Marshal(bson.D{
		{Key: "_id", Value: int32(1)},
		{Key: "shipping", Value: bson.D{{Key: "tier", Value: "EXPRESS"}, {Key: "note", Value: nil}}},
		{Key: "rare", Value: bson.D{{Key: "deep", Value: "only1of4"}}},
	})
	d2, _ := bson.Marshal(bson.D{
		{Key: "_id", Value: int32(2)},
		{Key: "shipping", Value: bson.D{{Key: "tier", Value: "STANDARD"}}},
	})
	d3, _ := bson.Marshal(bson.D{
		{Key: "_id", Value: int32(3)},
	})
	d4, _ := bson.Marshal(bson.D{
		{Key: "_id", Value: int32(4)},
	})

	cols, rows, ejsonDocs, err := FlattenMongoDocuments([]bson.Raw{d1, d2, d3, d4})
	if err != nil {
		t.Fatalf("FlattenMongoDocuments failed: %v", err)
	}
	if len(ejsonDocs) != 4 || len(rows) != 4 {
		t.Fatalf("unexpected row/ejson counts: %d / %d", len(rows), len(ejsonDocs))
	}

	colNames := make(map[string]bool, len(cols))
	for _, c := range cols {
		colNames[c.Name] = true
	}
	if !colNames["shipping.tier"] {
		t.Fatalf("expected 50%% nested path shipping.tier in columns: %+v", cols)
	}
	if colNames["shipping.note"] || colNames["rare.deep"] {
		t.Fatalf("unexpected <30%% nested path in columns: %+v", cols)
	}

	// Row 2 has no shipping -> shipping.tier must be CellMissing (not nil/CellNull).
	envRow3, ok := rows[2]["shipping.tier"].(CellEnvelope)
	if !ok || envRow3.K != CellMissing {
		t.Fatalf("expected CellMissing on absent nested field, got %#v", rows[2]["shipping.tier"])
	}

	// Cap at 40 columns even if document has 60 top-level fields.
	var big bson.D
	for i := 0; i < 60; i++ {
		big = append(big, bson.E{Key: fmt.Sprintf("f_%02d", i), Value: int32(i)})
	}
	rawBig, _ := bson.Marshal(big)
	bigCols, _, _, err := FlattenMongoDocuments([]bson.Raw{rawBig})
	if err != nil {
		t.Fatalf("FlattenMongoDocuments(big) failed: %v", err)
	}
	if len(bigCols) != MaxMongoFlattenCols {
		t.Fatalf("expected %d columns max, got %d", MaxMongoFlattenCols, len(bigCols))
	}
}

func TestFlattenMongoDocuments_DottedTopLevelKeyPathSegments(t *testing.T) {
	dTopDot, _ := bson.Marshal(bson.D{
		{Key: "_id", Value: int32(1)},
		{Key: "a.b", Value: "top-level-dotted"},
		{Key: "a", Value: bson.D{{Key: "b", Value: "nested-value"}}},
	})
	dSecond, _ := bson.Marshal(bson.D{
		{Key: "_id", Value: int32(2)},
		{Key: "a", Value: bson.D{{Key: "b", Value: "nested-2"}}},
	})

	cols, rows, _, err := FlattenMongoDocuments([]bson.Raw{dTopDot, dSecond})
	if err != nil {
		t.Fatalf("FlattenMongoDocuments failed: %v", err)
	}

	var topCol, nestedCol *ResultColumn
	for i := range cols {
		if len(cols[i].PathSegments) == 1 && cols[i].PathSegments[0] == "a.b" {
			topCol = &cols[i]
		}
		if len(cols[i].PathSegments) == 2 && cols[i].PathSegments[0] == "a" && cols[i].PathSegments[1] == "b" {
			nestedCol = &cols[i]
		}
	}
	if topCol == nil || nestedCol == nil {
		t.Fatalf("expected both top-level ['a.b'] and nested ['a','b'] columns without collision, got %+v", cols)
	}
	if topCol.Name == nestedCol.Name {
		t.Fatalf("expected distinct row keys for top-level and nested a.b, both got %q", topCol.Name)
	}
	if env, ok := rows[0][topCol.Name].(CellEnvelope); !ok || env.V != "top-level-dotted" {
		t.Fatalf("expected row[0][%q]=top-level-dotted, got %#v", topCol.Name, rows[0][topCol.Name])
	}
	if env, ok := rows[0][nestedCol.Name].(CellEnvelope); !ok || env.V != "nested-value" {
		t.Fatalf("expected row[0][%q]=nested-value, got %#v", nestedCol.Name, rows[0][nestedCol.Name])
	}
}
