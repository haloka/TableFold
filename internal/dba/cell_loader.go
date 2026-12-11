package dba

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/i18n"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// MaxFullCellBytes caps full-value retrieval for oversized TEXT/BLOB cells (4 MiB).
const MaxFullCellBytes = 4 * 1024 * 1024

// LoadCellRequest identifies a single truncated cell by schema, table, column, and row primary/unique key.
type LoadCellRequest struct {
	ConnID string         `json:"connId"`
	Schema string         `json:"schema"`
	Table  string         `json:"table"`
	Column string         `json:"column"`
	RowKey map[string]any `json:"rowKey"`
}

// LoadCellFull retrieves the full (up to 4 MiB) untruncated value of a cell using validated column names and bound key params.
func LoadCellFull(ctx context.Context, drv driver.DBDriver, req LoadCellRequest) (driver.CellEnvelope, error) {
	if strings.TrimSpace(req.Table) == "" || strings.TrimSpace(req.Column) == "" {
		return driver.CellEnvelope{}, fmt.Errorf("%s", i18n.T(ctx, "dba.cell_missing_table_col"))
	}
	if len(req.RowKey) == 0 {
		return driver.CellEnvelope{}, fmt.Errorf("%s", i18n.T(ctx, "dba.cell_missing_rowkey"))
	}

	if drv.Dialect() == driver.DialectMongoDB {
		return loadMongoCellFull(ctx, drv, req)
	}
	if drv.Dialect() == driver.DialectRedis {
		return loadRedisCellFull(ctx, drv, req)
	}

	schema := req.Schema
	if schema == "" && drv.Dialect() == driver.DialectSQLite {
		schema = "main"
	} else if drv.Dialect() == driver.DialectPostgres {
		schema = driver.PostgresNamespace(req.Schema)
	}

	detail, err := drv.DescribeTable(ctx, schema, req.Table)
	if err != nil {
		return driver.CellEnvelope{}, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.cell_describe_failed"), err)
	}
	validCols := make(map[string]driver.ColumnMeta, len(detail.Columns))
	for _, c := range detail.Columns {
		validCols[c.Name] = c
	}
	targetMeta, ok := validCols[req.Column]
	if !ok {
		return driver.CellEnvelope{}, fmt.Errorf("%s", i18n.T(ctx, "dba.cell_col_not_found", req.Column, req.Table))
	}

	quoteID := func(id string) string {
		if drv.Dialect().UsesDoubleQuoteIdent() {
			return `"` + strings.ReplaceAll(id, `"`, `""`) + `"`
		}
		return "`" + strings.ReplaceAll(id, "`", "``") + "`"
	}

	var whereParts []string
	var args []any
	idx := 1
	for k, rawVal := range req.RowKey {
		if _, ok := validCols[k]; !ok {
			return driver.CellEnvelope{}, fmt.Errorf("%s", i18n.T(ctx, "dba.cell_key_col_not_found", k, req.Table))
		}
		val := driver.UnwrapCellValue(rawVal)
		if val == nil {
			whereParts = append(whereParts, fmt.Sprintf("%s IS NULL", quoteID(k)))
			continue
		}
		placeholder := "?"
		if drv.Dialect() == driver.DialectPostgres {
			placeholder = fmt.Sprintf("$%d", idx)
			idx++
		}
		whereParts = append(whereParts, fmt.Sprintf("%s = %s", quoteID(k), placeholder))
		args = append(args, val)
	}
	if len(whereParts) == 0 {
		return driver.CellEnvelope{}, fmt.Errorf("%s", i18n.T(ctx, "dba.cell_bad_rowkey"))
	}

	qualTable := quoteID(req.Table)
	if schema != "" {
		qualTable = quoteID(schema) + "." + qualTable
	}
	query := fmt.Sprintf("SELECT %s FROM %s WHERE %s LIMIT 1", quoteID(req.Column), qualTable, strings.Join(whereParts, " AND "))

	if drv.RawDB() == nil {
		return driver.CellEnvelope{}, fmt.Errorf("raw SQL handle unavailable for dialect %s", drv.Dialect())
	}
	var raw any
	if err := drv.RawDB().QueryRowContext(ctx, query, args...).Scan(&raw); err != nil {
		if err == sql.ErrNoRows {
			return driver.CellEnvelope{}, fmt.Errorf("%s", i18n.T(ctx, "dba.cell_not_found"))
		}
		return driver.CellEnvelope{}, err
	}

	rc := driver.ClassifyColumnType(req.Column, targetMeta.Type)
	if drv.Dialect() == driver.DialectSQLite {
		rc.Affinity = driver.SQLiteColumnAffinity(targetMeta.Type)
	}

	if raw == nil {
		return driver.CellEnvelope{V: nil, K: driver.CellNull}, nil
	}

	switch x := raw.(type) {
	case []byte:
		if rc.Kind == driver.CellGeometry {
			if wkt, srid, good := driver.DecodeGeometryBytes(x); good {
				return driver.CellEnvelope{
					V: wkt,
					K: driver.CellGeometry,
					M: map[string]any{"srid": srid, "len": len(x), "hex": "0x" + hex.EncodeToString(x[:min(len(x), 4096)])},
				}, nil
			}
		}
		total := len(x)
		capped := false
		slice := x
		if total > MaxFullCellBytes {
			slice = x[:MaxFullCellBytes]
			capped = true
		}
		return driver.CellEnvelope{
			V: "0x" + hex.EncodeToString(slice),
			K: driver.CellBinary,
			M: map[string]any{"len": total, "capped": capped, "loadedFull": true},
		}, nil

	case string:
		total := len(x)
		capped := false
		out := x
		if total > MaxFullCellBytes {
			out = x[:MaxFullCellBytes]
			capped = true
		}
		meta := map[string]any{"len": total, "capped": capped, "loadedFull": true}
		env := driver.CellEnvelope{
			V: out,
			K: rc.Kind,
			M: meta,
		}
		if drv.Dialect() == driver.DialectSQLite && rc.Affinity != "" {
			if sc, drift := driver.DetectSQLiteAffinityDrift(rc.Affinity, x); drift != "" {
				env.Raw = sc
				meta["drift"] = drift
				meta["storageClass"] = sc
			}
		}
		return env, nil

	default:
		return driver.CellEnvelope{
			V: fmt.Sprintf("%v", raw),
			K: rc.Kind,
			M: map[string]any{"loadedFull": true},
		}, nil
	}
}

