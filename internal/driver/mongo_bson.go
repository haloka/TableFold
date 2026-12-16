package driver

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	// MaxMongoFlattenCols caps flattened grid columns per result page.
	MaxMongoFlattenCols = 40
	// MaxMongoFlattenDepth limits path traversal depth for flattened grid columns.
	MaxMongoFlattenDepth = 3
	// MaxMongoDocPreviewBytes caps raw EJSON stored inline in a grid cell envelope.
	MaxMongoDocPreviewBytes = 256 * 1024
)

// BSONRawToCanonicalEJSON encodes a BSON document to Canonical Extended JSON v2.
func BSONRawToCanonicalEJSON(raw bson.Raw) (string, error) {
	if len(raw) == 0 {
		return "{}", nil
	}
	b, err := bson.MarshalExtJSON(raw, true, false)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// BSONValueToCanonicalEJSON encodes a single bson.RawValue via a wrapped document to Canonical EJSON.
func BSONValueToCanonicalEJSON(rv bson.RawValue) (string, error) {
	if rv.Type == 0 {
		return "null", nil
	}
	b, err := bson.MarshalExtJSON(bson.D{{Key: "v", Value: rv}}, true, false)
	if err != nil {
		return "", err
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(b, &obj); err != nil {
		return "", err
	}
	if raw, ok := obj["v"]; ok {
		return string(raw), nil
	}
	return "null", nil
}

// MissingCellEnvelope returns the canonical CellEnvelope representing an absent MongoDB field.
func MissingCellEnvelope() CellEnvelope {
	return CellEnvelope{
		V:   nil,
		K:   CellMissing,
		Raw: "Missing",
		M:   map[string]any{"missing": true},
	}
}

// BSONRawValueToEnvelope losslessly converts a single BSON RawValue into a CellEnvelope.
func BSONRawValueToEnvelope(rv bson.RawValue) CellEnvelope {
	ejsonStr, _ := BSONValueToCanonicalEJSON(rv)

	switch rv.Type {
	case bson.TypeObjectID:
		oid := rv.ObjectID()
		return CellEnvelope{
			V:   oid.Hex(),
			K:   CellObjectID,
			Raw: "ObjectId",
			M: map[string]any{
				"bsonType": "objectId",
				"ts":       oid.Timestamp().UTC().Format(time.RFC3339),
				"ejson":    ejsonStr,
			},
		}

	case bson.TypeInt32:
		v := rv.Int32()
		return CellEnvelope{
			V:   int64(v),
			K:   CellInt,
			Raw: "Int32",
			M: map[string]any{
				"bsonType": "int32",
				"ejson":    ejsonStr,
			},
		}

	case bson.TypeInt64:
		v := rv.Int64()
		return CellEnvelope{
			V:   strconv.FormatInt(v, 10),
			K:   CellInt,
			Raw: "Int64",
			M: map[string]any{
				"bsonType": "int64",
				"ejson":    ejsonStr,
			},
		}

	case bson.TypeDouble:
		v := rv.Double()
		var disp any = v
		if math.IsNaN(v) {
			disp = "NaN"
		} else if math.IsInf(v, 1) {
			disp = "Infinity"
		} else if math.IsInf(v, -1) {
			disp = "-Infinity"
		}
		return CellEnvelope{
			V:   disp,
			K:   CellFloat,
			Raw: "Double",
			M: map[string]any{
				"bsonType": "double",
				"ejson":    ejsonStr,
			},
		}

	case bson.TypeDecimal128:
		d := rv.Decimal128()
		return CellEnvelope{
			V:   d.String(),
			K:   CellDecimal,
			Raw: "Decimal128",
			M: map[string]any{
				"bsonType": "decimal128",
				"ejson":    ejsonStr,
			},
		}

	case bson.TypeBoolean:
		b := rv.Boolean()
		return CellEnvelope{
			V:   b,
			K:   CellBool,
			Raw: "Boolean",
			M: map[string]any{
				"bsonType": "bool",
				"ejson":    ejsonStr,
			},
		}

	case bson.TypeString:
		s := rv.StringValue()
		totalLen := len(s)
		truncated := false
		if totalLen > MaxTextEnvelopeBytes {
			s = s[:MaxTextEnvelopeBytes]
			truncated = true
		}
		meta := map[string]any{
			"bsonType": "string",
			"len":      totalLen,
		}
		if truncated {
			meta["truncated"] = true
		} else {
			meta["ejson"] = ejsonStr
		}
		return CellEnvelope{
			V:   s,
			K:   CellString,
			Raw: "String",
			M:   meta,
		}

	case bson.TypeDateTime:
		ms := rv.DateTime()
		tm := time.UnixMilli(ms).UTC()
		return CellEnvelope{
			V:   tm.Format(time.RFC3339Nano),
			K:   CellTime,
			Raw: "Date",
			M: map[string]any{
				"bsonType": "date",
				"ms":       strconv.FormatInt(ms, 10),
				"ejson":    ejsonStr,
			},
		}

	case bson.TypeTimestamp:
		t, i := rv.Timestamp()
		return CellEnvelope{
			V:   fmt.Sprintf("Timestamp(%d, %d)", t, i),
			K:   CellBSONTimestamp,
			Raw: "Timestamp",
			M: map[string]any{
				"bsonType": "timestamp",
				"t":        t,
				"i":        i,
				"ejson":    ejsonStr,
			},
		}

	case bson.TypeBinary:
		sub, data := rv.Binary()
		if sub == 0x04 && len(data) == 16 {
			u := formatUUIDBytes(data)
			return CellEnvelope{
				V:   u,
				K:   CellUUID,
				Raw: "UUID",
				M: map[string]any{
					"bsonType": "uuid",
					"subType":  int(sub),
					"base64":   base64.StdEncoding.EncodeToString(data),
					"len":      len(data),
					"ejson":    ejsonStr,
				},
			}
		}
		truncated := len(data) > MaxBlobPreviewBytes
		previewSlice := data
		if truncated {
			previewSlice = data[:MaxBlobPreviewBytes]
		}
		meta := map[string]any{
			"bsonType":  "binData",
			"subType":   int(sub),
			"len":       len(data),
			"truncated": truncated,
			"hex":       "0x" + hex.EncodeToString(previewSlice),
		}
		if len(data) <= 4096 {
			meta["base64"] = base64.StdEncoding.EncodeToString(data)
			meta["ejson"] = ejsonStr
		} else {
			meta["base64"] = base64.StdEncoding.EncodeToString(previewSlice)
		}
		return CellEnvelope{
			V:   fmt.Sprintf("BinData(%d, %d B)", sub, len(data)),
			K:   CellBinary,
			Raw: "Binary",
			M:   meta,
		}

	case bson.TypeRegex:
		pat, opts := rv.Regex()
		return CellEnvelope{
			V:   fmt.Sprintf("/%s/%s", pat, opts),
			K:   CellRegex,
			Raw: "Regex",
			M: map[string]any{
				"bsonType": "regex",
				"pattern":  pat,
				"options":  opts,
				"ejson":    ejsonStr,
			},
		}

	case bson.TypeMinKey:
		return CellEnvelope{
			V:   "MinKey",
			K:   CellMinMaxKey,
			Raw: "MinKey",
			M: map[string]any{
				"bsonType": "minKey",
				"ejson":    ejsonStr,
			},
		}

	case bson.TypeMaxKey:
		return CellEnvelope{
			V:   "MaxKey",
			K:   CellMinMaxKey,
			Raw: "MaxKey",
			M: map[string]any{
				"bsonType": "maxKey",
				"ejson":    ejsonStr,
			},
		}

	case bson.TypeNull:
		return CellEnvelope{
			V:   nil,
			K:   CellNull,
			Raw: "Null",
			M: map[string]any{
				"bsonType": "null",
				"ejson":    "null",
			},
		}

	case bson.TypeUndefined:
		return MissingCellEnvelope()

	case bson.TypeArray:
		arr := rv.Array()
		elems, _ := arr.Values()
		truncated := len(arr) > MaxMongoDocPreviewBytes
		meta := map[string]any{
			"bsonType": "array",
			"count":    len(elems),
		}
		if truncated {
			meta["truncated"] = true
			meta["len"] = len(arr)
		} else {
			meta["ejson"] = ejsonStr
		}
		return CellEnvelope{
			V:   fmt.Sprintf("[ %d ]", len(elems)),
			K:   CellArray,
			Raw: "Array",
			M:   meta,
		}

	case bson.TypeEmbeddedDocument:
		doc := rv.Document()
		elems, _ := doc.Elements()
		kind := CellDocument
		rawName := "Object"
		bsonType := "object"
		if _, err := doc.LookupErr("$ref"); err == nil {
			if _, err2 := doc.LookupErr("$id"); err2 == nil {
				kind = CellDBRef
				rawName = "DBRef"
				bsonType = "dbRef"
			}
		}
		truncated := len(doc) > MaxMongoDocPreviewBytes
		meta := map[string]any{
			"bsonType": bsonType,
			"keys":     len(elems),
		}
		if truncated {
			meta["truncated"] = true
			meta["len"] = len(doc)
		} else {
			meta["ejson"] = ejsonStr
		}
		summary := fmt.Sprintf("{ %d keys }", len(elems))
		if len(ejsonStr) > 0 && len(ejsonStr) <= 80 {
			summary = ejsonStr
		}
		return CellEnvelope{
			V:   summary,
			K:   kind,
			Raw: rawName,
			M:   meta,
		}

	case bson.TypeDBPointer:
		ns, oid := rv.DBPointer()
		return CellEnvelope{
			V:   fmt.Sprintf("DBPointer(%s, %s)", ns, oid.Hex()),
			K:   CellDBRef,
			Raw: "DBPointer",
			M: map[string]any{
				"bsonType": "dbPointer",
				"ejson":    ejsonStr,
			},
		}

	case bson.TypeJavaScript:
		js := rv.JavaScript()
		return CellEnvelope{
			V:   js,
			K:   CellString,
			Raw: "JavaScript",
			M: map[string]any{
				"bsonType": "javascript",
				"ejson":    ejsonStr,
			},
		}

	case bson.TypeSymbol:
		sym := rv.Symbol()
		return CellEnvelope{
			V:   sym,
			K:   CellString,
			Raw: "Symbol",
			M: map[string]any{
				"bsonType": "symbol",
				"ejson":    ejsonStr,
			},
		}

	case bson.TypeCodeWithScope:
		code, _ := rv.CodeWithScope()
		return CellEnvelope{
			V:   code,
			K:   CellString,
			Raw: "CodeWithScope",
			M: map[string]any{
				"bsonType": "javascriptWithScope",
				"ejson":    ejsonStr,
			},
		}

	default:
		return CellEnvelope{
			V:   ejsonStr,
			K:   CellUnknown,
			Raw: rv.Type.String(),
			M: map[string]any{
				"bsonType": rv.Type.String(),
				"ejson":    ejsonStr,
			},
		}
	}
}

func formatUUIDBytes(b []byte) string {
	h := hex.EncodeToString(b)
	return fmt.Sprintf("%s-%s-%s-%s-%s", h[0:8], h[8:12], h[12:16], h[16:20], h[20:32])
}

// AnyToBSONRawValue marshals an arbitrary Go/BSON value into a bson.RawValue.
func AnyToBSONRawValue(v any) (bson.RawValue, error) {
	if rv, ok := v.(bson.RawValue); ok {
		return rv, nil
	}
	b, err := bson.Marshal(bson.D{{Key: "v", Value: v}})
	if err != nil {
		return bson.RawValue{}, err
	}
	return bson.Raw(b).Lookup("v"), nil
}

// BSONRawValueToShellLiteral converts a BSON RawValue into an exact-type MongoDB shell literal
// (returning the literal and human-readable BSON type label).
func BSONRawValueToShellLiteral(rv bson.RawValue) (literal string, bsonType string, err error) {
	switch rv.Type {
	case bson.TypeObjectID:
		return fmt.Sprintf("ObjectId(%q)", rv.ObjectID().Hex()), "ObjectId", nil
	case bson.TypeInt32:
		return fmt.Sprintf("NumberInt(%d)", rv.Int32()), "Int32", nil
	case bson.TypeInt64:
		return fmt.Sprintf("NumberLong(%q)", strconv.FormatInt(rv.Int64(), 10)), "Int64", nil
	case bson.TypeDouble:
		v := rv.Double()
		if math.IsNaN(v) {
			return `NumberDouble("NaN")`, "Double", nil
		}
		if math.IsInf(v, 1) {
			return `NumberDouble("Infinity")`, "Double", nil
		}
		if math.IsInf(v, -1) {
			return `NumberDouble("-Infinity")`, "Double", nil
		}
		s := strconv.FormatFloat(v, 'g', -1, 64)
		// Ensure integer-valued floats like 12.0 remain Double rather than becoming Int32 in JS.
		if !strings.ContainsAny(s, ".eE") {
			s += ".0"
		}
		return fmt.Sprintf("NumberDouble(%q)", s), "Double", nil
	case bson.TypeDecimal128:
		return fmt.Sprintf("NumberDecimal(%q)", rv.Decimal128().String()), "Decimal128", nil
	case bson.TypeBoolean:
		if rv.Boolean() {
			return "true", "Boolean", nil
		}
		return "false", "Boolean", nil
	case bson.TypeString:
		b, _ := json.Marshal(rv.StringValue())
		return string(b), "String", nil
	case bson.TypeDateTime:
		tm := time.UnixMilli(rv.DateTime()).UTC()
		return fmt.Sprintf("ISODate(%q)", tm.Format(time.RFC3339Nano)), "Date", nil
	case bson.TypeTimestamp:
		t, i := rv.Timestamp()
		return fmt.Sprintf("Timestamp(%d, %d)", t, i), "Timestamp", nil
	case bson.TypeBinary:
		sub, data := rv.Binary()
		if sub == 0x04 && len(data) == 16 {
			return fmt.Sprintf("UUID(%q)", formatUUIDBytes(data)), "UUID", nil
		}
		return fmt.Sprintf("BinData(%d, %q)", sub, base64.StdEncoding.EncodeToString(data)), "Binary", nil
	case bson.TypeRegex:
		pat, opts := rv.Regex()
		return fmt.Sprintf("RegExp(%q, %q)", pat, opts), "Regex", nil
	case bson.TypeMinKey:
		return "MinKey", "MinKey", nil
	case bson.TypeMaxKey:
		return "MaxKey", "MaxKey", nil
	case bson.TypeNull:
		return "null", "Null", nil
	case bson.TypeArray:
		elems, err := rv.Array().Values()
		if err != nil {
			return "", "", err
		}
		parts := make([]string, 0, len(elems))
		for _, el := range elems {
			lit, _, err := BSONRawValueToShellLiteral(el)
			if err != nil {
				return "", "", err
			}
			parts = append(parts, lit)
		}
		return "[" + strings.Join(parts, ", ") + "]", "Array", nil
	case bson.TypeEmbeddedDocument:
		elems, err := rv.Document().Elements()
		if err != nil {
			return "", "", err
		}
		parts := make([]string, 0, len(elems))
		for _, el := range elems {
			lit, _, err := BSONRawValueToShellLiteral(el.Value())
			if err != nil {
				return "", "", err
			}
			parts = append(parts, fmt.Sprintf("%s: %s", quoteMongoShellKey(el.Key()), lit))
		}
		if len(parts) == 0 {
			return "{}", "Object", nil
		}
		return "{ " + strings.Join(parts, ", ") + " }", "Object", nil
	default:
		ej, err := BSONValueToCanonicalEJSON(rv)
		if err != nil {
			return "", "", err
		}
		return ej, rv.Type.String(), nil
	}
}

func quoteMongoShellKey(k string) string {
	b, _ := json.Marshal(k)
	return string(b)
}

// EJSONValueToRawValue unmarshals a single EJSON JSON value (canonical or relaxed) into a bson.RawValue.
func EJSONValueToRawValue(ejsonVal []byte) (bson.RawValue, error) {
	trimmed := strings.TrimSpace(string(ejsonVal))
	if trimmed == "" {
		return bson.RawValue{}, fmt.Errorf("empty EJSON value")
	}
	wrapped := []byte(`{"v":` + trimmed + `}`)
	var doc bson.Raw
	if err := bson.UnmarshalExtJSON(wrapped, false, &doc); err != nil {
		return bson.RawValue{}, err
	}
	rv := doc.Lookup("v")
	if rv.Type == 0 {
		return bson.RawValue{Type: bson.TypeNull}, nil
	}
	return rv, nil
}

// EJSONValueToShellLiteral converts an EJSON JSON value into an exact MongoDB shell literal + BSON type name.
func EJSONValueToShellLiteral(ejsonVal []byte) (literal string, bsonType string, err error) {
	rv, err := EJSONValueToRawValue(ejsonVal)
	if err != nil {
		return "", "", err
	}
	return BSONRawValueToShellLiteral(rv)
}

// ExtractPathFromBSONRaw resolves a field path (including numeric array index segments) inside a BSON document.
func ExtractPathFromBSONRaw(doc bson.Raw, segments []string) (bson.RawValue, bool) {
	if len(segments) == 0 || len(doc) == 0 {
		return bson.RawValue{}, false
	}
	cur := bson.RawValue{Type: bson.TypeEmbeddedDocument, Value: doc}
	for _, seg := range segments {
		switch cur.Type {
		case bson.TypeEmbeddedDocument:
			d := cur.Document()
			next, err := d.LookupErr(seg)
			if err != nil {
				return bson.RawValue{}, false
			}
			cur = next
		case bson.TypeArray:
			idx, err := strconv.Atoi(seg)
			if err != nil || idx < 0 {
				return bson.RawValue{}, false
			}
			arr := cur.Array()
			next, err := arr.IndexErr(uint(idx))
			if err != nil {
				return bson.RawValue{}, false
			}
			cur = next
		default:
			return bson.RawValue{}, false
		}
	}
	if cur.Type == bson.TypeUndefined {
		return bson.RawValue{}, false
	}
	return cur, true
}

type flattenPathStat struct {
	name       string
	segs       []string
	depth      int
	order      int
	count      int
	kindCounts map[CellKind]int
	rawCounts  map[string]int
}

// FlattenMongoDocuments flattens a page of BSON documents into tri-state table columns (missing vs null),
// CellEnvelope rows, and Canonical EJSON document strings per docs/dba/13-mongodb.md §3.
func FlattenMongoDocuments(docs []bson.Raw) ([]ResultColumn, []map[string]any, []string, error) {
	docsEJSON := make([]string, len(docs))
	if len(docs) == 0 {
		return []ResultColumn{}, []map[string]any{}, docsEJSON, nil
	}

	pathMap := map[string]*flattenPathStat{}
	seq := 0

	recordPath := func(name string, segs []string, depth int, rv bson.RawValue, seenInDoc map[string]bool) {
		segKey := strings.Join(segs, "\x00")
		if seenInDoc[segKey] {
			return
		}
		seenInDoc[segKey] = true
		st := pathMap[segKey]
		if st == nil {
			seq++
			segsCopy := make([]string, len(segs))
			copy(segsCopy, segs)
			st = &flattenPathStat{
				name:       name,
				segs:       segsCopy,
				depth:      depth,
				order:      seq,
				kindCounts: map[CellKind]int{},
				rawCounts:  map[string]int{},
			}
			pathMap[segKey] = st
		}
		st.count++
		env := BSONRawValueToEnvelope(rv)
		st.kindCounts[env.K]++
		if env.Raw != "" {
			st.rawCounts[env.Raw]++
		}
	}

	var walkDoc func(d bson.Raw, prefix string, segs []string, depth int, seenInDoc map[string]bool)
	walkDoc = func(d bson.Raw, prefix string, segs []string, depth int, seenInDoc map[string]bool) {
		if depth > MaxMongoFlattenDepth {
			return
		}
		elems, err := d.Elements()
		if err != nil {
			return
		}
		for _, el := range elems {
			key := el.Key()
			val := el.Value()
			if val.Type == bson.TypeUndefined {
				continue
			}
			nextSegs := append(append([]string(nil), segs...), key)
			pathName := key
			if prefix != "" {
				pathName = prefix + "." + key
			}
			recordPath(pathName, nextSegs, depth, val, seenInDoc)
			if val.Type == bson.TypeEmbeddedDocument && depth < MaxMongoFlattenDepth {
				walkDoc(val.Document(), pathName, nextSegs, depth+1, seenInDoc)
			}
		}
	}

	for i, doc := range docs {
		ej, err := BSONRawToCanonicalEJSON(doc)
		if err != nil {
			return nil, nil, nil, err
		}
		docsEJSON[i] = ej
		seenInDoc := map[string]bool{}
		walkDoc(doc, "", nil, 1, seenInDoc)
	}

	minNestedCount := int(math.Ceil(float64(len(docs)) * 0.30))
	selected := make([]*flattenPathStat, 0, len(pathMap))
	for _, st := range pathMap {
		if st.depth == 1 || st.count >= minNestedCount {
			selected = append(selected, st)
		}
	}

	// Order: _id first, then top-level fields in first-seen order, then nested paths by frequency desc + order.
	sort.Slice(selected, func(i, j int) bool {
		a, b := selected[i], selected[j]
		if a.name == "_id" && b.name != "_id" {
			return true
		}
		if b.name == "_id" && a.name != "_id" {
			return false
		}
		if a.depth != b.depth {
			if a.depth == 1 {
				return true
			}
			if b.depth == 1 {
				return false
			}
			if a.count != b.count {
				return a.count > b.count
			}
		}
		return a.order < b.order
	})
	if len(selected) > MaxMongoFlattenCols {
		selected = selected[:MaxMongoFlattenCols]
	}

	usedNames := make(map[string]bool, len(selected))
	cols := make([]ResultColumn, len(selected))
	for i, st := range selected {
		colName := st.name
		if usedNames[colName] {
			alt := strings.Join(st.segs, " → ")
			if alt == "" || usedNames[alt] {
				alt = fmt.Sprintf("%s#%d", colName, i+1)
			}
			colName = alt
			st.name = colName
		}
		usedNames[colName] = true
		domKind := dominantKind(st.kindCounts)
		domType := dominantRaw(st.rawCounts)
		if domType == "" {
			domType = string(domKind)
		}
		isNum := domKind == CellInt || domKind == CellFloat || domKind == CellDecimal
		rawNum := domKind == CellDecimal || (domKind == CellInt && st.rawCounts["Int64"] > 0)
		cols[i] = ResultColumn{
			Name:         colName,
			Type:         domType,
			Kind:         domKind,
			Numeric:      isNum,
			RawNumeric:   rawNum,
			PK:           len(st.segs) == 1 && st.segs[0] == "_id",
			PathSegments: st.segs,
		}
	}

	rows := make([]map[string]any, len(docs))
	for i, doc := range docs {
		row := make(map[string]any, len(selected))
		for _, st := range selected {
			rv, ok := ExtractPathFromBSONRaw(doc, st.segs)
			if !ok {
				row[st.name] = MissingCellEnvelope()
				continue
			}
			row[st.name] = BSONRawValueToEnvelope(rv)
		}
		rows[i] = row
	}

	return cols, rows, docsEJSON, nil
}

func dominantKind(m map[CellKind]int) CellKind {
	best := CellUnknown
	bestN := -1
	for k, n := range m {
		if k == CellNull || k == CellMissing {
			continue
		}
		if n > bestN {
			best = k
			bestN = n
		}
	}
	if best == CellUnknown && m[CellNull] > 0 {
		return CellNull
	}
	return best
}

func dominantRaw(m map[string]int) string {
	best := ""
	bestN := -1
	for k, n := range m {
		if k == "Null" || k == "Missing" {
			continue
		}
		if n > bestN {
			best = k
			bestN = n
		}
	}
	if best == "" && m["Null"] > 0 {
		return "Null"
	}
	return best
}
