# 02 · Lossless Type Wire Format (`CellEnvelope`)

Goal: Any value read from the database, displayed and edited in the UI, and compiled back into a write-back statement must preserve both its type and value. The existing `rawNumeric` behavior (integers beyond $2^{53}-1$ and all `DECIMAL` values transmitted as strings) is retained, with a type envelope added on top.

## 1. Wire Format

Simple primitives are still transmitted bare (string, number, boolean, null); values are wrapped in an envelope only when type metadata is needed, keeping payload size compact.

```go
type CellEnvelope struct {
    V   any            `json:"v"`           // display & editing value (decimal string for large numbers)
    K   CellKind       `json:"k"`           // renderer / editor category
    Raw string         `json:"raw,omitempty"` // per-cell raw type (provided only when different from column type, e.g. SQLite storage class)
    M   map[string]any `json:"m,omitempty"`   // extra metadata: BSON subtype, SRID, truncation, drift
}
```

Column-level metadata lives in `ResultColumn` instead of repeating on every cell:

```ts
interface ResultColumn {
  name: string;
  type: string;          // engine raw type name: 'bigint unsigned' / 'int4[]' / 'INT' / 'ObjectId'
  kind: CellKind;
  rawNumeric?: boolean;
  enumValues?: string[]; // MySQL ENUM / SET, PG enum
  elementKind?: CellKind;// array element kind
  srid?: number;
  affinity?: 'INTEGER' | 'TEXT' | 'REAL' | 'NUMERIC' | 'BLOB'; // SQLite
  pk?: boolean; provenance?: boolean; scale?: number;
}
```

`CellKind` expands from the existing 9 kinds to: `null` `missing` `int` `decimal` `float` `bool` `string` `time` `interval` `json` `binary` `uuid` `enum` `set` `bits` `array` `document` `geometry` `network` `range` `vector` `objectId` `bsonTimestamp` `regex` `minMaxKey` `dbRef` `unknown`.

Truncation: `TEXT` over 64 KB, binary values, and documents over 256 KB transmit only a prefix with `M = {"truncated": true, "len": <byteCount>}`; opening the Cell Inspector fetches the full value by primary key or `_id`.

## 2. Per-Engine Decoding Rules

### 2.1 MySQL

| Raw Type | kind | Rule |
| :--- | :--- | :--- |
| `BIGINT UNSIGNED`, integers exceeding $2^{53}$ | `int` + rawNumeric | Decimal string |
| `DECIMAL(p,s)` | `decimal` + rawNumeric | Exact string, `scale = s` |
| `TINYINT(1)` | `bool` (display) | Written back as integer `0/1` |
| `BIT(n)` | `bits` | `M.bits = n`, value as `0b…` string; inspector also displays hex |
| `ENUM` / `SET` | `enum` / `set` | `enumValues` parsed from `information_schema.COLUMNS.COLUMN_TYPE` |
| `DATETIME` / `TIMESTAMP` / `DATE` / `TIME` / `YEAR` | `time` | Zero-dates `0000-00-00` kept as exact strings, never converted to null; `TIME` allows ±838 hours |
| `JSON` | `json` | Raw string, parsed by frontend |
| `GEOMETRY` family | `geometry` | Driver returns "4-byte SRID + WKB"; extract SRID, decode WKB to WKT, store `srid` on column metadata |
| `VECTOR` (9.0+) | `vector` | Value as `float32` array; `M.dim` |
| `BINARY(16)` with `uuid` in column name or comment | `uuid` (hint) | Display UUID text; write back as `UUID_TO_BIN('…')` |

### 2.2 PostgreSQL

| Raw Type | kind | Rule |
| :--- | :--- | :--- |
| `int8`, `numeric` | `int` / `decimal` + rawNumeric | `numeric` `NaN` / `Infinity` (14+) kept as exact strings |
| Array `T[]` | `array` | `elementKind` determined by element type; multi-dimensional nesting preserved |
| `json` / `jsonb` | `json` | `M.binary = true` marks `jsonb` |
| `uuid` | `uuid` | |
| `inet` / `cidr` / `macaddr` | `network` | |
| `interval` | `interval` | ISO 8601 text |
| `int4range` and other range / multirange types | `range` | `{lower, upper, lowerInc, upperInc, empty}` |
| `hstore` | `document` | Key-value pairs |
| `tsvector` | `string` | Read-only display |
| `oid` / `regclass` | `string` | Read-only |
| PostGIS `geometry` / `geography` | `geometry` | Driver receives EWKB → WKT + SRID |
| pgvector `vector(N)` | `vector` | `M.dim = N` |
| User `enum` | `enum` | `enumValues` fetched from `pg_enum` |
| `domain` | Underlying type's `kind` | `M.domain = <name>` |

### 2.3 SQLite: Storage Class and Affinity Drift

When `modernc.org/sqlite` scans into `any`, the Go type maps directly to the storage class with no extra query needed:

| Go Type | Storage Class |
| :--- | :--- |
| `nil` | NULL |
| `int64` | INTEGER |
| `float64` | REAL |
| `string` | TEXT |
| `[]byte` | BLOB |

Column affinity is derived from the declared type (official SQLite rules, matched in order): contains `INT` → INTEGER; contains `CHAR` / `CLOB` / `TEXT` → TEXT; contains `BLOB` or untyped → BLOB; contains `REAL` / `FLOA` / `DOUB` → REAL; otherwise → NUMERIC.

**Drift Detection**: Only columns with INTEGER / REAL / NUMERIC affinity can experience drift—these columns try to coerce input into numbers and fall back to storing TEXT or BLOB if conversion fails. Therefore, the rule is:

