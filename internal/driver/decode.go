package driver

import (
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	// MaxSafeJSInt is 2^53 - 1 (Number.MAX_SAFE_INTEGER).
	MaxSafeJSInt int64 = 9007199254740991
	// MaxBlobPreviewBytes caps binary cell previews so large BLOBs never bloat memory or JSON.
	MaxBlobPreviewBytes = 64
	// MaxTextEnvelopeBytes caps inline TEXT cells before emitting a truncation CellEnvelope.
	MaxTextEnvelopeBytes = 64 * 1024
)

var (
	reDecimalScale = regexp.MustCompile(`(?i)(?:decimal|numeric)\s*\(\s*\d+\s*,\s*(\d+)\s*\)`)
	reBitWidth     = regexp.MustCompile(`(?i)^BIT\s*\(\s*(\d+)\s*\)`)
)

// CellEnvelope carries lossless wire type metadata when a bare JSON primitive is insufficient
// (e.g., SQLite storage-class drift, truncated large values, BSON subtypes).
type CellEnvelope struct {
	V   any            `json:"v"`
	K   CellKind       `json:"k"`
	Raw string         `json:"raw,omitempty"`
	M   map[string]any `json:"m,omitempty"`
}

// DecodeOptions configures engine-specific lossless row decoding.
type DecodeOptions struct {
	Dialect         Dialect
	EnableEnvelopes bool
	// DeclaredTypes optionally maps column names to declared DDL types (e.g. from TableDetail).
	DeclaredTypes map[string]string
}

// UnwrapCellValue extracts the underlying display/literal value when v is a CellEnvelope
// or a decoded JSON object shaped like {v, k}.
func UnwrapCellValue(v any) any {
	switch e := v.(type) {
	case CellEnvelope:
		return e.V
	case *CellEnvelope:
		if e == nil {
			return nil
		}
		return e.V
	case map[string]any:
		if _, hasV := e["v"]; hasV {
			if _, hasK := e["k"]; hasK {
				return e["v"]
			}
		}
	}
	return v
}

// SQLiteColumnAffinity implements SQLite Type Affinity rules (section 3.1 of SQLite docs) in exact order.
func SQLiteColumnAffinity(declaredType string) string {
	upper := strings.ToUpper(strings.TrimSpace(declaredType))
	switch {
	case strings.Contains(upper, "INT"):
		return "INTEGER"
	case strings.Contains(upper, "CHAR"), strings.Contains(upper, "CLOB"), strings.Contains(upper, "TEXT"):
		return "TEXT"
	case upper == "" || strings.Contains(upper, "BLOB"):
		return "BLOB"
	case strings.Contains(upper, "REAL"), strings.Contains(upper, "FLOA"), strings.Contains(upper, "DOUB"):
		return "REAL"
	default:
		return "NUMERIC"
	}
}

// SQLiteStorageClass maps a Go value scanned from modernc.org/sqlite into its SQLite storage class.
func SQLiteStorageClass(raw any) string {
	if raw == nil {
		return "NULL"
	}
	switch v := raw.(type) {
	case int64, int, int32, int16, int8, uint64, uint32, uint16, uint8, uint:
		return "INTEGER"
	case float64, float32:
		return "REAL"
	case string:
		return "TEXT"
	case []byte:
		return "BLOB"
	case bool:
		return "INTEGER"
	case time.Time:
		return "TEXT"
	default:
		_ = v
		return "TEXT"
	}
}

// DetectSQLiteAffinityDrift detects SQLite storage-class vs column-affinity drift without false positives.
// Per docs/dba/02-type-envelope.md §2.3: ONLY columns with INTEGER/REAL/NUMERIC affinity can drift,
// and ONLY when the stored value's runtime SQLite storage class is TEXT or BLOB.
func DetectSQLiteAffinityDrift(affinity string, raw any) (storageClass string, drift string) {
	storageClass = SQLiteStorageClass(raw)
	if storageClass != "TEXT" && storageClass != "BLOB" {
		return storageClass, ""
	}
	var shortAff string
	switch strings.ToUpper(affinity) {
	case "INTEGER":
		shortAff = "INT"
	case "REAL":
		shortAff = "REAL"
	case "NUMERIC":
		shortAff = "NUM"
	default:
		// TEXT / BLOB affinities and untyped columns never produce affinity drift.
		return storageClass, ""
	}
	return storageClass, fmt.Sprintf("%s≠%s", storageClass, shortAff)
}

