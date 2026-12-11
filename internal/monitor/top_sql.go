package monitor

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/i18n"
	"github.com/haloka/TableFold/internal/sharding"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// TopSQLRequest parameterizes Top SQL Digest retrieval, sorting, delta sampling, and shard folding.
type TopSQLRequest struct {
	ConnID     string `json:"connId"`
	OrderBy    string `json:"orderBy"`    // "totalMs" | "meanMs" | "calls" | "rowsExamined" | "physRead" | "tempBlocks" | "hitRatioAsc"
	WindowSec  int    `json:"windowSec"`  // 0 = cumulative/baseline-diff, >0 = sleep WindowSec & diff
	UseDelta   bool   `json:"useDelta"`   // when WindowSec==0, diff against saved baseline if available
	ResetBase  bool   `json:"resetBase"`  // capture current snapshot as new baseline and return baseline info
	FoldShards bool   `json:"foldShards"` // fold physical shard table names into @logical_table
	Limit      int    `json:"limit"`
}

// RawDigestSample holds one normalized SQL statement digest observation from MySQL P_S or PG pg_stat_statements.
type RawDigestSample struct {
	Key           string  `json:"key"`
	Schema        string  `json:"schema,omitempty"`
	DigestID      string  `json:"digestId"`
	DigestText    string  `json:"digestText"`
	SampleSQL     string  `json:"sampleSql,omitempty"`
	Calls         int64   `json:"calls"`
	TotalMs       float64 `json:"totalMs"`
	MaxMs         float64 `json:"maxMs"`
	RowsSent      int64   `json:"rowsSent"`
	RowsExamined  int64   `json:"rowsExamined"`
	SharedHitBlks int64   `json:"sharedHitBlks,omitempty"`
	PhysReadBlks  int64   `json:"physReadBlks,omitempty"`
	TempWritten   int64   `json:"tempWritten,omitempty"`
	TmpDiskTables int64   `json:"tmpDiskTables,omitempty"`
	NoIndexUsed   int64   `json:"noIndexUsed,omitempty"`
	FirstSeen     string  `json:"firstSeen,omitempty"`
}

// TopSQLRow renders one sorted / folded SQL digest entry for D10.
type TopSQLRow struct {
	Key            string      `json:"key"`
	Schema         string      `json:"schema,omitempty"`
	DigestID       string      `json:"digestId"`
	DigestText     string      `json:"digestText"`
	SampleSQL      string      `json:"sampleSql,omitempty"`
	Calls          int64       `json:"calls"`
	TotalMs        float64     `json:"totalMs"`
	MeanMs         float64     `json:"meanMs"`
	MaxMs          float64     `json:"maxMs"`
	RowsSent       int64       `json:"rowsSent"`
	RowsExamined   int64       `json:"rowsExamined"`
	SharedHitBlks  int64       `json:"sharedHitBlks,omitempty"`
	PhysReadBlks   int64       `json:"physReadBlks,omitempty"`
	HitRatioPct    float64     `json:"hitRatioPct"`
	TempWritten    int64       `json:"tempWritten,omitempty"`
	TmpDiskTables  int64       `json:"tmpDiskTables,omitempty"`
	NoIndexUsed    int64       `json:"noIndexUsed,omitempty"`
	MergedShards   int         `json:"mergedShards,omitempty"`
	ShardChildren  []TopSQLRow `json:"shardChildren,omitempty"`
}

// TopSQLSnapshot bundles Top SQL digest results plus delta window & eviction diagnostics.
type TopSQLSnapshot struct {
	ConnID        string         `json:"connId"`
	Engine        driver.Dialect `json:"engine"`
	IsDelta       bool           `json:"isDelta"`
	HasBaseline   bool           `json:"hasBaseline"`
	WindowSec     int            `json:"windowSec,omitempty"`
	BaselineAt    int64          `json:"baselineAt,omitempty"`
	CollectedAt   int64          `json:"collectedAt"`
	EvictedNotice string         `json:"evictedNotice,omitempty"`
	Degraded      bool           `json:"degraded,omitempty"`
	Warnings      []string       `json:"warnings,omitempty"`
	FixSQL        string         `json:"fixSql,omitempty"`
	Rows          []TopSQLRow    `json:"rows"`
}

type digestBaseline struct {
	capturedAt int64
	evictCount int64
	samples    []RawDigestSample
}

