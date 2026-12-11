package dba

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/i18n"
)

var mysqlAutoIncRe = regexp.MustCompile(`(?i)\s+AUTO_INCREMENT=\d+`)

// InspectorIndexStat enriches an index entry with usage counts, validity, redundancy, and copyable maintenance DDL.
type InspectorIndexStat struct {
	Name           string   `json:"name"`
	Columns        []string `json:"columns"`
	Unique         bool     `json:"unique"`
	Primary        bool     `json:"primary,omitempty"`
	IndexType      string   `json:"indexType,omitempty"`
	Visible        bool     `json:"visible"`
	Valid          bool     `json:"valid"`
	SizeBytes      *int64   `json:"sizeBytes,omitempty"`
	ScanCount      *int64   `json:"scanCount,omitempty"`
	Unused         bool     `json:"unused,omitempty"`
	RedundantOf    string   `json:"redundantOf,omitempty"`
	PartialWhere   string   `json:"partialWhere,omitempty"`
	Definition     string   `json:"definition,omitempty"`
	DropHintSQL    string   `json:"dropHintSql,omitempty"`
	RebuildHintSQL string   `json:"rebuildHintSql,omitempty"`
}

// InspectorPartitionNode models a single MySQL or PostgreSQL partition definition & size.
type InspectorPartitionNode struct {
	Name       string `json:"name"`
	Parent     string `json:"parent,omitempty"`
	Strategy   string `json:"strategy,omitempty"`
	Expression string `json:"expression,omitempty"`
	Bound      string `json:"bound,omitempty"`
	Rows       int64  `json:"rows"`
	DataBytes  int64  `json:"dataBytes"`
	IndexBytes int64  `json:"indexBytes"`
	IsMaxValue bool   `json:"isMaxValue,omitempty"`
}

// CheckConstraintItem describes a CHECK constraint on a table.
type CheckConstraintItem struct {
	Name       string `json:"name"`
	Expression string `json:"expression"`
}

// RLSPolicyItem describes a PostgreSQL Row-Level Security policy on a table.
type RLSPolicyItem struct {
	Name       string   `json:"name"`
	Command    string   `json:"command"`
	Permissive bool     `json:"permissive"`
	Roles      []string `json:"roles"`
	UsingExpr  string   `json:"usingExpr,omitempty"`
	CheckExpr  string   `json:"checkExpr,omitempty"`
}

// enrichObjectDetail populates engine-specific inspector tabs (index stats, partitions, constraints, RLS, storage).
func enrichObjectDetail(ctx context.Context, drv driver.DBDriver, schema, table string, out *ObjectDetail) {
	if out.StorageSummary == nil {
		out.StorageSummary = map[string]string{}
	}
	switch drv.Dialect() {
	case driver.DialectMySQL, driver.DialectMariaDB:
		enrichMySQLObject(ctx, drv.RawDB(), schema, table, out)
	case driver.DialectPostgres:
		enrichPostgresObject(ctx, drv.RawDB(), schema, table, out)
	case driver.DialectSQLite:
		enrichSQLiteObject(drv.RawDB(), out)
	case driver.DialectMongoDB:
		enrichMongoObject(ctx, drv, schema, table, out)
	case driver.DialectRedis:
		enrichRedisObject(ctx, drv, schema, table, out)
	}
	detectRedundantIndexes(out.IndexStats)
}

func enrichSQLiteObject(db *sql.DB, out *ObjectDetail) {
	out.StorageSummary["strict"] = fmt.Sprintf("%t", out.Strict)
	out.StorageSummary["withoutRowId"] = fmt.Sprintf("%t", out.WithoutRowID)
	if out.VirtualModule != "" {
		out.StorageSummary["virtualModule"] = out.VirtualModule
	}
	for _, ix := range out.Indexes {
		isPK := strings.EqualFold(ix.Name, "PRIMARY") || ix.Origin == "pk"
		out.IndexStats = append(out.IndexStats, InspectorIndexStat{
			Name:         ix.Name,
			Columns:      ix.Columns,
			Unique:       ix.Unique,
			Primary:      isPK,
			IndexType:    "B-TREE",
			Visible:      true,
			Valid:        true,
			PartialWhere: ix.PartialWhere,
			Definition:   ix.SQL,
			DropHintSQL:  sqliteDropIndexSQL(out.Schema, ix.Name, isPK),
		})
	}
	_ = db
}

func sqliteDropIndexSQL(schema, name string, isPK bool) string {
	if isPK || strings.HasPrefix(name, "sqlite_autoindex_") {
		return ""
	}
	if schema != "" && schema != "main" {
		return fmt.Sprintf(`DROP INDEX IF EXISTS "%s"."%s";`, strings.ReplaceAll(schema, `"`, `""`), strings.ReplaceAll(name, `"`, `""`))
	}
	return fmt.Sprintf(`DROP INDEX IF EXISTS "%s";`, strings.ReplaceAll(name, `"`, `""`))
}

func showCreateMySQL(ctx context.Context, db *sql.DB, schema, table string) (string, bool, error) {
	qObj := "`" + strings.ReplaceAll(table, "`", "``") + "`"
	if schema != "" {
		qObj = "`" + strings.ReplaceAll(schema, "`", "``") + "`." + qObj
	}
	rows, err := db.QueryContext(ctx, "SHOW CREATE TABLE "+qObj)
	if err != nil {
		low := strings.ToLower(err.Error())
		if strings.Contains(low, "doesn't exist") || strings.Contains(low, "1146") || strings.Contains(low, "unknown table") {
			return "", false, nil
		}
		return "", false, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return "", false, err
	}
	if !rows.Next() {
		if rerr := rows.Err(); rerr != nil {
			return "", false, rerr
		}
		return "", false, nil
	}
	vals := make([]sql.RawBytes, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	if err := rows.Scan(ptrs...); err != nil {
		return "", false, err
	}
	if len(vals) < 2 {
		return "", true, fmt.Errorf("unexpected SHOW CREATE TABLE column count: %d", len(vals))
	}
	return string(vals[1]), true, nil
}

func hashMySQLCreateSQL(createSQL string) string {
	norm := strings.ReplaceAll(createSQL, "\r\n", "\n")
	norm = mysqlAutoIncRe.ReplaceAllString(norm, "")
	norm = strings.TrimSpace(norm)
	if norm == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(norm))
	return fmt.Sprintf("%x", sum[:16])
}