// ClassifyColumnType maps a database column type string into a lossless ResultColumn descriptor.
func ClassifyColumnType(name, dbType string) ResultColumn {
	upper := strings.ToUpper(strings.TrimSpace(dbType))
	lowerName := strings.ToLower(strings.TrimSpace(name))
	col := ResultColumn{
		Name: name,
		Type: dbType,
		Kind: CellString,
	}

	switch {
	case upper == "UUID" || (strings.HasPrefix(upper, "BINARY(16)") && strings.Contains(lowerName, "uuid")):
		col.Kind = CellUUID
	case strings.HasPrefix(upper, "ENUM("):
		col.Kind = CellEnum
		col.EnumValues = parseEnumLiterals(dbType)
	case strings.HasPrefix(upper, "SET("):
		col.Kind = CellSet
		col.EnumValues = parseEnumLiterals(dbType)
	case upper == "GEOMETRY" || upper == "GEOGRAPHY" || upper == "POINT" || upper == "LINESTRING" || upper == "POLYGON" ||
		upper == "MULTIPOINT" || upper == "MULTILINESTRING" || upper == "MULTIPOLYGON" || upper == "GEOMETRYCOLLECTION":
		col.Kind = CellGeometry
	case strings.HasPrefix(upper, "VECTOR"):
		col.Kind = CellVector
	case upper == "INET" || upper == "CIDR" || upper == "MACADDR" || upper == "MACADDR8":
		col.Kind = CellNetwork
	case upper == "INTERVAL":
		col.Kind = CellInterval
	case strings.HasSuffix(upper, "[]") || (strings.HasPrefix(upper, "_") && len(upper) > 1):
		col.Kind = CellArray
		base := strings.TrimSuffix(upper, "[]")
		base = strings.TrimPrefix(base, "_")
		col.ElementKind = ClassifyColumnType("", base).Kind
	case strings.Contains(upper, "BLOB"), strings.Contains(upper, "BINARY"), upper == "BYTEA":
		col.Kind = CellBinary
	case strings.Contains(upper, "JSON"):
		col.Kind = CellJSON
	case strings.Contains(upper, "BOOL"), upper == "BIT", upper == "BIT(1)":
		col.Kind = CellBool
	case strings.HasPrefix(upper, "BIT("):
		if m := reBitWidth.FindStringSubmatch(upper); len(m) == 2 && m[1] != "1" {
			col.Kind = CellBits
		} else {
			col.Kind = CellBool
		}
	case strings.Contains(upper, "DECIMAL"), strings.Contains(upper, "NUMERIC"), strings.Contains(upper, "MONEY"):
		col.Kind = CellDecimal
		col.Numeric = true
		col.RawNumeric = true
		if m := reDecimalScale.FindStringSubmatch(dbType); len(m) == 2 {
			if s, err := strconv.Atoi(m[1]); err == nil {
				col.Scale = &s
			}
		}
	case strings.Contains(upper, "BIGINT"), upper == "INT8", strings.Contains(upper, "UNSIGNED"):
		col.Kind = CellInt
		col.Numeric = true
		col.RawNumeric = true
	case strings.Contains(upper, "INT"), upper == "SERIAL", upper == "SMALLSERIAL", upper == "BIGSERIAL":
		col.Kind = CellInt
		col.Numeric = true
	case strings.Contains(upper, "FLOAT"), strings.Contains(upper, "DOUBLE"), strings.Contains(upper, "REAL"):
		col.Kind = CellFloat
		col.Numeric = true
	case strings.Contains(upper, "TIME"), strings.Contains(upper, "DATE"), strings.Contains(upper, "YEAR"):
		col.Kind = CellTime
	default:
		col.Kind = CellString
	}
	return col
}

func parseEnumLiterals(dbType string) []string {
	open := strings.IndexByte(dbType, '(')
	close := strings.LastIndexByte(dbType, ')')
	if open < 0 || close <= open+1 {
		return nil
	}
	body := dbType[open+1 : close]
	var out []string
	var cur strings.Builder
	inQ := false
	for i := 0; i < len(body); i++ {
		ch := body[i]
		if !inQ {
			if ch == '\'' {
				inQ = true
				cur.Reset()
			}
			continue
		}
		if ch == '\'' {
			if i+1 < len(body) && body[i+1] == '\'' {
				cur.WriteByte('\'')
				i++
				continue
			}
			inQ = false
			out = append(out, cur.String())
			continue
		}
		cur.WriteByte(ch)
	}
	return out
}