// TopSQLTracker caches per-connection baseline digest snapshots for zero-negative delta sampling.
type TopSQLTracker struct {
	mu        sync.Mutex
	baselines map[string]digestBaseline
}

func NewTopSQLTracker() *TopSQLTracker {
	return &TopSQLTracker{baselines: map[string]digestBaseline{}}
}

// CollectTopStatements fetches MySQL performance_schema or PG pg_stat_statements digests with delta & shard folding.
func (t *TopSQLTracker) CollectTopStatements(
	ctx context.Context,
	drv driver.DBDriver,
	rules []sharding.Rule,
	req TopSQLRequest,
) (*TopSQLSnapshot, error) {
	return t.CollectTopStatementsBySchema(ctx, drv, nil, rules, true, req)
}

// CollectTopStatementsBySchema collects Top SQL digests and folds physical shards using per-schema sharding rules.
func (t *TopSQLTracker) CollectTopStatementsBySchema(
	ctx context.Context,
	drv driver.DBDriver,
	rulesBySchema map[string][]sharding.Rule,
	fallback []sharding.Rule,
	useFallbackForUnlisted bool,
	req TopSQLRequest,
) (*TopSQLSnapshot, error) {
	snap := &TopSQLSnapshot{
		ConnID:      drv.Profile().ID,
		Engine:      drv.Dialect(),
		CollectedAt: time.Now().UnixMilli(),
		Rows:        []TopSQLRow{},
	}

	if drv.Dialect() == driver.DialectSQLite {
		snap.Warnings = []string{i18n.T(ctx, "monitor.topsql_sqlite_notice")}
		return snap, nil
	}

	fetchOnce := func() ([]RawDigestSample, int64, bool, string, string, error) {
		switch drv.Dialect() {
		case driver.DialectMySQL, driver.DialectMariaDB:
			return queryMySQLDigests(ctx, drv)
		case driver.DialectPostgres:
			return queryPGDigests(ctx, drv)
		case driver.DialectMongoDB:
			return queryMongoProfileDigests(ctx, drv)
		case driver.DialectRedis:
			return queryRedisCommandStats(ctx, drv)
		default:
			return nil, 0, true, i18n.T(ctx, "monitor.topsql_unsupported_engine"), "", nil
		}
	}

	s1, ev1, degraded, warn, fixSQL, err := fetchOnce()
	if err != nil {
		return nil, err
	}
	if degraded {
		snap.Degraded = true
		if warn != "" {
			snap.Warnings = append(snap.Warnings, warn)
		}
		snap.FixSQL = fixSQL
		return snap, nil
	}

	connID := drv.Profile().ID
	var effective []RawDigestSample

	switch {
	case req.WindowSec > 0:
		waitSec := req.WindowSec
		if waitSec > 30 {
			waitSec = 30
		}
		timer := time.NewTimer(time.Duration(waitSec) * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
		s2, ev2, _, _, _, err2 := fetchOnce()
		if err2 != nil {
			return nil, err2
		}
		effective = DiffTopSQLSamples(s1, s2)
		snap.IsDelta = true
		snap.WindowSec = waitSec
		if ev2 > ev1 {
			snap.EvictedNotice = i18n.T(ctx, "monitor.topsql_evicted_window", ev2-ev1)
		}

	case req.ResetBase:
		t.mu.Lock()
		t.baselines[connID] = digestBaseline{
			capturedAt: snap.CollectedAt,
			evictCount: ev1,
			samples:    s1,
		}
		t.mu.Unlock()
		snap.HasBaseline = true
		snap.BaselineAt = snap.CollectedAt
		effective = s1

	case req.UseDelta:
		t.mu.Lock()
		base, ok := t.baselines[connID]
		t.mu.Unlock()
		if ok {
			snap.HasBaseline = true
			snap.BaselineAt = base.capturedAt
			snap.IsDelta = true
			effective = DiffTopSQLSamples(base.samples, s1)
			if ev1 > base.evictCount {
				snap.EvictedNotice = i18n.T(ctx, "monitor.topsql_evicted_baseline", ev1-base.evictCount)
			}
		} else {
			effective = s1
		}

	default:
		t.mu.Lock()
		if base, ok := t.baselines[connID]; ok {
			snap.HasBaseline = true
			snap.BaselineAt = base.capturedAt
		}
		t.mu.Unlock()
		effective = s1
	}

	rows := make([]TopSQLRow, 0, len(effective))
	for _, s := range effective {
		if s.Calls <= 0 {
			continue
		}
		meanMs := 0.0
		if s.Calls > 0 {
			meanMs = math.Round((s.TotalMs/float64(s.Calls))*100) / 100
		}
		hitPct := 100.0
		if s.SharedHitBlks+s.PhysReadBlks > 0 {
			hitPct = math.Round((float64(s.SharedHitBlks)/float64(s.SharedHitBlks+s.PhysReadBlks))*10000) / 100
		}
		rows = append(rows, TopSQLRow{
			Key:           s.Key,
			Schema:        s.Schema,
			DigestID:      s.DigestID,
			DigestText:    s.DigestText,
			SampleSQL:     s.SampleSQL,
			Calls:         s.Calls,
			TotalMs:       math.Round(s.TotalMs*100) / 100,
			MeanMs:        meanMs,
			MaxMs:         math.Round(s.MaxMs*100) / 100,
			RowsSent:      s.RowsSent,
			RowsExamined:  s.RowsExamined,
			SharedHitBlks: s.SharedHitBlks,
			PhysReadBlks:  s.PhysReadBlks,
			HitRatioPct:   hitPct,
			TempWritten:   s.TempWritten,
			TmpDiskTables: s.TmpDiskTables,
			NoIndexUsed:   s.NoIndexUsed,
		})
	}

	if req.FoldShards {
		rows = FoldTopSQLBySchemaRules(rows, rulesBySchema, fallback, useFallbackForUnlisted)
	}

	sortTopSQLRows(rows, req.OrderBy)
	lim := req.Limit
	if lim <= 0 {
		lim = 100
	}
	if len(rows) > lim {
		rows = rows[:lim]
	}
	snap.Rows = rows
	return snap, nil
}

// DiffTopSQLSamples computes curr - prev per Key, clamping any reset/evicted digest cleanly (zero negatives).
func DiffTopSQLSamples(prev, curr []RawDigestSample) []RawDigestSample {
	prevMap := make(map[string]RawDigestSample, len(prev))
	for _, p := range prev {
		prevMap[p.Key] = p
	}
	out := make([]RawDigestSample, 0, len(curr))
	for _, c := range curr {
		p, ok := prevMap[c.Key]
		reset := !ok ||
			c.Calls < p.Calls ||
			c.TotalMs < p.TotalMs ||
			(c.FirstSeen != "" && p.FirstSeen != "" && c.FirstSeen != p.FirstSeen)
		if reset {
			// Digest was newly seen or reset/truncated during the window: emit curr directly.
			if c.Calls > 0 {
				out = append(out, c)
			}
			continue
		}
		dCalls := c.Calls - p.Calls
		if dCalls == 0 {
			continue
		}
		d := RawDigestSample{
			Key:           c.Key,
			Schema:        c.Schema,
			DigestID:      c.DigestID,
			DigestText:    c.DigestText,
			SampleSQL:     c.SampleSQL,
			Calls:         dCalls,
			TotalMs:       math.Max(0, c.TotalMs-p.TotalMs),
			MaxMs:         c.MaxMs,
			RowsSent:      max(int64(0), c.RowsSent-p.RowsSent),
			RowsExamined:  max(int64(0), c.RowsExamined-p.RowsExamined),
			SharedHitBlks: max(int64(0), c.SharedHitBlks-p.SharedHitBlks),
			PhysReadBlks:  max(int64(0), c.PhysReadBlks-p.PhysReadBlks),
			TempWritten:   max(int64(0), c.TempWritten-p.TempWritten),
			TmpDiskTables: max(int64(0), c.TmpDiskTables-p.TmpDiskTables),
			NoIndexUsed:   max(int64(0), c.NoIndexUsed-p.NoIndexUsed),
			FirstSeen:     c.FirstSeen,
		}
		out = append(out, d)
	}
	return out
}

var (
	reSQLToken      = regexp.MustCompile("`?[A-Za-z_][A-Za-z0-9_$]*`?")
	reAutoShardName = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*?)_(\d{2,}|20\d{4,6})$`)
)

// FoldTopSQLByShardingRules collapses digest rows referencing physical shards into @logical_table buckets.
func FoldTopSQLByShardingRules(rows []TopSQLRow, rules []sharding.Rule) []TopSQLRow {
	return FoldTopSQLBySchemaRules(rows, nil, rules, true)
}

// FoldTopSQLBySchemaRules collapses digest rows using per-schema rules when available.
func FoldTopSQLBySchemaRules(rows []TopSQLRow, rulesBySchema map[string][]sharding.Rule, fallback []sharding.Rule, useFallbackForUnlisted bool) []TopSQLRow {
	type compiled struct {
		logical string
		re      *regexp.Regexp
	}
	compileList := func(rules []sharding.Rule) []compiled {
		var comp []compiled
		for _, r := range rules {
			if r.GroupPattern == "" || r.LogicalTable == "" {
				continue
			}
			if re, err := regexp.Compile(r.GroupPattern); err == nil {
				comp = append(comp, compiled{logical: "@" + r.LogicalTable, re: re})
			}
		}
		return comp
	}

	compiledBySchema := make(map[string][]compiled, len(rulesBySchema))
	for sch, rules := range rulesBySchema {
		compiledBySchema[sch] = compileList(rules)
	}
	fallbackComp := compileList(fallback)

	normalizeDigest := func(schema, sqlText string) (string, bool) {
		var comp []compiled
		if schema != "" {
			if c, ok := compiledBySchema[schema]; ok {
				comp = c
			} else if useFallbackForUnlisted {
				comp = fallbackComp
			}
		} else {
			comp = fallbackComp
		}
		changed := false
		out := reSQLToken.ReplaceAllStringFunc(sqlText, func(tok string) string {
			clean := strings.Trim(tok, "`")
			for _, c := range comp {
				if c.re.MatchString(clean) {
					changed = true
					return c.logical
				}
			}
			if m := reAutoShardName.FindStringSubmatch(clean); len(m) >= 2 {
				changed = true
				return "@" + m[1]
			}
			return tok
		})
		return out, changed
	}

	grouped := map[string]*TopSQLRow{}
	var order []string
	for _, r := range rows {
		norm, matched := normalizeDigest(r.Schema, r.DigestText)
		if !matched {
			copyR := r
			key := r.Schema + "|" + r.DigestID + "|" + r.DigestText
			if existing, ok := grouped[key]; ok {
				mergeTopSQLMetrics(existing, copyR)
			} else {
				grouped[key] = &copyR
				order = append(order, key)
			}
			continue
		}
		bucketKey := "FOLD|" + r.Schema + "|" + norm
		if existing, ok := grouped[bucketKey]; ok {
			mergeTopSQLMetrics(existing, r)
			existing.ShardChildren = append(existing.ShardChildren, r)
			existing.MergedShards = len(existing.ShardChildren)
		} else {
			agg := r
			agg.Key = bucketKey
			agg.DigestText = norm
			agg.ShardChildren = []TopSQLRow{r}
			agg.MergedShards = 1
			grouped[bucketKey] = &agg
			order = append(order, bucketKey)
		}
	}

	out := make([]TopSQLRow, 0, len(order))
	for _, k := range order {
		item := grouped[k]
		if item.Calls > 0 {
			item.MeanMs = math.Round((item.TotalMs/float64(item.Calls))*100) / 100
		}
		if item.SharedHitBlks+item.PhysReadBlks > 0 {
			item.HitRatioPct = math.Round((float64(item.SharedHitBlks)/float64(item.SharedHitBlks+item.PhysReadBlks))*10000) / 100
		}
		// Unwrap single non-merged bucket back to original physical row if only 1 shard appeared.
		if len(item.ShardChildren) == 1 {
			orig := item.ShardChildren[0]
			out = append(out, orig)
			continue
		}
		out = append(out, *item)
	}
	return out
}