// ComputeObjectFingerprint computes a fast, lightweight structural fingerprint for a table or view.
func ComputeObjectFingerprint(ctx context.Context, drv driver.DBDriver, schema, table string) (string, bool, error) {
	db := drv.RawDB()
	switch drv.Dialect() {
	case driver.DialectMySQL, driver.DialectMariaDB:
		createSQL, exists, err := showCreateMySQL(ctx, db, schema, table)
		if err != nil || !exists {
			return "", exists, err
		}
		return hashMySQLCreateSQL(createSQL), true, nil
	case driver.DialectPostgres:
		return computePGObjectFingerprint(ctx, db, schema, table)
	case driver.DialectSQLite:
		return computeSQLiteObjectFingerprint(ctx, db, schema, table)
	case driver.DialectMongoDB:
		if md, ok := drv.(*driver.MongoDriver); ok {
			return computeMongoObjectFingerprint(ctx, md, schema, table)
		}
		return "", false, nil
	case driver.DialectRedis:
		if rd, ok := drv.(*driver.RedisDriver); ok {
			return computeRedisObjectFingerprint(ctx, rd, table)
		}
		return "", false, nil
	default:
		det, err := drv.DescribeTable(ctx, schema, table)
		if err != nil {
			return "", false, err
		}
		var b strings.Builder
		for _, c := range det.Columns {
			fmt.Fprintf(&b, "c:%s:%s:%t:%s\n", c.Name, c.Type, c.Nullable, c.DefaultVal)
		}
		for _, ix := range det.Indexes {
			fmt.Fprintf(&b, "i:%s:%t:%s\n", ix.Name, ix.Unique, strings.Join(ix.Columns, ","))
		}
		sum := sha256.Sum256([]byte(b.String()))
		return fmt.Sprintf("%x", sum[:16]), true, nil
	}
}

func computePGObjectFingerprint(ctx context.Context, db *sql.DB, schema, table string) (string, bool, error) {
	if schema == "" {
		schema = "public"
	}
	var relKind, relOpts, cols, cons, idxs, trigs, partKey, viewDef string
	var rlsEnabled, rlsForced bool
	err := db.QueryRowContext(ctx, `
		WITH target AS (
			SELECT
				c.oid,
				c.relkind::text AS relkind,
				c.relrowsecurity,
				c.relforcerowsecurity,
				COALESCE(array_to_string(c.reloptions, ','), '') AS reloptions
			FROM pg_catalog.pg_class c
			JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = $1 AND c.relname = $2
		)
		SELECT
			t.relkind,
			t.relrowsecurity,
			t.relforcerowsecurity,
			t.reloptions,
			COALESCE((
				SELECT string_agg(
					a.attnum::text || ':' || a.attname || ':' || pg_catalog.format_type(a.atttypid, a.atttypmod) || ':' || a.attnotnull::text || ':' || COALESCE(pg_catalog.pg_get_expr(ad.adbin, ad.adrelid), ''),
					'|' ORDER BY a.attnum
				)
				FROM pg_catalog.pg_attribute a
				LEFT JOIN pg_catalog.pg_attrdef ad ON ad.adrelid = a.attrelid AND ad.adnum = a.attnum
				WHERE a.attrelid = t.oid AND a.attnum > 0 AND NOT a.attisdropped
			), ''),
			COALESCE((
				SELECT string_agg(conname || ':' || contype::text || ':' || pg_catalog.pg_get_constraintdef(oid, true), '|' ORDER BY contype, conname)
				FROM pg_catalog.pg_constraint
				WHERE conrelid = t.oid
			), ''),
			COALESCE((
				SELECT string_agg(ic.relname || ':' || ix.indisvalid::text || ':' || pg_catalog.pg_get_indexdef(ix.indexrelid), '|' ORDER BY ic.relname)
				FROM pg_catalog.pg_index ix
				JOIN pg_catalog.pg_class ic ON ic.oid = ix.indexrelid
				WHERE ix.indrelid = t.oid
			), ''),
			COALESCE((
				SELECT string_agg(tgname || ':' || pg_catalog.pg_get_triggerdef(oid, true), '|' ORDER BY tgname)
				FROM pg_catalog.pg_trigger
				WHERE tgrelid = t.oid AND NOT tgisinternal
			), ''),
			CASE WHEN t.relkind = 'p' THEN COALESCE(pg_catalog.pg_get_partkeydef(t.oid), '') ELSE '' END,
			CASE WHEN t.relkind IN ('v', 'm') THEN COALESCE(pg_catalog.pg_get_viewdef(t.oid, true), '') ELSE '' END
		FROM target t
	`, schema, table).Scan(&relKind, &rlsEnabled, &rlsForced, &relOpts, &cols, &cons, &idxs, &trigs, &partKey, &viewDef)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	canonical := fmt.Sprintf("rk=%s\nrls=%t:%t\nopt=%s\ncols=%s\ncons=%s\nidxs=%s\ntrigs=%s\npk=%s\nvd=%s",
		relKind, rlsEnabled, rlsForced, relOpts, cols, cons, idxs, trigs, partKey, viewDef)
	sum := sha256.Sum256([]byte(canonical))
	return fmt.Sprintf("%x", sum[:16]), true, nil
}

