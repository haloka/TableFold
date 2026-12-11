package stats

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/i18n"
	"github.com/haloka/TableFold/internal/metadata"
	"github.com/haloka/TableFold/internal/sharding"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const mb = 1024 * 1024

// RawTableStat is the normalized per-table measurement collected from MySQL or PostgreSQL.
type RawTableStat struct {
	Schema        string
	Table         string
	EstimatedRows int64
	DataBytes     int64
	IndexBytes    int64
	FreeBytes     int64
	FileBytes     int64
	Collation     string
	HasPK         bool
}

// Collect runs an on-demand Option-A lightweight capacity snapshot on drv for schema.
func Collect(ctx context.Context, drv driver.DBDriver, schema string, rules []sharding.Rule) (*CapacitySnapshot, error) {
	start := time.Now()
	var (
		rawStats []RawTableStat
		logBytes int64
		warnings []string
		err      error
	)

	switch drv.Dialect() {
	case driver.DialectMySQL, driver.DialectMariaDB:
		rawStats, logBytes, warnings, err = collectMySQL(ctx, drv, schema)
	case driver.DialectPostgres:
		rawStats, logBytes, warnings, err = collectPostgres(ctx, drv, schema)
	case driver.DialectSQLite:
		rawStats, logBytes, warnings, err = collectSQLite(ctx, drv, schema)
	case driver.DialectMongoDB:
		rawStats, logBytes, warnings, err = collectMongo(ctx, drv, schema)
	case driver.DialectRedis:
		rawStats, logBytes, warnings, err = collectRedis(ctx, drv, schema)
	default:
		return nil, fmt.Errorf("unsupported dialect %q", drv.Dialect())
	}
	if err != nil {
		return nil, err
	}

	snap := BuildSnapshotContext(ctx, drv.Profile().ID, schema, drv.Dialect(), rawStats, rules, logBytes, warnings)
	snap.CollectedAt = time.Now().UTC()
	snap.DurationSec = math.Round(time.Since(start).Seconds()*100) / 100
	return snap, nil
}

// BuildSnapshot aggregates per-table measurements into logical groups, shard skews, reclaimable top tables, and diagnostics (English locale).
func BuildSnapshot(connID, schema string, dialect driver.Dialect, rawStats []RawTableStat, rules []sharding.Rule, logBytes int64, warnings []string) *CapacitySnapshot {
	return BuildSnapshotContext(context.Background(), connID, schema, dialect, rawStats, rules, logBytes, warnings)
}