func queryMongoProfileDigests(ctx context.Context, drv driver.DBDriver) ([]RawDigestSample, int64, bool, string, string, error) {
	md, ok := drv.(*driver.MongoDriver)
	if !ok {
		return nil, 0, true, i18n.T(ctx, "monitor.not_mongo_driver"), "", nil
	}
	dbName := drv.Profile().Database
	if dbName == "" {
		dbName = "test"
	}
	db := md.Client().Database(dbName)
	var profStatus struct {
		Was    int `bson:"was"`
		SlowMs int `bson:"slowms"`
	}
	if err := db.RunCommand(ctx, bson.D{{Key: "profile", Value: -1}}).Decode(&profStatus); err == nil && profStatus.Was == 0 {
		return nil, 0, true,
			i18n.T(ctx, "monitor.topsql_mongo_profiler_off", dbName),
			"db.setProfilingLevel(1, { slowms: 100 })", nil
	}
	cur, err := db.Collection("system.profile").Find(ctx, bson.D{}, options.Find().SetSort(bson.D{{Key: "ts", Value: -1}}).SetLimit(200))
	if err != nil {
		return nil, 0, true,
			i18n.T(ctx, "monitor.topsql_mongo_profile_failed", dbName, err),
			"db.setProfilingLevel(1, { slowms: 100 })", nil
	}
	defer cur.Close(ctx)

	type agg struct {
		sample RawDigestSample
	}
	grouped := map[string]*agg{}
	for cur.Next(ctx) {
		var raw bson.Raw
		if cur.Decode(&raw) != nil {
			continue
		}
		op, _ := raw.Lookup("op").StringValueOK()
		ns, _ := raw.Lookup("ns").StringValueOK()
		ms, _ := raw.Lookup("millis").AsFloat64OK()
		docsEx, _ := raw.Lookup("docsExamined").AsInt64OK()
		nRet, _ := raw.Lookup("nreturned").AsInt64OK()
		planSum, _ := raw.Lookup("planSummary").StringValueOK()
		cmdText := ""
		if cmdRV, err := raw.LookupErr("command"); err == nil {
			cmdText, _ = driver.BSONValueToCanonicalEJSON(cmdRV)
		}
		key := op + " " + ns + " " + planSum
		a := grouped[key]
		if a == nil {
			a = &agg{sample: RawDigestSample{
				Key:        key,
				Schema:     dbName,
				DigestID:   key,
				DigestText: fmt.Sprintf("%s %s (%s)", op, ns, planSum),
				SampleSQL:  cmdText,
			}}
			grouped[key] = a
		}
		a.sample.Calls++
		a.sample.TotalMs += ms
		if ms > a.sample.MaxMs {
			a.sample.MaxMs = ms
		}
		a.sample.RowsExamined += docsEx
		a.sample.RowsSent += nRet
		if strings.Contains(planSum, "COLLSCAN") {
			a.sample.NoIndexUsed++
		}
	}
	out := make([]RawDigestSample, 0, len(grouped))
	for _, a := range grouped {
		out = append(out, a.sample)
	}
	return out, 0, false, "", "", nil
}