// DecodeGeometryBytes decodes standard WKB, PostGIS EWKB, or MySQL [4-byte SRID][WKB] into WKT + SRID.
func DecodeGeometryBytes(b []byte) (wkt string, srid int, ok bool) {
	if len(b) < 21 {
		return "", 0, false
	}
	// If bytes 4 is byteOrder 0 or 1 and bytes 0..3 isn't valid byteOrder followed by WKB type, check MySQL 4-byte SRID prefix.
	tryDecode := func(buf []byte, prefixSRID int) (string, int, bool) {
		if len(buf) < 5 {
			return "", 0, false
		}
		boFlag := buf[0]
		if boFlag != 0 && boFlag != 1 {
			return "", 0, false
		}
		var order binary.ByteOrder = binary.LittleEndian
		if boFlag == 0 {
			order = binary.BigEndian
		}
		pos := 1
		if pos+4 > len(buf) {
			return "", 0, false
		}
		rawType := order.Uint32(buf[pos : pos+4])
		pos += 4
		const ewkbSRIDFlag = 0x20000000
		if rawType&ewkbSRIDFlag != 0 {
			if pos+4 > len(buf) {
				return "", 0, false
			}
			prefixSRID = int(order.Uint32(buf[pos : pos+4]))
			pos += 4
			rawType &^= ewkbSRIDFlag
		}
		geomType := rawType & 0xff
		readF64 := func() (float64, bool) {
			if pos+8 > len(buf) {
				return 0, false
			}
			u := order.Uint64(buf[pos : pos+8])
			pos += 8
			return math.Float64frombits(u), true
		}
		readPoint := func() (string, bool) {
			x, ok1 := readF64()
			y, ok2 := readF64()
			if !ok1 || !ok2 {
				return "", false
			}
			return fmt.Sprintf("%g %g", x, y), true
		}
		readRing := func() (string, bool) {
			if pos+4 > len(buf) {
				return "", false
			}
			n := int(order.Uint32(buf[pos : pos+4]))
			pos += 4
			if n < 0 || n > 100000 {
				return "", false
			}
			pts := make([]string, 0, n)
			for i := 0; i < n; i++ {
				pt, okp := readPoint()
				if !okp {
					return "", false
				}
				pts = append(pts, pt)
			}
			return strings.Join(pts, ", "), true
		}

		switch geomType {
		case 1: // POINT
			pt, okp := readPoint()
			if !okp {
				return "", 0, false
			}
			return fmt.Sprintf("POINT(%s)", pt), prefixSRID, true
		case 2: // LINESTRING
			line, okl := readRing()
			if !okl {
				return "", 0, false
			}
			return fmt.Sprintf("LINESTRING(%s)", line), prefixSRID, true
		case 3: // POLYGON
			if pos+4 > len(buf) {
				return "", 0, false
			}
			ringsCnt := int(order.Uint32(buf[pos : pos+4]))
			pos += 4
			if ringsCnt < 1 || ringsCnt > 10000 {
				return "", 0, false
			}
			rings := make([]string, 0, ringsCnt)
			for i := 0; i < ringsCnt; i++ {
				r, okr := readRing()
				if !okr {
					return "", 0, false
				}
				rings = append(rings, "("+r+")")
			}
			return fmt.Sprintf("POLYGON(%s)", strings.Join(rings, ", ")), prefixSRID, true
		default:
			return "", 0, false
		}
	}

	// MySQL encodes GEOMETRY as [4-byte little-endian SRID][WKB], so byte[4] is 0 or 1 and len(b) >= 25 for Point.
	if len(b) >= 25 && (b[4] == 0 || b[4] == 1) {
		mysqlSRID := int(binary.LittleEndian.Uint32(b[:4]))
		if w, s, good := tryDecode(b[4:], mysqlSRID); good {
			return w, s, true
		}
	}
	if w, s, good := tryDecode(b, 0); good {
		return w, s, true
	}
	return "", 0, false
}