func loadMongoCellFull(ctx context.Context, drv driver.DBDriver, req LoadCellRequest) (driver.CellEnvelope, error) {
	md, ok := drv.(*driver.MongoDriver)
	if !ok {
		return driver.CellEnvelope{}, fmt.Errorf("%s", i18n.T(ctx, "dba.cell_not_mongo"))
	}
	rawID, hasID := req.RowKey["_id"]
	if !hasID {
		return driver.CellEnvelope{}, fmt.Errorf("%s", i18n.T(ctx, "dba.cell_mongo_need_id"))
	}
	idVal := driver.UnwrapCellValue(rawID)
	var filter bson.D
	if idStr, ok := idVal.(string); ok {
		if len(idStr) == 24 {
			if oid, err := bson.ObjectIDFromHex(idStr); err == nil {
				filter = bson.D{{Key: "_id", Value: oid}}
			}
		}
		if filter == nil {
			if rv, err := driver.EJSONValueToRawValue([]byte(idStr)); err == nil {
				filter = bson.D{{Key: "_id", Value: rv}}
			} else {
				filter = bson.D{{Key: "_id", Value: idStr}}
			}
		}
	} else {
		filter = bson.D{{Key: "_id", Value: idVal}}
	}

	dbName := req.Schema
	if dbName == "" {
		dbName = drv.Profile().Database
	}
	if dbName == "" {
		dbName = "test"
	}
	var doc bson.Raw
	if err := md.Client().Database(dbName).Collection(req.Table).FindOne(ctx, filter).Decode(&doc); err != nil {
		return driver.CellEnvelope{}, err
	}
	rv, found := driver.ExtractPathFromBSONRaw(doc, strings.Split(req.Column, "."))
	if !found {
		return driver.MissingCellEnvelope(), nil
	}
	env := driver.BSONRawValueToEnvelope(rv)
	if env.M == nil {
		env.M = map[string]any{}
	}
	env.M["loadedFull"] = true
	return env, nil
}