func mergeTopSQLMetrics(dst *TopSQLRow, src TopSQLRow) {
	dst.Calls += src.Calls
	dst.TotalMs = math.Round((dst.TotalMs+src.TotalMs)*100) / 100
	if src.MaxMs > dst.MaxMs {
		dst.MaxMs = src.MaxMs
	}
	dst.RowsSent += src.RowsSent
	dst.RowsExamined += src.RowsExamined
	dst.SharedHitBlks += src.SharedHitBlks
	dst.PhysReadBlks += src.PhysReadBlks
	dst.TempWritten += src.TempWritten
	dst.TmpDiskTables += src.TmpDiskTables
	dst.NoIndexUsed += src.NoIndexUsed
}

func sortTopSQLRows(rows []TopSQLRow, orderBy string) {
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		switch orderBy {
		case "meanMs":
			return a.MeanMs > b.MeanMs
		case "calls":
			return a.Calls > b.Calls
		case "rowsExamined":
			return a.RowsExamined > b.RowsExamined
		case "physRead":
			return a.PhysReadBlks > b.PhysReadBlks
		case "tempBlocks":
			if a.TempWritten != b.TempWritten {
				return a.TempWritten > b.TempWritten
			}
			return a.TmpDiskTables > b.TmpDiskTables
		case "hitRatioAsc":
			return a.HitRatioPct < b.HitRatioPct
		default:
			return a.TotalMs > b.TotalMs
		}
	})
}