// BuildSnapshotContext aggregates per-table measurements into logical groups, shard skews, reclaimable top tables, and diagnostics.
func BuildSnapshotContext(ctx context.Context, connID, schema string, dialect driver.Dialect, rawStats []RawTableStat, rules []sharding.Rule, logBytes int64, warnings []string) *CapacitySnapshot {
	names := make([]string, len(rawStats))
	for i, r := range rawStats {
		names[i] = r.Table
	}
	var classified []metadata.TableClassification
	if dialect == driver.DialectRedis {
		classified = metadata.ClassifyRedisKeys(names, rules, ":")
	} else {
		classified = metadata.ClassifyTables(names, rules)
	}
	classByTable := make(map[string]metadata.TableClassification, len(classified))
	for _, c := range classified {
		classByTable[c.TableName] = c
	}

	type groupAcc struct {
		stat   GroupStat
		shards []ShardSizeEntry
	}

	groupMap := map[string]*groupAcc{}
	schemaMap := map[string]*SchemaStat{}
	collMap := map[string]*CollationStat{}
	noPKTables := make([]string, 0)
	reclaimable := make([]ReclaimableInfo, 0)

	var totalData, totalIdx, totalFree, totalDisk int64

	for _, r := range rawStats {
		totalData += r.DataBytes
		totalIdx += r.IndexBytes
		totalFree += r.FreeBytes
		fileBytes := r.FileBytes
		if fileBytes <= 0 {
			fileBytes = r.DataBytes + r.IndexBytes + r.FreeBytes
		}
		totalDisk += fileBytes

		sc := schemaMap[r.Schema]
		if sc == nil {
			sc = &SchemaStat{Name: r.Schema}
			schemaMap[r.Schema] = sc
		}
		sc.Tables++
		sc.EstimatedRows += r.EstimatedRows
		sc.DataBytes += r.DataBytes
		sc.IndexBytes += r.IndexBytes
		sc.FreeBytes += r.FreeBytes

		if !r.HasPK {
			noPKTables = append(noPKTables, r.Table)
		}

		if r.Collation != "" {
			cs := collMap[r.Collation]
			if cs == nil {
				cs = &CollationStat{Name: r.Collation}
				collMap[r.Collation] = cs
			}
			cs.Tables++
			cs.Bytes += r.DataBytes + r.IndexBytes
		}

		if r.FreeBytes >= 100*mb {
			maintSQL := fmt.Sprintf("ALTER TABLE `%s`.`%s` FORCE, ALGORITHM=INPLACE, LOCK=NONE;", r.Schema, r.Table)
			if dialect == driver.DialectPostgres {
				maintSQL = fmt.Sprintf(`VACUUM (VERBOSE) "%s"."%s";`, r.Schema, r.Table)
			}
			reclaimable = append(reclaimable, ReclaimableInfo{
				Schema:         r.Schema,
				Table:          r.Table,
				FileBytes:      fileBytes,
				FreeBytes:      r.FreeBytes,
				MaintenanceSQL: maintSQL,
			})
		}

		gk := r.Table
		if cls, ok := classByTable[r.Table]; ok {
			gk = cls.GroupKey
		}
		ga := groupMap[gk]
		if ga == nil {
			ga = &groupAcc{stat: GroupStat{GroupKey: gk, Schema: r.Schema}}
			groupMap[gk] = ga
		}
		ga.stat.TableCount++
		ga.stat.EstimatedRows += r.EstimatedRows
		ga.stat.DataBytes += r.DataBytes
		ga.stat.IndexBytes += r.IndexBytes
		ga.stat.FreeBytes += r.FreeBytes
		ga.shards = append(ga.shards, ShardSizeEntry{
			Table:         r.Table,
			EstimatedRows: r.EstimatedRows,
			DataBytes:     r.DataBytes,
			IndexBytes:    r.IndexBytes,
			FreeBytes:     r.FreeBytes,
		})
	}

	groups := make([]GroupStat, 0, len(groupMap))
	var severeSkewGroups []string
	for _, ga := range groupMap {
		if len(ga.shards) > 1 {
			sort.Slice(ga.shards, func(i, j int) bool {
				si := ga.shards[i].DataBytes + ga.shards[i].IndexBytes
				sj := ga.shards[j].DataBytes + ga.shards[j].IndexBytes
				if si != sj {
					return si > sj
				}
				return ga.shards[i].Table < ga.shards[j].Table
			})
			maxS := ga.shards[0]
			minS := ga.shards[len(ga.shards)-1]
			medS := ga.shards[len(ga.shards)/2]
			maxB := maxS.DataBytes + maxS.IndexBytes
			minB := minS.DataBytes + minS.IndexBytes
			medB := medS.DataBytes + medS.IndexBytes
			ratio := 1.0
			if medB > 0 {
				ratio = math.Round((float64(maxB)/float64(medB))*10) / 10
			} else if maxB > 0 {
				ratio = float64(maxB)
			}
			ga.stat.Skew = &ShardSkew{
				MaxTable:    maxS.Table,
				MaxBytes:    maxB,
				MinTable:    minS.Table,
				MinBytes:    minB,
				MedianBytes: medB,
				SkewRatio:   ratio,
			}
			if ratio >= 4.0 && maxB >= 100*mb {
				severeSkewGroups = append(severeSkewGroups, i18n.T(ctx, "stats.skew_sample", ga.stat.GroupKey, ratio, maxS.Table))
			}
			ga.stat.TopShards = ga.shards[:min(20, len(ga.shards))]
		}
		groups = append(groups, ga.stat)
	}

	sort.Slice(groups, func(i, j int) bool {
		return (groups[i].DataBytes + groups[i].IndexBytes) > (groups[j].DataBytes + groups[j].IndexBytes)
	})

	schemas := make([]SchemaStat, 0, len(schemaMap))
	for _, sc := range schemaMap {
		schemas = append(schemas, *sc)
	}
	sort.Slice(schemas, func(i, j int) bool {
		return (schemas[i].DataBytes + schemas[i].IndexBytes) > (schemas[j].DataBytes + schemas[j].IndexBytes)
	})

	sort.Slice(reclaimable, func(i, j int) bool { return reclaimable[i].FreeBytes > reclaimable[j].FreeBytes })
	if len(reclaimable) > 25 {
		reclaimable = reclaimable[:25]
	}

	collations := make([]CollationStat, 0, len(collMap))
	for _, cs := range collMap {
		collations = append(collations, *cs)
	}
	sort.Slice(collations, func(i, j int) bool { return collations[i].Tables > collations[j].Tables })

	// Lightweight read-only diagnostics (Option A).
	diags := make([]DiagnosticItem, 0, 4)
	if dialect != driver.DialectRedis && dialect != driver.DialectMongoDB {
		if len(noPKTables) > 0 {
			sort.Strings(noPKTables)
			diags = append(diags, DiagnosticItem{
				ID:       "design.no_pk",
				Severity: "warn",
				Title:    i18n.T(ctx, "stats.diag_no_pk_title"),
				Summary:  i18n.T(ctx, "stats.diag_no_pk_summary", len(noPKTables)),
				Count:    len(noPKTables),
				Samples:  noPKTables[:min(20, len(noPKTables))],
			})
		} else {
			diags = append(diags, DiagnosticItem{
				ID:       "design.no_pk",
				Severity: "ok",
				Title:    i18n.T(ctx, "stats.diag_pk_ok_title"),
				Summary:  i18n.T(ctx, "stats.diag_pk_ok_summary"),
			})
		}
	}

	if len(collations) > 1 {
		diags = append(diags, DiagnosticItem{
			ID:       "design.collation_mix",
			Severity: "notice",
			Title:    i18n.T(ctx, "stats.diag_collation_title"),
			Summary:  i18n.T(ctx, "stats.diag_collation_summary", len(collations)),
			Count:    len(collations),
		})
	}

	if len(severeSkewGroups) > 0 {
		diags = append(diags, DiagnosticItem{
			ID:       "cap.shard_skew",
			Severity: "warn",
			Title:    i18n.T(ctx, "stats.diag_skew_title"),
			Summary:  i18n.T(ctx, "stats.diag_skew_summary", len(severeSkewGroups)),
			Count:    len(severeSkewGroups),
			Samples:  severeSkewGroups[:min(10, len(severeSkewGroups))],
		})
	}

	if totalFree >= 1024*mb {
		diags = append(diags, DiagnosticItem{
			ID:       "cap.fragmentation",
			Severity: "notice",
			Title:    i18n.T(ctx, "stats.diag_frag_title"),
			Summary:  i18n.T(ctx, "stats.diag_frag_summary", len(reclaimable)),
			Count:    len(reclaimable),
		})
	}

	return &CapacitySnapshot{
		ConnectionID:   connID,
		Schema:         schema,
		TotalTables:    len(rawStats),
		TotalGroups:    len(groups),
		DataBytes:      totalData,
		IndexBytes:     totalIdx,
		DiskFileBytes:  totalDisk,
		FreeBytes:      totalFree,
		LogBytes:       logBytes,
		Schemas:        schemas,
		Groups:         groups,
		ReclaimableTop: reclaimable,
		Collations:     collations,
		Diagnostics:    diags,
		Warnings:       warnings,
	}
}