func computeSQLiteObjectFingerprint(ctx context.Context, db *sql.DB, schema, table string) (string, bool, error) {
	if schema == "" {
		schema = "main"
	}
	qSchema := quoteSQLiteIdent(schema)
	rows, err := db.QueryContext(ctx,
		fmt.Sprintf(`
			SELECT type, name, COALESCE(sql, '')
			FROM %s.sqlite_schema
			WHERE (name = ? AND type IN ('table', 'view'))
			   OR (tbl_name = ? AND type IN ('index', 'trigger'))
			ORDER BY type ASC, name ASC
		`, qSchema),
		table, table,
	)
	if err != nil {
		return "", false, err
	}
	defer rows.Close()

	var b strings.Builder
	count := 0
	for rows.Next() {
		var typ, name, def string
		if err := rows.Scan(&typ, &name, &def); err != nil {
			return "", false, err
		}
		count++
		fmt.Fprintf(&b, "%s:%s:%s\n", typ, name, strings.TrimSpace(def))
	}
	if err := rows.Err(); err != nil {
		return "", false, err
	}
	if count == 0 {
		return "", false, nil
	}
	sum := sha256.Sum256([]byte(b.String()))
	return fmt.Sprintf("%x", sum[:16]), true, nil
}

func enrichMySQLObject(ctx context.Context, db *sql.DB, schema, table string, out *ObjectDetail) {
	qTbl := fmt.Sprintf("`%s`.`%s`", strings.ReplaceAll(schema, "`", "``"), strings.ReplaceAll(table, "`", "``"))
	isPartitioned := strings.Contains(strings.ToUpper(out.CreateSQL), "PARTITION BY")

	var (
		eng, rowFmt, coll                          sql.NullString
		dataLen, idxLen, dataFree, autoInc, tblRow sql.NullInt64
		rowVersions                                sql.NullInt64

		scanCounts    = map[string]int64{}
		perfSchemaOK  = false
		visibleMap    = map[string]bool{}
		idxTypeMap    = map[string]string{}
		fkBacked      = map[string]bool{}
		foreignKeys   []driver.ForeignKeyMeta
		checkCons     []CheckConstraintItem
		triggers      []driver.TriggerMeta
		partNodes     []InspectorPartitionNode
		partCount     int
	)

	var wg sync.WaitGroup

	// 1. Storage metadata from information_schema.TABLES
	wg.Add(1)
	go func() {
		defer wg.Done()
		subCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		_ = db.QueryRowContext(subCtx, `
			SELECT ENGINE, ROW_FORMAT, TABLE_COLLATION, DATA_LENGTH, INDEX_LENGTH, DATA_FREE, AUTO_INCREMENT, TABLE_ROWS
			FROM information_schema.TABLES
			WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?
		`, schema, table).Scan(&eng, &rowFmt, &coll, &dataLen, &idxLen, &dataFree, &autoInc, &tblRow)
	}()

	// 2. InnoDB instant row versions (MySQL 8.0+)
	wg.Add(1)
	go func() {
		defer wg.Done()
		subCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		_ = db.QueryRowContext(subCtx, `SELECT TOTAL_ROW_VERSIONS FROM information_schema.INNODB_TABLES WHERE NAME = ?`, schema+"/"+table).Scan(&rowVersions)
	}()

	// 3. performance_schema index usage stats
	wg.Add(1)
	go func() {
		defer wg.Done()
		subCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		if pRows, perr := db.QueryContext(subCtx, `
			SELECT INDEX_NAME, COALESCE(COUNT_STAR, 0)
			FROM performance_schema.table_io_waits_summary_by_index_usage
			WHERE OBJECT_SCHEMA = ? AND OBJECT_NAME = ? AND INDEX_NAME IS NOT NULL
		`, schema, table); perr == nil {
			defer pRows.Close()
			perfSchemaOK = true
			for pRows.Next() {
				var idxName string
				var cnt int64
				if pRows.Scan(&idxName, &cnt) == nil {
					scanCounts[idxName] = cnt
				}
			}
		}
	}()

	// 4. STATISTICS visibility & index type
	wg.Add(1)
	go func() {
		defer wg.Done()
		subCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		if sRows, serr := db.QueryContext(subCtx, `
			SELECT INDEX_NAME, COALESCE(INDEX_TYPE, 'BTREE'), COALESCE(IS_VISIBLE, 'YES')
			FROM information_schema.STATISTICS
			WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?
		`, schema, table); serr == nil {
			defer sRows.Close()
			for sRows.Next() {
				var n, it, vis string
				if sRows.Scan(&n, &it, &vis) == nil {
					idxTypeMap[n] = it
					visibleMap[n] = !strings.EqualFold(vis, "NO")
				}
			}
		}
	}()

	// 5. Foreign keys
	wg.Add(1)
	go func() {
		defer wg.Done()
		subCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		if fkRows, ferr := db.QueryContext(subCtx, `
			SELECT
				k.CONSTRAINT_NAME,
				k.COLUMN_NAME,
				k.REFERENCED_TABLE_NAME,
				k.REFERENCED_COLUMN_NAME,
				COALESCE(r.UPDATE_RULE, 'RESTRICT'),
				COALESCE(r.DELETE_RULE, 'RESTRICT')
			FROM information_schema.KEY_COLUMN_USAGE k
			JOIN information_schema.REFERENTIAL_CONSTRAINTS r
			  ON r.CONSTRAINT_SCHEMA = k.CONSTRAINT_SCHEMA AND r.CONSTRAINT_NAME = k.CONSTRAINT_NAME
			WHERE k.TABLE_SCHEMA = ? AND k.TABLE_NAME = ? AND k.REFERENCED_TABLE_NAME IS NOT NULL
			ORDER BY k.CONSTRAINT_NAME ASC, k.ORDINAL_POSITION ASC
		`, schema, table); ferr == nil {
			defer fkRows.Close()
			fkMap := map[string]*driver.ForeignKeyMeta{}
			var fkOrder []string
			for fkRows.Next() {
				var cname, col, rt, rc, upd, del string
				if fkRows.Scan(&cname, &col, &rt, &rc, &upd, &del) != nil {
					continue
				}
				fkBacked[col] = true
				item, ok := fkMap[cname]
				if !ok {
					item = &driver.ForeignKeyMeta{ID: len(fkOrder) + 1, RefTable: rt, OnUpdate: upd, OnDelete: del}
					fkMap[cname] = item
					fkOrder = append(fkOrder, cname)
				}
				item.Columns = append(item.Columns, col)
				item.RefColumns = append(item.RefColumns, rc)
			}
			foreignKeys = make([]driver.ForeignKeyMeta, 0, len(fkOrder))
			for _, k := range fkOrder {
				foreignKeys = append(foreignKeys, *fkMap[k])
			}
		}
	}()

	// 6. CHECK_CONSTRAINTS (MySQL 8.0.16+)
	wg.Add(1)
	go func() {
		defer wg.Done()
		subCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		if ckRows, cerr := db.QueryContext(subCtx, `
			SELECT tc.CONSTRAINT_NAME, cc.CHECK_CLAUSE
			FROM information_schema.TABLE_CONSTRAINTS tc
			JOIN information_schema.CHECK_CONSTRAINTS cc
			  ON cc.CONSTRAINT_SCHEMA = tc.CONSTRAINT_SCHEMA AND cc.CONSTRAINT_NAME = tc.CONSTRAINT_NAME
			WHERE tc.TABLE_SCHEMA = ? AND tc.TABLE_NAME = ? AND tc.CONSTRAINT_TYPE = 'CHECK'
			ORDER BY tc.CONSTRAINT_NAME ASC
		`, schema, table); cerr == nil {
			defer ckRows.Close()
			for ckRows.Next() {
				var n, cl string
				if ckRows.Scan(&n, &cl) == nil {
					checkCons = append(checkCons, CheckConstraintItem{Name: n, Expression: cl})
				}
			}
		}
	}()

	// 7. Triggers
	wg.Add(1)
	go func() {
		defer wg.Done()
		subCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		if tRows, terr := db.QueryContext(subCtx, `
			SELECT TRIGGER_NAME, EVENT_OBJECT_TABLE, ACTION_TIMING, EVENT_MANIPULATION, ACTION_STATEMENT
			FROM information_schema.TRIGGERS
			WHERE EVENT_OBJECT_SCHEMA = ? AND EVENT_OBJECT_TABLE = ?
			ORDER BY TRIGGER_NAME ASC
		`, schema, table); terr == nil {
			defer tRows.Close()
			for tRows.Next() {
				var tr driver.TriggerMeta
				if tRows.Scan(&tr.Name, &tr.Table, &tr.Timing, &tr.Event, &tr.SQL) == nil {
					triggers = append(triggers, tr)
				}
			}
		}
	}()

	// 8. Partitions (skip completely for non-partitioned tables!)
	if isPartitioned {
		wg.Add(1)
		go func() {
			defer wg.Done()
			subCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
			defer cancel()
			if pts, perr := listMySQLPartitions(subCtx, db, schema, table); perr == nil && len(pts) > 0 {
				partCount = len(pts[0].Partitions)
				for _, p := range pts[0].Partitions {
					partNodes = append(partNodes, InspectorPartitionNode{
						Name:       p.Name,
						Strategy:   pts[0].Method,
						Expression: pts[0].Expression,
						Bound:      p.Description,
						Rows:       p.TableRows,
						DataBytes:  p.DataBytes,
						IndexBytes: p.IndexBytes,
						IsMaxValue: p.IsMaxValue,
					})
				}
			}
		}()
	}

	wg.Wait()

	if eng.Valid {
		out.StorageSummary["engine"] = eng.String
	}
	if rowFmt.Valid {
		out.StorageSummary["rowFormat"] = rowFmt.String
	}
	if coll.Valid {
		out.StorageSummary["collation"] = coll.String
	}
	out.StorageSummary["dataBytes"] = fmt.Sprintf("%d", dataLen.Int64)
	out.StorageSummary["indexBytes"] = fmt.Sprintf("%d", idxLen.Int64)
	out.StorageSummary["freeBytes"] = fmt.Sprintf("%d", dataFree.Int64)
	if autoInc.Valid {
		out.StorageSummary["autoIncrement"] = fmt.Sprintf("%d", autoInc.Int64)
	}
	if out.EstimatedRow == 0 && tblRow.Valid {
		out.EstimatedRow = tblRow.Int64
	}
	if rowVersions.Valid {
		out.StorageSummary["totalRowVersions"] = fmt.Sprintf("%d/64", rowVersions.Int64)
	}

	if perfSchemaOK {
		out.IndexCaveats = append(out.IndexCaveats, i18n.T(ctx, "dba.insp_mysql_perf_caveat"))
	} else {
		out.IndexCaveats = append(out.IndexCaveats, i18n.T(ctx, "dba.insp_mysql_noperf_caveat"))
	}

	if len(foreignKeys) > 0 {
		out.ForeignKeys = foreignKeys
	}
	if len(checkCons) > 0 {
		out.CheckConstraints = checkCons
	}
	if len(triggers) > 0 {
		out.Triggers = triggers
	}
	if partCount > 0 {
		out.PartitionCnt = partCount
		out.Partitions = partNodes
	}

	for _, ix := range out.Indexes {
		isPK := ix.Name == "PRIMARY"
		vis := true
		if v, ok := visibleMap[ix.Name]; ok {
			vis = v
		}
		it := idxTypeMap[ix.Name]
		if it == "" {
			it = "BTREE"
		}
		var scPtr *int64
		unused := false
		if c, ok := scanCounts[ix.Name]; ok {
			v := c
			scPtr = &v
			if c == 0 && !isPK && !ix.Unique && !(len(ix.Columns) > 0 && fkBacked[ix.Columns[0]]) {
				unused = true
			}
		}
		dropSQL := ""
		if !isPK {
			dropSQL = fmt.Sprintf("ALTER TABLE %s DROP INDEX `%s`, ALGORITHM=INPLACE, LOCK=NONE;", qTbl, strings.ReplaceAll(ix.Name, "`", "``"))
		}
		out.IndexStats = append(out.IndexStats, InspectorIndexStat{
			Name:        ix.Name,
			Columns:     ix.Columns,
			Unique:      ix.Unique,
			Primary:     isPK,
			IndexType:   it,
			Visible:     vis,
			Valid:       true,
			ScanCount:   scPtr,
			Unused:      unused,
			DropHintSQL: dropSQL,
		})
	}
}