func queryMySQLDigests(ctx context.Context, drv driver.DBDriver) (samples []RawDigestSample, evictions int64, degraded bool, warn, fixSQL string, err error) {
	db := drv.RawDB()
	var lostName string
	_ = db.QueryRowContext(ctx, "SHOW GLOBAL STATUS LIKE 'Performance_schema_digest_lost'").Scan(&lostName, &evictions)

	// MySQL 8.0 includes QUERY_SAMPLE_TEXT; fall back cleanly on 5.7 without it.
	q80 := `
		SELECT
			COALESCE(SCHEMA_NAME, ''),
			COALESCE(DIGEST, ''),
			COALESCE(LEFT(DIGEST_TEXT, 1000), ''),
			COALESCE(LEFT(QUERY_SAMPLE_TEXT, 1500), ''),
			COUNT_STAR,
			SUM_TIMER_WAIT / 1e9 AS total_ms,
			MAX_TIMER_WAIT / 1e9 AS max_ms,
			SUM_ROWS_SENT,
			SUM_ROWS_EXAMINED,
			SUM_CREATED_TMP_DISK_TABLES,
			SUM_NO_INDEX_USED,
			COALESCE(CAST(FIRST_SEEN AS CHAR), '')
		FROM performance_schema.events_statements_summary_by_digest
		WHERE DIGEST IS NOT NULL AND COUNT_STAR > 0
		ORDER BY SUM_TIMER_WAIT DESC
		LIMIT 300
	`
	rows, qErr := db.QueryContext(ctx, q80)
	hasSampleCol := true
	if qErr != nil && strings.Contains(qErr.Error(), "QUERY_SAMPLE_TEXT") {
		hasSampleCol = false
		q57 := `
			SELECT
				COALESCE(SCHEMA_NAME, ''),
				COALESCE(DIGEST, ''),
				COALESCE(LEFT(DIGEST_TEXT, 1000), ''),
				COUNT_STAR,
				SUM_TIMER_WAIT / 1e9 AS total_ms,
				MAX_TIMER_WAIT / 1e9 AS max_ms,
				SUM_ROWS_SENT,
				SUM_ROWS_EXAMINED,
				SUM_CREATED_TMP_DISK_TABLES,
				SUM_NO_INDEX_USED,
				COALESCE(CAST(FIRST_SEEN AS CHAR), '')
			FROM performance_schema.events_statements_summary_by_digest
			WHERE DIGEST IS NOT NULL AND COUNT_STAR > 0
			ORDER BY SUM_TIMER_WAIT DESC
			LIMIT 300
		`
		rows, qErr = db.QueryContext(ctx, q57)
	}
	if qErr != nil {
		return nil, 0, true,
			i18n.T(ctx, "monitor.topsql_mysql_digest_failed", qErr),
			fmt.Sprintf("GRANT SELECT ON performance_schema.* TO '%s'@'%%';", drv.Profile().User),
			nil
	}
	defer rows.Close()

	for rows.Next() {
		var s RawDigestSample
		if hasSampleCol {
			if err := rows.Scan(&s.Schema, &s.DigestID, &s.DigestText, &s.SampleSQL, &s.Calls, &s.TotalMs, &s.MaxMs, &s.RowsSent, &s.RowsExamined, &s.TmpDiskTables, &s.NoIndexUsed, &s.FirstSeen); err != nil {
				continue
			}
		} else {
			if err := rows.Scan(&s.Schema, &s.DigestID, &s.DigestText, &s.Calls, &s.TotalMs, &s.MaxMs, &s.RowsSent, &s.RowsExamined, &s.TmpDiskTables, &s.NoIndexUsed, &s.FirstSeen); err != nil {
				continue
			}
		}
		s.Key = s.Schema + ":" + s.DigestID
		samples = append(samples, s)
	}
	return samples, evictions, false, "", "", rows.Err()
}