// DecodeRows reads up to maxRows rows from rows using lossless encoding.
// If maxRows > 0 and an extra row exists, hasMore is true and the extra row is not returned.
func DecodeRows(rows *sql.Rows, maxRows int) ([]ResultColumn, []map[string]any, bool, error) {
	return DecodeRowsWithOptions(rows, maxRows, DecodeOptions{})
}

// DecodeRowsWithOptions reads up to maxRows rows from rows with engine-specific affinity & envelope decoding.
func DecodeRowsWithOptions(rows *sql.Rows, maxRows int, opts DecodeOptions) ([]ResultColumn, []map[string]any, bool, error) {
	colTypes, err := rows.ColumnTypes()
	if err != nil {
		return nil, nil, false, err
	}
	colNames, err := rows.Columns()
	if err != nil {
		return nil, nil, false, err
	}

	cols := make([]ResultColumn, len(colNames))
	for i, name := range colNames {
		dbType := ""
		if i < len(colTypes) && colTypes[i] != nil {
			dbType = colTypes[i].DatabaseTypeName()
			if prec, scale, ok := colTypes[i].DecimalSize(); ok && scale > 0 {
				if dbType == "" {
					dbType = fmt.Sprintf("DECIMAL(%d,%d)", prec, scale)
				} else if !strings.Contains(dbType, "(") {
					dbType = fmt.Sprintf("%s(%d,%d)", dbType, prec, scale)
				}
			}
		}
		if dbType == "" && opts.DeclaredTypes != nil {
			dbType = opts.DeclaredTypes[name]
		}
		cols[i] = ClassifyColumnType(name, dbType)
		if opts.Dialect == DialectSQLite {
			cols[i].Affinity = SQLiteColumnAffinity(dbType)
		}
	}
	DeduplicateColumnNames(cols)

	rawVals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range rawVals {
		ptrs[i] = &rawVals[i]
	}

	out := make([]map[string]any, 0, min(maxRows, 256))
	hasMore := false

	for rows.Next() {
		if maxRows > 0 && len(out) >= maxRows {
			hasMore = true
			break
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, nil, false, err
		}
		row := make(map[string]any, len(cols))
		for i, col := range cols {
			val, rawNum := decodeCellValueWithOptions(rawVals[i], col, opts)
			if rawNum {
				cols[i].RawNumeric = true
			}
			row[col.Name] = val
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, false, err
	}
	return cols, out, hasMore, nil
}

func decodeCellValue(v any, col ResultColumn) (val any, forceRawNumeric bool) {
	return decodeCellValueWithOptions(v, col, DecodeOptions{})
}

func decodeCellValueWithOptions(v any, col ResultColumn, opts DecodeOptions) (val any, forceRawNumeric bool) {
	if v == nil {
		return nil, false
	}

	// SQLite storage-class vs column-affinity drift check before string coercion.
	if opts.Dialect == DialectSQLite && opts.EnableEnvelopes && col.Affinity != "" {
		sc, drift := DetectSQLiteAffinityDrift(col.Affinity, v)
		if drift != "" {
			var displayVal any
			var cellKind CellKind = CellString
			switch x := v.(type) {
			case string:
				if len(x) > MaxTextEnvelopeBytes {
					displayVal = x[:MaxTextEnvelopeBytes]
				} else {
					displayVal = x
				}
			case []byte:
				cellKind = CellBinary
				displayVal = formatBlobPreview(x)
			default:
				displayVal = fmt.Sprintf("%v", v)
			}
			meta := map[string]any{
				"drift":        drift,
				"storageClass": sc,
				"affinity":     col.Affinity,
			}
			if s, ok := v.(string); ok && len(s) > MaxTextEnvelopeBytes {
				meta["truncated"] = true
				meta["len"] = len(s)
			}
			if b, ok := v.([]byte); ok && len(b) > MaxBlobPreviewBytes {
				meta["truncated"] = true
				meta["len"] = len(b)
			}
			return CellEnvelope{
				V:   displayVal,
				K:   cellKind,
				Raw: sc,
				M:   meta,
			}, false
		}
	}

	switch x := v.(type) {
	case int64:
		if col.RawNumeric || x > MaxSafeJSInt || x < -MaxSafeJSInt {
			return strconv.FormatInt(x, 10), true
		}
		return x, false
	case uint64:
		if col.RawNumeric || x > uint64(MaxSafeJSInt) {
			return strconv.FormatUint(x, 10), true
		}
		return int64(x), false
	case int32:
		return int64(x), false
	case int:
		return int64(x), false
	case float64:
		return x, false
	case float32:
		return float64(x), false
	case bool:
		return x, false
	case time.Time:
		upperType := strings.ToUpper(col.Type)
		if strings.Contains(upperType, "TZ") {
			if x.Nanosecond() > 0 {
				return x.Format("2006-01-02 15:04:05.999999-07:00"), false
			}
			return x.Format("2006-01-02 15:04:05-07:00"), false
		}
		if x.Nanosecond() > 0 {
			return x.Format("2006-01-02 15:04:05.999999"), false
		}
		return x.Format("2006-01-02 15:04:05"), false
	case []byte:
		if opts.EnableEnvelopes && col.Kind == CellGeometry {
			if wkt, srid, ok := DecodeGeometryBytes(x); ok {
				return CellEnvelope{
					V: wkt,
					K: CellGeometry,
					M: map[string]any{"srid": srid, "len": len(x)},
				}, false
			}
		}
		if opts.EnableEnvelopes && col.Kind == CellBinary && len(x) > MaxBlobPreviewBytes {
			return CellEnvelope{
				V: formatBlobPreview(x),
				K: CellBinary,
				M: map[string]any{"truncated": true, "len": len(x)},
			}, false
		}
		return decodeBytes(x, col)
	case string:
		if opts.EnableEnvelopes && len(x) > MaxTextEnvelopeBytes {
			return CellEnvelope{
				V: x[:MaxTextEnvelopeBytes],
				K: col.Kind,
				M: map[string]any{"truncated": true, "len": len(x)},
			}, false
		}
		return decodeString(x, col)
	default:
		return fmt.Sprintf("%v", v), false
	}
}

func decodeBytes(b []byte, col ResultColumn) (any, bool) {
	if col.Kind == CellBool && len(b) == 1 {
		if b[0] == 1 {
			return true, false
		}
		if b[0] == 0 {
			return false, false
		}
	}
	if col.Kind == CellBinary {
		return formatBlobPreview(b), false
	}
	return decodeString(string(b), col)
}

// DeduplicateColumnNames ensures duplicate column names (e.g. JOIN id, id) receive unique map keys (id, id_2).
func DeduplicateColumnNames(cols []ResultColumn) {
	used := make(map[string]bool, len(cols))
	counts := make(map[string]int, len(cols))
	for i := range cols {
		base := cols[i].Name
		if base == "" {
			base = fmt.Sprintf("column_%d", i+1)
		}
		if !used[base] {
			used[base] = true
			counts[base] = 1
			cols[i].Name = base
			continue
		}
		n := counts[base]
		if n < 1 {
			n = 1
		}
		for {
			n++
			cand := fmt.Sprintf("%s_%d", base, n)
			if !used[cand] {
				used[cand] = true
				counts[base] = n
				cols[i].Name = cand
				break
			}
		}
	}
}

func decodeString(s string, col ResultColumn) (any, bool) {
	switch col.Kind {
	case CellDecimal:
		return s, true
	case CellInt:
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			if col.RawNumeric || n > MaxSafeJSInt || n < -MaxSafeJSInt {
				return s, true
			}
			return n, false
		}
		// Unsigned 64-bit integer > MaxInt64
		if _, err := strconv.ParseUint(s, 10, 64); err == nil {
			return s, true
		}
		return s, false
	case CellFloat:
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return f, false
		}
		return s, false
	case CellBool:
		if s == "1" || strings.EqualFold(s, "true") || s == "t" {
			return true, false
		}
		if s == "0" || strings.EqualFold(s, "false") || s == "f" {
			return false, false
		}
		return s, false
	default:
		return s, false
	}
}

func formatBlobPreview(b []byte) string {
	n := len(b)
	if n == 0 {
		return "0x"
	}
	shown := min(n, MaxBlobPreviewBytes)
	h := hex.EncodeToString(b[:shown])
	if n > shown {
		return fmt.Sprintf("[BLOB %d bytes: 0x%s…]", n, h)
	}
	return "0x" + h
}