type pgConstraintDDLRow struct {
	name    string
	ctype   string
	def     string
	refTbl  string
}

type pgIndexDDLRow struct {
	oid            int64
	def            string
	nonConstraint  bool
	stat           InspectorIndexStat
}

func enrichPostgresObject(ctx context.Context, db *sql.DB, schema, table string, out *ObjectDetail) {
	if schema == "" {
		schema = "public"
	}
	var oid int64
	var relKind, relPersist string
	var rlsEnabled, rlsForced bool
	var relOpts sql.NullString
	var heapBytes, toastBytes, idxBytes int64
	err := db.QueryRowContext(ctx, `
		SELECT
			c.oid,
			c.relkind::text,
			c.relpersistence::text,
			c.relrowsecurity,
			c.relforcerowsecurity,
			array_to_string(c.reloptions, ', '),
			pg_catalog.pg_relation_size(c.oid),
			CASE WHEN c.reltoastrelid <> 0 THEN pg_catalog.pg_relation_size(c.reltoastrelid) ELSE 0 END,
			pg_catalog.pg_indexes_size(c.oid)
		FROM pg_catalog.pg_class c
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1 AND c.relname = $2
	`, schema, table).Scan(&oid, &relKind, &relPersist, &rlsEnabled, &rlsForced, &relOpts, &heapBytes, &toastBytes, &idxBytes)
	if err != nil {
		if out.CreateSQL == "" {
			out.CreateSQL = synthesizePGDDL(&out.TableDetail)
			if out.DDL == "" {
				out.DDL = out.CreateSQL
			}
		}
		return
	}

	out.Kind = mapPGRelKind(relKind)
	out.RLSEnabled = rlsEnabled
	out.RLSForced = rlsForced
	out.StorageSummary["relkind"] = relKind
	out.StorageSummary["persistence"] = relPersist
	out.StorageSummary["dataBytes"] = fmt.Sprintf("%d", heapBytes)
	out.StorageSummary["toastBytes"] = fmt.Sprintf("%d", toastBytes)
	out.StorageSummary["indexBytes"] = fmt.Sprintf("%d", idxBytes)
	if relOpts.Valid && relOpts.String != "" {
		out.StorageSummary["reloptions"] = relOpts.String
	}

	colByName := map[string][]string{}
	for _, ix := range out.Indexes {
		colByName[ix.Name] = ix.Columns
	}
	qSchema := quotePGIdent(schema)
	qTbl := quotePGIdent(table)

	var (
		statsReset   sql.NullTime
		conRowsAll   []pgConstraintDDLRow
		triggers     []driver.TriggerMeta
		rlsPolicies  []RLSPolicyItem
		idxRowsAll   []pgIndexDDLRow
		strat        string
		partExpr     string
		partitions   []InspectorPartitionNode
		step2Parts   []string
		step3Parts   []string
		viewDef      string
		fingerprint  string
	)

	var wg sync.WaitGroup

	// 1. Stats reset age caveat
	wg.Add(1)
	go func() {
		defer wg.Done()
		subCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		_ = db.QueryRowContext(subCtx, `SELECT stats_reset FROM pg_catalog.pg_stat_database WHERE datname = current_database()`).Scan(&statsReset)
	}()

	// 2. Constraints (FK, CHECK, PK, UNIQUE)
	wg.Add(1)
	go func() {
		defer wg.Done()
		if cRows, cerr := db.QueryContext(ctx, `
			SELECT
				conname,
				contype::text,
				pg_catalog.pg_get_constraintdef(oid, true),
				COALESCE((SELECT c.relname FROM pg_catalog.pg_class c WHERE c.oid = confrelid), '')
			FROM pg_catalog.pg_constraint
			WHERE conrelid = $1
			ORDER BY contype ASC, conname ASC
		`, oid); cerr == nil {
			defer cRows.Close()
			for cRows.Next() {
				var row pgConstraintDDLRow
				if cRows.Scan(&row.name, &row.ctype, &row.def, &row.refTbl) == nil {
					conRowsAll = append(conRowsAll, row)
				}
			}
		}
	}()

	// 3. Triggers
	wg.Add(1)
	go func() {
		defer wg.Done()
		if tRows, terr := db.QueryContext(ctx, `
			SELECT tgname, pg_catalog.pg_get_triggerdef(oid, true)
			FROM pg_catalog.pg_trigger
			WHERE tgrelid = $1 AND NOT tgisinternal
			ORDER BY tgname ASC
		`, oid); terr == nil {
			defer tRows.Close()
			for tRows.Next() {
				var tr driver.TriggerMeta
				tr.Table = table
				if tRows.Scan(&tr.Name, &tr.SQL) == nil {
					triggers = append(triggers, tr)
				}
			}
		}
	}()

	// 4. RLS Policies
	wg.Add(1)
	go func() {
		defer wg.Done()
		if rRows, rerr := db.QueryContext(ctx, `
			SELECT
				policyname,
				cmd,
				permissive = 'PERMISSIVE',
				array_to_string(roles, ','),
				COALESCE(qual, ''),
				COALESCE(with_check, '')
			FROM pg_catalog.pg_policies
			WHERE schemaname = $1 AND tablename = $2
			ORDER BY policyname ASC
		`, schema, table); rerr == nil {
			defer rRows.Close()
			for rRows.Next() {
				var p RLSPolicyItem
				var rolesRaw string
				if rRows.Scan(&p.Name, &p.Command, &p.Permissive, &rolesRaw, &p.UsingExpr, &p.CheckExpr) == nil {
					if rolesRaw != "" {
						p.Roles = strings.Split(rolesRaw, ",")
					}
					rlsPolicies = append(rlsPolicies, p)
				}
			}
		}
	}()

	// 5. Rich Index Stats + non-constraint flag for DDL synthesis
	wg.Add(1)
	go func() {
		defer wg.Done()
		if iRows, ierr := db.QueryContext(ctx, `
			SELECT
				ix.indexrelid,
				ic.relname,
				ix.indisprimary,
				ix.indisunique,
				ix.indisvalid,
				COALESCE(am.amname, 'btree'),
				COALESCE(pg_catalog.pg_get_expr(ix.indpred, ix.indrelid), ''),
				pg_catalog.pg_get_indexdef(ix.indexrelid),
				pg_catalog.pg_relation_size(ic.oid),
				COALESCE(st.idx_scan, 0),
				NOT EXISTS (SELECT 1 FROM pg_catalog.pg_constraint con WHERE con.conindid = ix.indexrelid)
			FROM pg_catalog.pg_index ix
			JOIN pg_catalog.pg_class ic ON ic.oid = ix.indexrelid
			LEFT JOIN pg_catalog.pg_am am ON am.oid = ic.relam
			LEFT JOIN pg_catalog.pg_stat_user_indexes st ON st.indexrelid = ix.indexrelid
			WHERE ix.indrelid = $1
			ORDER BY ix.indisprimary DESC, ic.relname ASC
		`, oid); ierr == nil {
			defer iRows.Close()
			for iRows.Next() {
				var idxOID, szBytes, scans int64
				var name, amName, partial, def string
				var isPK, isUniq, isValid, nonCon bool
				if iRows.Scan(&idxOID, &name, &isPK, &isUniq, &isValid, &amName, &partial, &def, &szBytes, &scans, &nonCon) != nil {
					continue
				}
				szCopy := szBytes
				scCopy := scans
				qIdx := qSchema + "." + quotePGIdent(name)
				unused := scans == 0 && !isPK && !isUniq
				idxRowsAll = append(idxRowsAll, pgIndexDDLRow{
					oid:           idxOID,
					def:           def,
					nonConstraint: nonCon,
					stat: InspectorIndexStat{
						Name:           name,
						Columns:        colByName[name],
						Unique:         isUniq,
						Primary:        isPK,
						IndexType:      strings.ToUpper(amName),
						Visible:        true,
						Valid:          isValid,
						SizeBytes:      &szCopy,
						ScanCount:      &scCopy,
						Unused:         unused,
						PartialWhere:   partial,
						Definition:     def,
						DropHintSQL:    fmt.Sprintf("DROP INDEX CONCURRENTLY IF EXISTS %s;", qIdx),
						RebuildHintSQL: fmt.Sprintf("REINDEX INDEX CONCURRENTLY %s;", qIdx),
					},
				})
			}
		}
	}()

	// 6. Partitions if partitioned parent table
	if relKind == "p" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = db.QueryRowContext(ctx, `
				SELECT pt.partstrat::text, pg_catalog.pg_get_partkeydef($1)
				FROM pg_catalog.pg_partitioned_table pt WHERE pt.partrelid = $1
			`, oid).Scan(&strat, &partExpr)

			if pRows, perr := db.QueryContext(ctx, `
				SELECT
					n.nspname || '.' || c.relname AS child_name,
					COALESCE(pg_catalog.pg_get_expr(c.relpartbound, c.oid), ''),
					GREATEST(c.reltuples, 0)::bigint,
					pg_catalog.pg_relation_size(c.oid),
					pg_catalog.pg_indexes_size(c.oid)
				FROM pg_catalog.pg_inherits i
				JOIN pg_catalog.pg_class c ON c.oid = i.inhrelid
				JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
				WHERE i.inhparent = $1
				ORDER BY c.relname ASC
				LIMIT 200
			`, oid); perr == nil {
				defer pRows.Close()
				for pRows.Next() {
					var cName, bound string
					var rowsEst, hBytes, iBytes int64
					if pRows.Scan(&cName, &bound, &rowsEst, &hBytes, &iBytes) == nil {
						partitions = append(partitions, InspectorPartitionNode{
							Name:       cName,
							Parent:     schema + "." + table,
							Strategy:   strat,
							Expression: partExpr,
							Bound:      bound,
							Rows:       rowsEst,
							DataBytes:  hBytes,
							IndexBytes: iBytes,
						})
						if len(step2Parts) < 20 {
							parts := strings.SplitN(cName, ".", 2)
							shortChild := parts[len(parts)-1]
							childIdxName := fmt.Sprintf("%s_idx_new", shortChild)
							step2Parts = append(step2Parts, fmt.Sprintf("CREATE INDEX CONCURRENTLY %s ON %s (/* col */);", quotePGIdent(childIdxName), quotePGQualified(cName)))
							step3Parts = append(step3Parts, fmt.Sprintf("ALTER INDEX %s.idx_%s_new ATTACH PARTITION %s.%s;", qSchema, table, quotePGIdent(parts[0]), quotePGIdent(childIdxName)))
						}
					}
				}
			}
		}()
	}

	// 7. View definition if view or materialized view
	if relKind == "v" || relKind == "m" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = db.QueryRowContext(ctx, "SELECT pg_catalog.pg_get_viewdef($1, true)", oid).Scan(&viewDef)
		}()
	}

	// 8. Structural fingerprint
	wg.Add(1)
	go func() {
		defer wg.Done()
		if fp, exists, fperr := computePGObjectFingerprint(ctx, db, schema, table); fperr == nil && exists {
			fingerprint = fp
		}
	}()

	wg.Wait()

	if statsReset.Valid {
		days := int(time.Since(statsReset.Time).Hours() / 24)
		out.IndexCaveats = append(out.IndexCaveats, i18n.T(ctx, "dba.insp_pg_stats_reset", statsReset.Time.Format("2006-01-02"), days))
	}
	out.IndexCaveats = append(out.IndexCaveats, i18n.T(ctx, "dba.insp_pg_replica_caveat"))

	fkIdx := 0
	for _, row := range conRowsAll {
		switch row.ctype {
		case "c":
			out.CheckConstraints = append(out.CheckConstraints, CheckConstraintItem{Name: row.name, Expression: row.def})
		case "f":
			fkIdx++
			out.ForeignKeys = append(out.ForeignKeys, driver.ForeignKeyMeta{
				ID:         fkIdx,
				Columns:    []string{row.name},
				RefTable:   row.refTbl,
				RefColumns: []string{row.def},
			})
		}
	}
	if len(triggers) > 0 {
		out.Triggers = triggers
	}
	if len(rlsPolicies) > 0 {
		out.RLSPolicies = rlsPolicies
	}
	for _, ix := range idxRowsAll {
		out.IndexStats = append(out.IndexStats, ix.stat)
	}
	if relKind == "p" {
		for i := range partitions {
			partitions[i].Strategy = strat
			partitions[i].Expression = partExpr
		}
		out.Partitions = partitions
		out.PartitionCnt = len(partitions)
		if out.PartitionCnt > 0 {
			out.PartitionIndexHelperSQL = i18n.T(
				ctx,
				"dba.insp_pg_part_idx_sql",
				table, qSchema, qTbl,
				strings.Join(step2Parts, "\n"),
				strings.Join(step3Parts, "\n"),
			)
		}
	}

	out.SchemaFingerprint = fingerprint
	out.CreateSQL = buildPGDDLFromFetched(qSchema, qTbl, relKind, viewDef, partExpr, &out.TableDetail, conRowsAll, idxRowsAll, triggers)
	if out.DDL == "" {
		out.DDL = out.CreateSQL
	}
}