func loadRedisCellFull(ctx context.Context, drv driver.DBDriver, req LoadCellRequest) (driver.CellEnvelope, error) {
	rd, ok := drv.(*driver.RedisDriver)
	if !ok {
		return driver.CellEnvelope{}, fmt.Errorf("%s", i18n.T(ctx, "dba.redis_not_driver"))
	}
	key := strings.TrimSpace(req.Table)
	if rkKey, hasKey := req.RowKey["key"]; hasKey {
		if ks := strings.TrimSpace(fmt.Sprint(driver.UnwrapCellValue(rkKey))); ks != "" && ks != "<nil>" {
			key = ks
		}
	}
	if key == "" {
		return driver.CellEnvelope{}, fmt.Errorf("%s", i18n.T(ctx, "dba.cell_missing_table_col"))
	}

	c := rd.Client()
	kType, err := c.Type(ctx, key).Result()
	if err != nil {
		return driver.CellEnvelope{}, err
	}
	if kType == "none" || kType == "" {
		return driver.CellEnvelope{}, fmt.Errorf("%s", i18n.T(ctx, "dba.cell_not_found"))
	}

	switch kType {
	case "string":
		if req.Column == "key" {
			return redisBytesToFullEnvelope([]byte(key), len(key)), nil
		}
		totalLen, _ := c.StrLen(ctx, key).Result()
		raw, gerr := c.GetRange(ctx, key, 0, int64(MaxFullCellBytes)-1).Bytes()
		if gerr == redis.Nil {
			return driver.CellEnvelope{V: nil, K: driver.CellNull}, nil
		}
		if gerr != nil {
			return driver.CellEnvelope{}, gerr
		}
		total := int(totalLen)
		if total < len(raw) {
			total = len(raw)
		}
		return redisBytesToFullEnvelope(raw, total), nil

	case "hash":
		fieldVal := driver.UnwrapCellValue(req.RowKey["field"])
		fieldStr := fmt.Sprint(fieldVal)
		if req.Column == "field" {
			return redisBytesToFullEnvelope([]byte(fieldStr), len(fieldStr)), nil
		}
		raw, gerr := c.HGet(ctx, key, fieldStr).Bytes()
		if gerr == redis.Nil {
			return driver.CellEnvelope{V: nil, K: driver.CellNull}, nil
		}
		if gerr != nil {
			return driver.CellEnvelope{}, gerr
		}
		return redisBytesToFullEnvelope(raw, len(raw)), nil

	case "list":
		idxVal := driver.UnwrapCellValue(req.RowKey["index"])
		idx, perr := strconv.ParseInt(strings.TrimSpace(fmt.Sprint(idxVal)), 10, 64)
		if perr != nil {
			return driver.CellEnvelope{}, fmt.Errorf("%s", i18n.T(ctx, "dba.cell_bad_rowkey"))
		}
		raw, gerr := c.LIndex(ctx, key, idx).Bytes()
		if gerr == redis.Nil {
			return driver.CellEnvelope{V: nil, K: driver.CellNull}, nil
		}
		if gerr != nil {
			return driver.CellEnvelope{}, gerr
		}
		return redisBytesToFullEnvelope(raw, len(raw)), nil

	case "set":
		memberStr := fmt.Sprint(driver.UnwrapCellValue(req.RowKey["member"]))
		return redisBytesToFullEnvelope([]byte(memberStr), len(memberStr)), nil

	case "zset":
		memberStr := fmt.Sprint(driver.UnwrapCellValue(req.RowKey["member"]))
		if req.Column == "score" {
			sc, zerr := c.ZScore(ctx, key, memberStr).Result()
			if zerr == redis.Nil {
				return driver.CellEnvelope{V: nil, K: driver.CellNull}, nil
			}
			if zerr != nil {
				return driver.CellEnvelope{}, zerr
			}
			return driver.CellEnvelope{
				V: strconv.FormatFloat(sc, 'f', -1, 64),
				K: driver.CellFloat,
				M: map[string]any{"loadedFull": true},
			}, nil
		}
		return redisBytesToFullEnvelope([]byte(memberStr), len(memberStr)), nil

	case "stream":
		idStr := fmt.Sprint(driver.UnwrapCellValue(req.RowKey["id"]))
		msgs, xerr := c.XRangeN(ctx, key, idStr, idStr, 1).Result()
		if xerr != nil {
			return driver.CellEnvelope{}, xerr
		}
		if len(msgs) == 0 {
			return driver.CellEnvelope{}, fmt.Errorf("%s", i18n.T(ctx, "dba.cell_not_found"))
		}
		if req.Column == "id" {
			return redisBytesToFullEnvelope([]byte(msgs[0].ID), len(msgs[0].ID)), nil
		}
		if req.Column == "fields" {
			jb, _ := json.Marshal(msgs[0].Values)
			return redisBytesToFullEnvelope(jb, len(jb)), nil
		}
		if fv, exists := msgs[0].Values[req.Column]; exists {
			raw := []byte(fmt.Sprint(fv))
			return redisBytesToFullEnvelope(raw, len(raw)), nil
		}
		return driver.MissingCellEnvelope(), nil

	case "ReJSON-RL":
		pathStr := "$"
		if rp, hasPath := req.RowKey["path"]; hasPath {
			if ps := strings.TrimSpace(fmt.Sprint(driver.UnwrapCellValue(rp))); ps != "" && ps != "<nil>" {
				pathStr = ps
			}
		}
		txt, jerr := c.Do(ctx, "JSON.GET", key, pathStr).Text()
		if jerr == redis.Nil {
			return driver.CellEnvelope{V: nil, K: driver.CellNull}, nil
		}
		if jerr != nil {
			return driver.CellEnvelope{}, jerr
		}
		raw := []byte(txt)
		return redisBytesToFullEnvelope(raw, len(raw)), nil

	default:
		raw, gerr := c.GetRange(ctx, key, 0, int64(MaxFullCellBytes)-1).Bytes()
		if gerr == redis.Nil {
			return driver.CellEnvelope{V: nil, K: driver.CellNull}, nil
		}
		if gerr != nil {
			return driver.CellEnvelope{}, gerr
		}
		return redisBytesToFullEnvelope(raw, len(raw)), nil
	}
}

func redisBytesToFullEnvelope(raw []byte, total int) driver.CellEnvelope {
	if total < len(raw) {
		total = len(raw)
	}
	capped := total > MaxFullCellBytes
	slice := raw
	if len(slice) > MaxFullCellBytes {
		slice = slice[:MaxFullCellBytes]
		capped = true
	}
	meta := map[string]any{
		"len":        total,
		"capped":     capped,
		"loadedFull": true,
	}
	if !utf8.Valid(slice) {
		return driver.CellEnvelope{
			V: "0x" + hex.EncodeToString(slice),
			K: driver.CellBinary,
			M: meta,
		}
	}
	trimmed := bytes.TrimSpace(slice)
	if len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') && json.Valid(trimmed) {
		return driver.CellEnvelope{
			V: string(slice),
			K: driver.CellJSON,
			M: meta,
		}
	}
	return driver.CellEnvelope{
		V: string(slice),
		K: driver.CellString,
		M: meta,
	}
}