func queryPGDigests(ctx context.Context, drv driver.DBDriver) (samples []RawDigestSample, evictions int64, degraded bool, warn, fixSQL string, err error) {
	db := drv.RawDB()
	var extVer sql.NullString
	_ = db.QueryRowContext(ctx, "SELECT extversion FROM pg_catalog.pg_extension WHERE extname = 'pg_stat_statements'").Scan(&extVer)
	if !extVer.Valid || extVer.String == "" {
		return nil, 0, true,
			i18n.T(ctx, "monitor.topsql_pg_ext_missing"),
			"CREATE EXTENSION IF NOT EXISTS pg_stat_statements;",
			nil
	}

	// PG 14+ provides pg_stat_statements_info.dealloc for eviction tracking.
	_ = db.QueryRowContext(ctx, "SELECT dealloc FROM pg_stat_statements_info").Scan(&evictions)

	// PG 13+ uses total_exec_time / max_exec_time; PG 12 uses total_time / max_time.
	q13 := `
		SELECT
			COALESCE(d.datname, ''),
			s.queryid::text,
			COALESCE(LEFT(s.query, 1000), ''),
			s.calls,
			s.total_exec_time,
			s.max_exec_time,
			s.rows,
			s.shared_blks_hit,
			s.shared_blks_read,
			s.temp_blks_written
		FROM pg_stat_statements s
		LEFT JOIN pg_catalog.pg_database d ON d.oid = s.dbid
		WHERE s.calls > 0
		ORDER BY s.total_exec_time DESC
		LIMIT 300
	`
	rows, qErr := db.QueryContext(ctx, q13)
	if qErr != nil && strings.Contains(qErr.Error(), "total_exec_time") {
		q12 := `
			SELECT
				COALESCE(d.datname, ''),
				s.queryid::text,
				COALESCE(LEFT(s.query, 1000), ''),
				s.calls,
				s.total_time,
				s.max_time,
				s.rows,
				s.shared_blks_hit,
				s.shared_blks_read,
				s.temp_blks_written
			FROM pg_stat_statements s
			LEFT JOIN pg_catalog.pg_database d ON d.oid = s.dbid
			WHERE s.calls > 0
			ORDER BY s.total_time DESC
			LIMIT 300
		`
		rows, qErr = db.QueryContext(ctx, q12)
	}
	if qErr != nil {
		return nil, 0, true,
			i18n.T(ctx, "monitor.topsql_pg_query_failed", qErr),
			fmt.Sprintf(`GRANT pg_read_all_stats TO "%s";`, drv.Profile().User),
			nil
	}
	defer rows.Close()

	for rows.Next() {
		var s RawDigestSample
		if err := rows.Scan(&s.Schema, &s.DigestID, &s.DigestText, &s.Calls, &s.TotalMs, &s.MaxMs, &s.RowsSent, &s.SharedHitBlks, &s.PhysReadBlks, &s.TempWritten); err != nil {
			continue
		}
		s.Key = s.Schema + ":" + s.DigestID
		samples = append(samples, s)
	}
	return samples, evictions, false, "", "", rows.Err()
}