func buildPGDDLFromFetched(
	qSchema, qTbl, relKind, viewDef, partExpr string,
	det *driver.TableDetail,
	conRows []pgConstraintDDLRow,
	idxRows []pgIndexDDLRow,
	triggers []driver.TriggerMeta,
) string {
	if relKind == "v" && strings.TrimSpace(viewDef) != "" {
		return fmt.Sprintf("CREATE OR REPLACE VIEW %s.%s AS\n%s;", qSchema, qTbl, strings.TrimRight(strings.TrimSpace(viewDef), ";"))
	}
	if relKind == "m" && strings.TrimSpace(viewDef) != "" {
		return fmt.Sprintf("CREATE MATERIALIZED VIEW %s.%s AS\n%s;", qSchema, qTbl, strings.TrimRight(strings.TrimSpace(viewDef), ";"))
	}

	var b strings.Builder
	fmt.Fprintf(&b, "CREATE TABLE %s.%s (\n", qSchema, qTbl)
	var tableLines []string
	for _, c := range det.Columns {
		line := fmt.Sprintf("  %s %s", quotePGIdent(c.Name), c.Type)
		if !c.Nullable {
			line += " NOT NULL"
		}
		if c.DefaultVal != "" {
			line += " DEFAULT " + c.DefaultVal
		}
		tableLines = append(tableLines, line)
	}

	conPriority := func(t string) int {
		switch t {
		case "p":
			return 0
		case "u":
			return 1
		case "c":
			return 2
		default:
			return 3
		}
	}
	ddlCons := make([]pgConstraintDDLRow, 0, len(conRows))
	for _, r := range conRows {
		if r.ctype == "p" || r.ctype == "u" || r.ctype == "f" || r.ctype == "c" {
			ddlCons = append(ddlCons, r)
		}
	}
	sort.Slice(ddlCons, func(i, j int) bool {
		pi, pj := conPriority(ddlCons[i].ctype), conPriority(ddlCons[j].ctype)
		if pi != pj {
			return pi < pj
		}
		return ddlCons[i].name < ddlCons[j].name
	})
	for _, r := range ddlCons {
		tableLines = append(tableLines, fmt.Sprintf("  CONSTRAINT %s %s", quotePGIdent(r.name), r.def))
	}
	b.WriteString(strings.Join(tableLines, ",\n"))
	b.WriteString("\n)")
	if relKind == "p" && partExpr != "" {
		b.WriteString(" PARTITION BY " + partExpr)
	}
	b.WriteString(";\n")

	nonConIdxs := make([]pgIndexDDLRow, 0, len(idxRows))
	for _, ix := range idxRows {
		if ix.nonConstraint && strings.TrimSpace(ix.def) != "" {
			nonConIdxs = append(nonConIdxs, ix)
		}
	}
	sort.Slice(nonConIdxs, func(i, j int) bool { return nonConIdxs[i].oid < nonConIdxs[j].oid })
	for _, ix := range nonConIdxs {
		b.WriteString("\n" + ensureSemi(ix.def) + "\n")
	}

	for _, tr := range triggers {
		if strings.TrimSpace(tr.SQL) != "" {
			b.WriteString("\n" + ensureSemi(tr.SQL) + "\n")
		}
	}
	return strings.TrimSpace(b.String())
}