> Column affinity ∈ {INTEGER, REAL, NUMERIC} AND cell storage class ∈ {TEXT, BLOB} → drift detected; envelope sets `Raw = "TEXT"` and `M.drift = "TEXT≠INT"`.

TEXT affinity converts numbers to text, BLOB affinity performs no conversion, and `STRICT` tables reject mismatched values—none of those three produce drift.

Dates: SQLite has no native date type. Inspect the first 50 non-null values of the column to infer convention (ISO text / Unix seconds / Julian real); `M.dateConvention` tells the frontend how to render, and write-back preserves the original convention.

### 2.4 MongoDB: Extended JSON v2

The backend converts `bson.Raw` to canonical EJSON for transport to preserve exact types:

| BSON Type | kind | Wire Representation |
| :--- | :--- | :--- |
| ObjectId | `objectId` | `{"$oid": "…"}`; inspector displays embedded timestamp |
| Int32 / Int64 / Double | `int` / `float` | `{"$numberInt"}` / `{"$numberLong"}` / `{"$numberDouble"}` |
| Decimal128 | `decimal` | `{"$numberDecimal": "…"}` |
| Date | `time` | `{"$date": {"$numberLong": "…"}}` |
| Timestamp | `bsonTimestamp` | `{"$timestamp": {"t": …, "i": …}}` |
| Binary | `binary` / `uuid` | `{"$binary": {"base64", "subType"}}`; subType 04 renders as UUID |
| Regex | `regex` | `{"$regularExpression": {…}}` |
| MinKey / MaxKey | `minMaxKey` | `{"$minKey": 1}` |
| DBRef | `dbRef` | `{"$ref", "$id"}` |
| Missing field | `missing` | Rendered as gray diagonal slash in grid, distinct from `null` |

### 2.5 Redis / Valkey: Binary-Safe Keys & Values

Every Redis key name, hash field, set/list/zset member, and value is checked via `utf8.Valid` and control-character inspection:
- Valid UTF-8 values map to `string`, `int` / `float` (when numeric), `json` (valid JSON object/array or `ReJSON-RL`), `geometry` (`GEOPOS`), or `bits` (`BITFIELD`/bitmap) depending on command context.
- Non-UTF-8 byte slices or strings with raw control bytes (Protobuf, Java serialization, gzip, raw UUIDs) wrap in `CellEnvelope{K: "binary", V: hexEscapedStr, Raw: "bytes", M: {"base64": b64, "byteLen": n}}` so lossless round-trips emit `"\xHH..."` literals without `\ufffd` replacement corruption.

## 3. Write-Back Literals

The frontend submits only `{column, newValue(envelope)}`; the backend `LiteralFor(engine, column, value)` compiles the literal, continuing the "generate statement → user review" workflow.

| kind | MySQL | PostgreSQL | SQLite | MongoDB (shell) | Redis (`redis-cli`) |
| :--- | :--- | :--- | :--- | :--- | :--- |
| int / decimal | `123` (unquoted) | `123` | `123` | `NumberLong("123")` / `NumberDecimal("1.50")`; `NumberInt(3)` for Int32 | `"123"` (double-quoted string/float arg) |
| bool | `1` / `0` | `TRUE` / `FALSE` | `1` / `0` | `true` | `"1"` / `"0"` or `true` in JSON |
| string | `'it''s'` | `'it''s'` | `'it''s'` | `"it's"` | `"it's"` (with `\"`, `\\`, `\n`, `\xHH` escapes) |
| time | `'2026-12-08 10:00:00'` | `'2026-12-08 10:00:00+08'::timestamptz` | Preserves column's convention | `ISODate("2026-12-08T02:00:00Z")` | Epoch ms / ISO string (`Stream` ID `<ms>-<seq>`) |
| json | `'{…}'` | `'{…}'::jsonb` | `'{…}'` | Nested document literal | `JSON.SET "<k>" "$" '{…}'` or `SET "<k>" '{…}' KEEPTTL` |
| array | — | `ARRAY[1,2]::int4[]` | — | `[1, 2]` | `RPUSH` / `JSON.SET` |
| binary | `X'0A0B'` | `'\x0a0b'::bytea` | `X'0A0B'` | `BinData(0, "Cgs=")` | `"\x0a\x0b"` |
| uuid | `UUID_TO_BIN('…')` | `'…'::uuid` | `'…'` or `X'…'` matching original storage class | `UUID("…")` | String or `"\xHH..."` bytes |
| geometry | `ST_GeomFromText('POINT(1 2)', 4326)` | `ST_GeomFromText('POINT(1 2)', 4326)` | — | GeoJSON document | `GEOADD "<k>" <lon> <lat> "<member>"` |
| bits | `b'1010'` | `B'1010'` | — | — | `SETBIT "<k>" <offset> <0\|1>` |
| enum / set | `'a'` / `'a,b'` | `'a'::mood` | — | — | — |
| objectId | — | — | — | `ObjectId("…")` | — |

Rules:

- Generated columns, non-updatable view columns, and `tsvector` / `oid` are read-only.
- On SQLite write-back, if the original cell's storage class is TEXT while the column affinity is INTEGER (a drifted cell), write-back preserves the original storage class by default and flags "Preserve drift" in the change plan; the user can opt into "Fix to INTEGER".
- MongoDB write-back preserves the original BSON type by default; if the user explicitly changes the type, annotate "Type change Int32 → Int64" alongside the `$set` statement.