func collectMySQL(ctx context.Context, drv driver.DBDriver, schema string) ([]RawTableStat, int64, []string, error) {
	conn, _, err := drv.AcquireConn(ctx, schema)
	if err != nil {
		return nil, 0, nil, err
	}
	defer conn.Close()

	var warnings []string

	// Avoid setting SESSION information_schema_stats_expiry = 0, which triggers 60k .ibd disk stats on MySQL 8.

	// Primary key table lookup set
	pkTables := map[string]bool{}
	pkQueryOK := false
	pkRows, err := conn.QueryContext(ctx, `
		SELECT TABLE_NAME FROM information_schema.TABLE_CONSTRAINTS
		WHERE TABLE_SCHEMA = ? AND CONSTRAINT_TYPE = 'PRIMARY KEY'
	`, schema)
	if err == nil {
		for pkRows.Next() {
			var t string
			if pkRows.Scan(&t) == nil {
				pkTables[t] = true
			}
		}
		if pkRows.Err() == nil {
			pkQueryOK = true
		} else {
			warnings = append(warnings, i18n.T(ctx, "stats.pk_check_failed", pkRows.Err()))
		}
		pkRows.Close()
	} else {
		warnings = append(warnings, i18n.T(ctx, "stats.pk_check_failed", err))
	}

	// Allocated tablespace file sizes (.ibd)
	allocByTable := map[string]int64{}
	escapedSchema := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(schema)
	spRows, err := conn.QueryContext(ctx, `
		SELECT it.NAME, ts.ALLOCATED_SIZE
		FROM information_schema.INNODB_TABLES it
		JOIN information_schema.INNODB_TABLESPACES ts ON ts.SPACE = it.SPACE
		WHERE it.NAME LIKE ? ESCAPE '\\'
	`, escapedSchema+"/%")
	if err == nil {
		for spRows.Next() {
			var fullName string
			var alloc sql.NullInt64
			if spRows.Scan(&fullName, &alloc) == nil && alloc.Valid {
				if dbPart, tbl, ok := strings.Cut(fullName, "/"); ok && dbPart == schema {
					if idx := strings.Index(tbl, "#"); idx > 0 {
						tbl = tbl[:idx]
					}
					allocByTable[tbl] += alloc.Int64
				}
			}
		}
		spRows.Close()
	}

	rows, err := conn.QueryContext(ctx, `
		SELECT
			TABLE_NAME,
			COALESCE(TABLE_ROWS, 0),
			COALESCE(DATA_LENGTH, 0),
			COALESCE(INDEX_LENGTH, 0),
			COALESCE(DATA_FREE, 0),
			COALESCE(TABLE_COLLATION, '')
		FROM information_schema.TABLES
		WHERE TABLE_SCHEMA = ? AND TABLE_TYPE = 'BASE TABLE'
	`, schema)
	if err != nil {
		return nil, 0, warnings, fmt.Errorf("query mysql table capacity: %w", err)
	}
	defer rows.Close()

	out := make([]RawTableStat, 0, 512)
	for rows.Next() {
		var r RawTableStat
		r.Schema = schema
		if err := rows.Scan(&r.Table, &r.EstimatedRows, &r.DataBytes, &r.IndexBytes, &r.FreeBytes, &r.Collation); err != nil {
			return nil, 0, warnings, err
		}
		r.FileBytes = allocByTable[r.Table]
		r.HasPK = !pkQueryOK || pkTables[r.Table]
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, warnings, err
	}

	var binlogBytes int64
	blRows, err := conn.QueryContext(ctx, "SHOW BINARY LOGS")
	if err == nil {
		cols, _ := blRows.Columns()
		vals := make([]sql.RawBytes, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		for blRows.Next() {
			if blRows.Scan(ptrs...) == nil && len(vals) >= 2 {
				var sz int64
				_, _ = fmt.Sscanf(string(vals[1]), "%d", &sz)
				binlogBytes += sz
			}
		}
		blRows.Close()
	} else {
		warnings = append(warnings, i18n.T(ctx, "stats.mysql_binlog_no_perm"))
	}

	return out, binlogBytes, warnings, nil
}

func collectPostgres(ctx context.Context, drv driver.DBDriver, schema string) ([]RawTableStat, int64, []string, error) {
	nsp := driver.PostgresNamespace(schema)
	conn, _, err := drv.AcquireConn(ctx, nsp)
	if err != nil {
		return nil, 0, nil, err
	}
	defer conn.Close()

	var warnings []string
	rows, err := conn.QueryContext(ctx, `
		SELECT
			c.relname,
			GREATEST(c.reltuples, 0)::bigint,
			pg_catalog.pg_relation_size(c.oid),
			pg_catalog.pg_indexes_size(c.oid),
			pg_catalog.pg_total_relation_size(c.oid),
			COALESCE(st.n_dead_tup, 0),
			EXISTS (SELECT 1 FROM pg_catalog.pg_index ix WHERE ix.indrelid = c.oid AND ix.indisprimary) AS has_pk
		FROM pg_catalog.pg_class c
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		LEFT JOIN pg_catalog.pg_stat_user_tables st ON st.relid = c.oid
		WHERE n.nspname = $1 AND c.relkind IN ('r', 'p')
	`, nsp)
	if err != nil {
		return nil, 0, warnings, fmt.Errorf("query postgres table capacity: %w", err)
	}
	defer rows.Close()

	out := make([]RawTableStat, 0, 512)
	for rows.Next() {
		var r RawTableStat
		var deadTup int64
		r.Schema = nsp
		if err := rows.Scan(&r.Table, &r.EstimatedRows, &r.DataBytes, &r.IndexBytes, &r.FileBytes, &deadTup, &r.HasPK); err != nil {
			return nil, 0, warnings, err
		}
		// Estimate reclaimable bloat conservatively from dead tuple ratio when pgstattuple is not installed.
		if deadTup > 0 && r.EstimatedRows > 0 && r.DataBytes > 0 {
			ratio := float64(deadTup) / float64(r.EstimatedRows+deadTup)
			r.FreeBytes = int64(float64(r.DataBytes) * ratio)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, warnings, err
	}

	var walBytes int64
	if err := conn.QueryRowContext(ctx, `SELECT COALESCE(SUM(size), 0) FROM pg_catalog.pg_ls_waldir()`).Scan(&walBytes); err != nil {
		warnings = append(warnings, i18n.T(ctx, "stats.pg_wal_no_perm"))
	}
	return out, walBytes, warnings, nil
}

func collectSQLite(ctx context.Context, drv driver.DBDriver, schema string) ([]RawTableStat, int64, []string, error) {
	if schema == "" {
		schema = "main"
	}
	qSchema := `"` + strings.ReplaceAll(schema, `"`, `""`) + `"`
	db := drv.RawDB()
	var warnings []string

	// Resolve main/.wal size for logBytes and safety guard on auto dbstat.
	var filePath string
	dbListRows, err := db.QueryContext(ctx, "PRAGMA database_list")
	if err == nil {
		for dbListRows.Next() {
			var seq int
			var name string
			var fp sql.NullString
			if dbListRows.Scan(&seq, &name, &fp) == nil && name == schema {
				filePath = fp.String
			}
		}
		dbListRows.Close()
	}
	walInfo := driver.InspectSQLiteWAL(filePath)
	logBytes := walInfo.WalBytes

	var pageSize, pageCount, freelistCount int64
	_ = db.QueryRowContext(ctx, fmt.Sprintf("PRAGMA %s.page_size", qSchema)).Scan(&pageSize)
	_ = db.QueryRowContext(ctx, fmt.Sprintf("PRAGMA %s.page_count", qSchema)).Scan(&pageCount)
	_ = db.QueryRowContext(ctx, fmt.Sprintf("PRAGMA %s.freelist_count", qSchema)).Scan(&freelistCount)
	if pageSize <= 0 {
		pageSize = 4096
	}

	tbls, err := drv.ListTables(ctx, schema)
	if err != nil {
		return nil, logBytes, warnings, err
	}

	// Collect dbstat aggregate per btree when DB is <= 256MB for sub-second snapshot.
	tableBytes := map[string]int64{}
	indexBytes := map[string]int64{}
	tableRowsEst := map[string]int64{}

	if walInfo.MainBytes <= 256*mb {
		idxOwner := map[string]string{}
		if sr, err := db.QueryContext(ctx, fmt.Sprintf("SELECT name, tbl_name FROM %s.sqlite_schema WHERE type = 'index'", qSchema)); err == nil {
			for sr.Next() {
				var iname, tname string
				if sr.Scan(&iname, &tname) == nil {
					idxOwner[iname] = tname
				}
			}
			sr.Close()
		}
		if dRows, err := db.QueryContext(ctx, "SELECT name, COALESCE(ncell, 0), COALESCE(payload + unused, 0) FROM dbstat(?)", schema); err == nil {
			// Group individually from raw dbstat or fall back to aggregate mode below.
			_ = dRows.Close()
		}
		if dRows, err := db.QueryContext(ctx, "SELECT name, pagetype, COALESCE(SUM(ncell), 0), COALESCE(SUM(pgsize), 0) FROM dbstat WHERE schema = ? GROUP BY name, pagetype", schema); err == nil {
			for dRows.Next() {
				var name, ptype string
				var ncell, b int64
				if dRows.Scan(&name, &ptype, &ncell, &b) == nil {
					if owner, isIdx := idxOwner[name]; isIdx {
						indexBytes[owner] += b
					} else {
						tableBytes[name] += b
						if ptype == "leaf" {
							tableRowsEst[name] += ncell
						}
					}
				}
			}
			dRows.Close()
		}
	} else {
		warnings = append(warnings, i18n.T(ctx, "stats.sqlite_large_dbstat_skip"))
	}

	out := make([]RawTableStat, 0, len(tbls))
	totalFree := freelistCount * pageSize
	for i, tm := range tbls {
		det, derr := drv.DescribeTable(ctx, schema, tm.Name)
		hasPK := derr == nil && det != nil && !det.NoPK
		var freeB int64
		if i == 0 && totalFree > 0 {
			freeB = totalFree
		}
		out = append(out, RawTableStat{
			Schema:        schema,
			Table:         tm.Name,
			EstimatedRows: tableRowsEst[tm.Name],
			DataBytes:     tableBytes[tm.Name],
			IndexBytes:    indexBytes[tm.Name],
			FreeBytes:     freeB,
			FileBytes:     tableBytes[tm.Name] + indexBytes[tm.Name],
			HasPK:         hasPK,
		})
	}
	return out, logBytes, warnings, nil
}

func collectMongo(ctx context.Context, drv driver.DBDriver, schema string) ([]RawTableStat, int64, []string, error) {
	md, ok := drv.(*driver.MongoDriver)
	if !ok {
		return nil, 0, nil, fmt.Errorf("%s", i18n.T(ctx, "stats.not_mongo_driver"))
	}
	dbName := strings.TrimSpace(schema)
	if dbName == "" {
		dbName = drv.Profile().Database
	}
	if dbName == "" {
		dbName = "test"
	}
	tbls, err := drv.ListTables(ctx, dbName)
	if err != nil {
		return nil, 0, nil, err
	}
	db := md.Client().Database(dbName)
	out := make([]RawTableStat, 0, len(tbls))
	var warnings []string

	for _, tm := range tbls {
		st := RawTableStat{
			Schema: dbName,
			Table:  tm.Name,
			HasPK:  true, // MongoDB collections always have _id
		}
		cur, cerr := db.Collection(tm.Name).Aggregate(ctx, bson.A{
			bson.D{{Key: "$collStats", Value: bson.D{{Key: "storageStats", Value: bson.D{}}}}},
		})
		if cerr == nil {
			for cur.Next(ctx) {
				var cs struct {
					StorageStats struct {
						Count           int64 `bson:"count"`
						Size            int64 `bson:"size"`
						StorageSize     int64 `bson:"storageSize"`
						TotalIndexSize  int64 `bson:"totalIndexSize"`
						FreeStorageSize int64 `bson:"freeStorageSize"`
					} `bson:"storageStats"`
				}
				if cur.Decode(&cs) == nil {
					st.EstimatedRows += cs.StorageStats.Count
					st.DataBytes += cs.StorageStats.Size
					st.IndexBytes += cs.StorageStats.TotalIndexSize
					st.FreeBytes += cs.StorageStats.FreeStorageSize
					st.FileBytes += cs.StorageStats.StorageSize + cs.StorageStats.TotalIndexSize
				}
			}
			_ = cur.Close(ctx)
		}
		out = append(out, st)
	}
	return out, 0, warnings, nil
}

func collectRedis(ctx context.Context, drv driver.DBDriver, schema string) ([]RawTableStat, int64, []string, error) {
	rd, ok := drv.(*driver.RedisDriver)
	if !ok {
		return nil, 0, nil, fmt.Errorf("%s", i18n.T(ctx, "stats.not_redis_driver"))
	}
	dbName, _ := driver.ResolveRedisDBScope(schema, drv.Profile())
	keys, err := rd.SampleKeys(ctx, "*", 500)
	if err != nil {
		return nil, 0, nil, err
	}
	c := rd.Client()
	out := make([]RawTableStat, 0, len(keys))
	for _, k := range keys {
		mem, merr := c.MemoryUsage(ctx, k, 3).Result()
		if merr != nil || mem < 0 {
			mem = int64(len(k) + 32)
		}
		out = append(out, RawTableStat{
			Schema:        dbName,
			Table:         k,
			EstimatedRows: 1,
			DataBytes:     mem,
			FileBytes:     mem,
			HasPK:         true,
		})
	}
	return out, 0, nil, nil
}