func mapPGRelKind(k string) string {
	switch k {
	case "p":
		return "partitioned_table"
	case "v":
		return "view"
	case "m":
		return "matview"
	default:
		return "table"
	}
}

// detectRedundantIndexes flags secondary indexes whose leading columns match a strictly wider index on the same table.
func detectRedundantIndexes(stats []InspectorIndexStat) {
	for i := range stats {
		if stats[i].Primary || len(stats[i].Columns) == 0 || stats[i].PartialWhere != "" {
			continue
		}
		for j := range stats {
			if i == j || len(stats[j].Columns) <= len(stats[i].Columns) || stats[j].PartialWhere != "" {
				continue
			}
			if isColumnPrefix(stats[i].Columns, stats[j].Columns) && !(stats[i].Unique && !stats[j].Unique) {
				stats[i].RedundantOf = stats[j].Name
				break
			}
		}
	}
}

func isColumnPrefix(shortCols, longCols []string) bool {
	if len(shortCols) >= len(longCols) {
		return false
	}
	for i := range shortCols {
		if !strings.EqualFold(shortCols[i], longCols[i]) {
			return false
		}
	}
	return true
}

func quotePGIdent(id string) string {
	return `"` + strings.ReplaceAll(id, `"`, `""`) + `"`
}

// synthesizePGDDLFull synthesizes PostgreSQL CREATE TABLE/VIEW plus partitions, constraints, indexes, and triggers.
func synthesizePGDDLFull(ctx context.Context, drv driver.DBDriver, schema, table string, det *driver.TableDetail) string {
	if schema == "" {
		schema = "public"
	}
	db := drv.RawDB()
	qSchema := quotePGIdent(schema)
	qTbl := quotePGIdent(table)

	var oid int64
	var relKind string
	if err := db.QueryRowContext(ctx, `
		SELECT c.oid, c.relkind::text
		FROM pg_catalog.pg_class c
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1 AND c.relname = $2
	`, schema, table).Scan(&oid, &relKind); err != nil {
		return synthesizePGDDL(det)
	}

	if relKind == "v" {
		var def string
		if err := db.QueryRowContext(ctx, "SELECT pg_catalog.pg_get_viewdef($1, true)", oid).Scan(&def); err == nil {
			return fmt.Sprintf("CREATE OR REPLACE VIEW %s.%s AS\n%s;", qSchema, qTbl, strings.TrimRight(strings.TrimSpace(def), ";"))
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "CREATE TABLE %s.%s (\n", qSchema, qTbl)
	var tableLines []string
	for _, c := range det.Columns {
		line := fmt.Sprintf("  %s %s", quotePGIdent(c.Name), c.Type)
		if !c.Nullable {
			line += " NOT NULL"
		}
		if c.DefaultVal != "" {
			line += " DEFAULT " + c.DefaultVal
		}
		tableLines = append(tableLines, line)
	}

	// Include table-level constraints directly from pg_constraint.
	if cRows, cerr := db.QueryContext(ctx, `
		SELECT conname, pg_catalog.pg_get_constraintdef(oid, true)
		FROM pg_catalog.pg_constraint
		WHERE conrelid = $1 AND contype IN ('p', 'u', 'f', 'c')
		ORDER BY CASE contype WHEN 'p' THEN 0 WHEN 'u' THEN 1 WHEN 'c' THEN 2 ELSE 3 END, conname ASC
	`, oid); cerr == nil {
		for cRows.Next() {
			var cname, cdef string
			if cRows.Scan(&cname, &cdef) == nil {
				tableLines = append(tableLines, fmt.Sprintf("  CONSTRAINT %s %s", quotePGIdent(cname), cdef))
			}
		}
		cRows.Close()
	}
	b.WriteString(strings.Join(tableLines, ",\n"))
	b.WriteString("\n)")

	if relKind == "p" {
		var partKey string
		if err := db.QueryRowContext(ctx, "SELECT pg_catalog.pg_get_partkeydef($1)", oid).Scan(&partKey); err == nil && partKey != "" {
			b.WriteString(" PARTITION BY " + partKey)
		}
	}
	b.WriteString(";\n")

	// Non-constraint indexes
	if iRows, ierr := db.QueryContext(ctx, `
		SELECT pg_catalog.pg_get_indexdef(ix.indexrelid)
		FROM pg_catalog.pg_index ix
		WHERE ix.indrelid = $1
		  AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_constraint con WHERE con.conindid = ix.indexrelid)
		ORDER BY ix.indexrelid ASC
	`, oid); ierr == nil {
		for iRows.Next() {
			var idxDef string
			if iRows.Scan(&idxDef) == nil && strings.TrimSpace(idxDef) != "" {
				b.WriteString("\n" + ensureSemi(idxDef) + "\n")
			}
		}
		iRows.Close()
	}

	// Triggers
	if tRows, terr := db.QueryContext(ctx, `
		SELECT pg_catalog.pg_get_triggerdef(oid, true)
		FROM pg_catalog.pg_trigger
		WHERE tgrelid = $1 AND NOT tgisinternal
		ORDER BY tgname ASC
	`, oid); terr == nil {
		for tRows.Next() {
			var trDef string
			if tRows.Scan(&trDef) == nil && strings.TrimSpace(trDef) != "" {
				b.WriteString("\n" + ensureSemi(trDef) + "\n")
			}
		}
		tRows.Close()
	}
	return strings.TrimSpace(b.String())
}