func queryRedisCommandStats(ctx context.Context, drv driver.DBDriver) (samples []RawDigestSample, evictions int64, degraded bool, warn, fixSQL string, err error) {
	rd, ok := drv.(*driver.RedisDriver)
	if !ok {
		return nil, 0, true, i18n.T(ctx, "monitor.not_redis_driver"), "", nil
	}
	infoText, err := rd.Client().Info(ctx, "commandstats").Result()
	if err != nil {
		return nil, 0, true, err.Error(), "", nil
	}
	latestSlow := map[string]string{}
	slowMaxMs := map[string]float64{}
	if slowEntries, serr := rd.Client().SlowLogGet(ctx, 64).Result(); serr == nil {
		for _, e := range slowEntries {
			if len(e.Args) == 0 {
				continue
			}
			cmd := strings.ToUpper(e.Args[0])
			ms := float64(e.Duration.Microseconds()) / 1000.0
			if ms > slowMaxMs[cmd] {
				slowMaxMs[cmd] = ms
			}
			if _, exists := latestSlow[cmd]; !exists {
				sample := strings.Join(e.Args, " ")
				if len(sample) > 512 {
					sample = sample[:509] + "..."
				}
				latestSlow[cmd] = sample
			}
		}
	}
	for _, rawLine := range strings.Split(infoText, "\n") {
		line := strings.TrimSpace(rawLine)
		if !strings.HasPrefix(line, "cmdstat_") {
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		cmd := strings.ToUpper(strings.TrimPrefix(k, "cmdstat_"))
		var calls, usec int64
		for _, part := range strings.Split(v, ",") {
			pk, pv, pok := strings.Cut(part, "=")
			if !pok {
				continue
			}
			n, _ := strconv.ParseInt(strings.TrimSpace(pv), 10, 64)
			switch strings.TrimSpace(pk) {
			case "calls":
				calls = n
			case "usec":
				usec = n
			}
		}
		if calls <= 0 {
			continue
		}
		totalMs := float64(usec) / 1000.0
		maxMs := slowMaxMs[cmd]
		if maxMs == 0 && calls > 0 {
			maxMs = totalMs / float64(calls)
		}
		samples = append(samples, RawDigestSample{
			Key:        "redis:" + cmd,
			DigestID:   cmd,
			DigestText: cmd,
			SampleSQL:  latestSlow[cmd],
			Calls:      calls,
			TotalMs:    totalMs,
			MaxMs:      maxMs,
		})
	}
	sort.Slice(samples, func(i, j int) bool { return samples[i].TotalMs > samples[j].TotalMs })
	return samples, 0, false, "", "", nil
}
