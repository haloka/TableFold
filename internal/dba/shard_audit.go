package dba

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/i18n"
	"github.com/haloka/TableFold/internal/jobs"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// ShardAuditRequest configures a server-side batch fingerprint drift audit across up to 60k+ shard tables.
type ShardAuditRequest struct {
	ConnID              string `json:"connId"`
	Schema              string `json:"schema"`
	GroupKey            string `json:"groupKey"`
	Baseline            string `json:"baseline"` // "majority" | "representative"
	RepresentativeTable string `json:"representativeTable,omitempty"`
	Concurrency         int    `json:"concurrency,omitempty"`
	BatchSize           int    `json:"batchSize,omitempty"`
}

// ShardFingerprint holds compact column + index hashes computed on the server per physical shard table.
type ShardFingerprint struct {
	Table string `json:"table"`
	ColFP string `json:"colFp"`
	IdxFP string `json:"idxFp"`
}

// ShardDriftDiff describes a single structural discrepancy between an anomalous cluster and baseline.
type ShardDriftDiff struct {
	Kind            string `json:"kind"` // "missing_column" | "extra_column" | "column_mismatch" | "missing_index" | "extra_index" | "index_mismatch"
	Name            string `json:"name"`
	BaselineDef     string `json:"baselineDef,omitempty"`
	ActualDef       string `json:"actualDef,omitempty"`
	AdditiveFixable bool   `json:"additiveFixable"`
}

// ShardClusterSummary groups all shards sharing identical (col_fp, idx_fp) structure.
// Memory safety: Baseline cluster does NOT store all shard names (only TableCount + up to 25 SampleTables).
type ShardClusterSummary struct {
	ClusterID       string           `json:"clusterId"`
	ColFP           string           `json:"colFp"`
	IdxFP           string           `json:"idxFp"`
	TableCount      int              `json:"tableCount"`
	Representative  string           `json:"representative"`
	SampleTables    []string         `json:"sampleTables,omitempty"`
	AnomalousTables []string         `json:"anomalousTables,omitempty"`
	IsBaseline      bool             `json:"isBaseline"`
	Diffs           []ShardDriftDiff `json:"diffs,omitempty"`
	Fixable         bool             `json:"fixable"`
}

// ShardAuditReport summarizes cluster breakdown, drift counts, and previous-run delta.
type ShardAuditReport struct {
	AuditID           string                `json:"auditId"`
	ConnID            string                `json:"connId"`
	Schema            string                `json:"schema"`
	GroupKey          string                `json:"groupKey"`
	Engine            driver.Dialect        `json:"engine"`
	BaselineMode      string                `json:"baselineMode"`
	BaselineTable     string                `json:"baselineTable"`
	BaselineColFP     string                `json:"baselineColFp"`
	BaselineIdxFP     string                `json:"baselineIdxFp"`
	TotalShards       int                   `json:"totalShards"`
	ConsistentShards  int                   `json:"consistentShards"`
	AnomalousShards   int                   `json:"anomalousShards"`
	FixableShards     int                   `json:"fixableShards"`
	DurationMs        int64                 `json:"durationMs"`
	Clusters          []ShardClusterSummary `json:"clusters"`
	PreviousAnomalous *int                  `json:"previousAnomalous,omitempty"`

	// Cached internal metadata for baseline switching & fix plan synthesis (excluded from JSON).
	BaselineDetail *driver.TableDetail            `json:"-"`
	ClusterDetails map[string]*driver.TableDetail `json:"-"`
	RawMembers     map[string][]string            `json:"-"` // clusterID -> shard names (kept only in memory cache for baseline switching)
}

// FingerprintFetcher computes (colFP, idxFP) for a batch of physical tables using server-side aggregation.
type FingerprintFetcher func(ctx context.Context, tables []string) (map[string][2]string, error)

// DetailFetcher fetches full TableDetail ONLY for one representative table per cluster.
type DetailFetcher func(ctx context.Context, table string) (*driver.TableDetail, error)

// RunShardAudit executes a concurrent server-side fingerprint drift audit against a live DBDriver.
func RunShardAudit(
	ctx context.Context,
	drv driver.DBDriver,
	req ShardAuditRequest,
	shards []string,
	prevAnomalous *int,
	rep *jobs.Reporter,
) (*ShardAuditReport, error) {
	reportScope := req.Schema
	sqlSchema := req.Schema
	if drv.Dialect() == driver.DialectSQLite && sqlSchema == "" {
		reportScope = "main"
		sqlSchema = "main"
	} else if drv.Dialect() == driver.DialectPostgres {
		if reportScope == "" {
			reportScope = "public"
		}
		sqlSchema = driver.PostgresNamespace(reportScope)
	}

	fetcher := driverFingerprintFetcher(drv, sqlSchema)
	detailer := func(c context.Context, tbl string) (*driver.TableDetail, error) {
		return drv.DescribeTable(c, sqlSchema, tbl)
	}
	return RunShardAuditWithFetchers(ctx, drv.Dialect(), reportScope, req, shards, prevAnomalous, fetcher, detailer, rep)
}

// RunShardAuditWithFetchers decouples concurrent fingerprint batching and cluster diffing for 60k-scale unit tests.
func RunShardAuditWithFetchers(
	ctx context.Context,
	dialect driver.Dialect,
	schema string,
	req ShardAuditRequest,
	shards []string,
	prevAnomalous *int,
	fetcher FingerprintFetcher,
	detailer DetailFetcher,
	rep *jobs.Reporter,
) (*ShardAuditReport, error) {
	if len(shards) == 0 {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.shard_audit_no_tables", req.GroupKey))
	}
	conc := req.Concurrency
	if conc <= 0 {
		conc = 4
	}
	if conc > 16 {
		conc = 16
	}
	batchSize := req.BatchSize
	if batchSize <= 0 {
		batchSize = 500
	}
	baselineMode := req.Baseline
	if baselineMode != "representative" {
		baselineMode = "majority"
	}

	start := time.Now()
	totalShards := len(shards)
	var batches [][]string
	for i := 0; i < totalShards; i += batchSize {
		end := min(totalShards, i+batchSize)
		batches = append(batches, shards[i:end])
	}
	if rep != nil {
		rep.Log(i18n.T(ctx, "dba.shard_audit_start_log", req.GroupKey, totalShards, len(batches), conc))
		rep.SetProgress(0, 0, int64(len(batches)))
	}

	type batchOut struct {
		fps map[string][2]string
		err error
	}
	batchCh := make(chan []string, len(batches))
	for _, b := range batches {
		batchCh <- b
	}
	close(batchCh)

	var doneBatches int64
	var mu sync.Mutex
	// Keep one compact bucket map indexed by colFP|idxFP so we don't duplicate raw hashes per shard.
	clusterMembers := map[string][]string{}
	var firstErr error

	var wg sync.WaitGroup
	for w := 0; w < conc; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for batch := range batchCh {
				if ctx.Err() != nil {
					return
				}
				fps, err := fetcher(ctx, batch)
				if err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					mu.Unlock()
					return
				}
				mu.Lock()
				for _, tbl := range batch {
					pair, ok := fps[tbl]
					if !ok {
						pair = [2]string{"missing", "missing"}
					}
					cid := pair[0] + "|" + pair[1]
					clusterMembers[cid] = append(clusterMembers[cid], tbl)
				}
				mu.Unlock()

				n := atomic.AddInt64(&doneBatches, 1)
				if rep != nil {
					rep.SetProgress(float64(n)/float64(len(batches)), n, int64(len(batches)))
				}
			}
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if firstErr != nil {
		return nil, firstErr
	}

	if rep != nil {
		rep.Log(i18n.T(ctx, "dba.shard_audit_sampled_log", len(clusterMembers)))
	}

	report := &ShardAuditReport{
		AuditID:           fmt.Sprintf("audit-%d", time.Now().UnixNano()),
		ConnID:            req.ConnID,
		Schema:            schema,
		GroupKey:          req.GroupKey,
		Engine:            dialect,
		BaselineMode:      baselineMode,
		TotalShards:       totalShards,
		PreviousAnomalous: prevAnomalous,
		ClusterDetails:    map[string]*driver.TableDetail{},
		RawMembers:        clusterMembers,
	}

	// Build cluster summaries.
	clusters := make([]ShardClusterSummary, 0, len(clusterMembers))
	for cid, members := range clusterMembers {
		sort.Strings(members)
		parts := strings.SplitN(cid, "|", 2)
		sampleCap := min(25, len(members))
		samples := append([]string(nil), members[:sampleCap]...)
		clusters = append(clusters, ShardClusterSummary{
			ClusterID:      cid,
			ColFP:          parts[0],
			IdxFP:          parts[1],
			TableCount:     len(members),
			Representative: members[0],
			SampleTables:   samples,
		})
	}

	repTable := req.RepresentativeTable
	if repTable == "" {
		repTable = shards[0]
	}

	// Select baseline cluster and fetch ONLY 1 TableDetail per distinct cluster.
	assignClustersBaseline(report, clusters, repTable, baselineMode)

	for _, c := range report.Clusters {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		det, err := detailer(ctx, c.Representative)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.shard_audit_fetch_detail_fail", c.Representative), err)
		}
		report.ClusterDetails[c.ClusterID] = det
		if c.IsBaseline {
			report.BaselineDetail = det
		}
	}

	computeClusterDiffs(report)
	report.DurationMs = time.Since(start).Milliseconds()

	if rep != nil {
		rep.Log(i18n.T(ctx, "dba.shard_audit_done_log", report.ConsistentShards, report.TotalShards, report.AnomalousShards, report.DurationMs))
	}
	return report, nil
}

// SwitchBaseline recomputes baseline and diffs purely in memory without touching the database.
func (r *ShardAuditReport) SwitchBaseline(mode, repTable string) error {
	return r.SwitchBaselineWithLocale(mode, repTable, i18n.LocaleEN)
}

// SwitchBaselineWithLocale recomputes baseline and diffs purely in memory without touching the database, localized in loc.
func (r *ShardAuditReport) SwitchBaselineWithLocale(mode, repTable string, loc i18n.Locale) error {
	if len(r.RawMembers) == 0 || len(r.ClusterDetails) == 0 {
		return fmt.Errorf("%s", i18n.TLocale(loc, "dba.shard_audit_cache_expired"))
	}
	if mode != "representative" {
		mode = "majority"
	}
	r.BaselineMode = mode
	if repTable == "" {
		repTable = r.BaselineTable
	}

	assignClustersBaseline(r, r.Clusters, repTable, mode)
	for _, c := range r.Clusters {
		if c.IsBaseline {
			r.BaselineDetail = r.ClusterDetails[c.ClusterID]
			break
		}
	}
	computeClusterDiffs(r)
	return nil
}

func assignClustersBaseline(rep *ShardAuditReport, clusters []ShardClusterSummary, repTable, baselineMode string) {
	sort.Slice(clusters, func(i, j int) bool {
		if clusters[i].TableCount != clusters[j].TableCount {
			return clusters[i].TableCount > clusters[j].TableCount
		}
		return clusters[i].ClusterID < clusters[j].ClusterID
	})

	baseIdx := 0
	if baselineMode == "representative" && repTable != "" {
		for i, c := range clusters {
			members := rep.RawMembers[c.ClusterID]
			pos := sort.SearchStrings(members, repTable)
			if pos < len(members) && members[pos] == repTable {
				baseIdx = i
				clusters[i].Representative = repTable
				break
			}
		}
	}

	rep.ConsistentShards = 0
	rep.AnomalousShards = 0
	for i := range clusters {
		c := &clusters[i]
		members := rep.RawMembers[c.ClusterID]
		if i == baseIdx {
			c.IsBaseline = true
			c.AnomalousTables = nil // NEVER store 60k names on consistent baseline cluster
			c.Diffs = nil
			c.Fixable = false
			rep.BaselineTable = c.Representative
			rep.BaselineColFP = c.ColFP
			rep.BaselineIdxFP = c.IdxFP
			rep.ConsistentShards = c.TableCount
		} else {
			c.IsBaseline = false
			c.AnomalousTables = append([]string(nil), members...)
			rep.AnomalousShards += c.TableCount
		}
	}
	// Sort so baseline is first, largest anomalous clusters next.
	sort.SliceStable(clusters, func(i, j int) bool {
		if clusters[i].IsBaseline != clusters[j].IsBaseline {
			return clusters[i].IsBaseline
		}
		return clusters[i].TableCount > clusters[j].TableCount
	})
	rep.Clusters = clusters
}

func computeClusterDiffs(rep *ShardAuditReport) {
	base := rep.BaselineDetail
	if base == nil {
		return
	}
	rep.FixableShards = 0

	baseCols := make(map[string]driver.ColumnMeta, len(base.Columns))
	for _, col := range base.Columns {
		baseCols[col.Name] = col
	}
	baseIdxs := make(map[string]driver.IndexMeta, len(base.Indexes))
	for _, ix := range base.Indexes {
		baseIdxs[normalizeShardIndexName(ix.Name, base.Table)] = ix
	}

	for i := range rep.Clusters {
		c := &rep.Clusters[i]
		if c.IsBaseline {
			c.Diffs = nil
			c.Fixable = false
			continue
		}
		det := rep.ClusterDetails[c.ClusterID]
		if det == nil {
			continue
		}
		var diffs []ShardDriftDiff
		fixable := false

		actCols := make(map[string]driver.ColumnMeta, len(det.Columns))
		for _, col := range det.Columns {
			actCols[col.Name] = col
		}
		for _, bc := range base.Columns {
			ac, ok := actCols[bc.Name]
			if !ok {
				diffs = append(diffs, ShardDriftDiff{
					Kind:            "missing_column",
					Name:            bc.Name,
					BaselineDef:     formatColumnSummary(bc),
					AdditiveFixable: true,
				})
				fixable = true
				continue
			}
			if formatColumnSummary(bc) != formatColumnSummary(ac) {
				diffs = append(diffs, ShardDriftDiff{
					Kind:        "column_mismatch",
					Name:        bc.Name,
					BaselineDef: formatColumnSummary(bc),
					ActualDef:   formatColumnSummary(ac),
				})
			}
		}
		for _, ac := range det.Columns {
			if _, ok := baseCols[ac.Name]; !ok {
				diffs = append(diffs, ShardDriftDiff{
					Kind:      "extra_column",
					Name:      ac.Name,
					ActualDef: formatColumnSummary(ac),
				})
			}
		}

		actIdxs := make(map[string]driver.IndexMeta, len(det.Indexes))
		for _, ix := range det.Indexes {
			actIdxs[normalizeShardIndexName(ix.Name, det.Table)] = ix
		}
		for normName, bi := range baseIdxs {
			ai, ok := actIdxs[normName]
			if !ok {
				diffs = append(diffs, ShardDriftDiff{
					Kind:            "missing_index",
					Name:            bi.Name,
					BaselineDef:     formatIndexSummary(bi),
					AdditiveFixable: true,
				})
				fixable = true
				continue
			}
			if strings.Join(bi.Columns, ",") != strings.Join(ai.Columns, ",") || bi.Unique != ai.Unique {
				diffs = append(diffs, ShardDriftDiff{
					Kind:        "index_mismatch",
					Name:        bi.Name,
					BaselineDef: formatIndexSummary(bi),
					ActualDef:   formatIndexSummary(ai),
				})
			}
		}
		for normName, ai := range actIdxs {
			if _, ok := baseIdxs[normName]; !ok {
				diffs = append(diffs, ShardDriftDiff{
					Kind:      "extra_index",
					Name:      ai.Name,
					ActualDef: formatIndexSummary(ai),
				})
			}
		}

		c.Diffs = diffs
		c.Fixable = fixable
		if fixable {
			rep.FixableShards += c.TableCount
		}
	}
}

func formatColumnSummary(c driver.ColumnMeta) string {
	n := "NULL"
	if !c.Nullable {
		n = "NOT NULL"
	}
	def := ""
	if c.HasDefault && c.DefaultVal == "" {
		def = " DEFAULT ''"
	} else if c.DefaultVal != "" {
		def = " DEFAULT " + c.DefaultVal
	}
	extra := ""
	if c.AutoIncrement || strings.Contains(strings.ToLower(c.Extra), "auto_increment") {
		extra = " AUTO_INCREMENT"
	}
	return fmt.Sprintf("%s %s%s%s", strings.ToLower(strings.TrimSpace(c.Type)), n, def, extra)
}

func formatIndexSummary(ix driver.IndexMeta) string {
	prefix := "INDEX"
	if ix.Name == "PRIMARY" || ix.Origin == "pk" {
		prefix = "PRIMARY KEY"
	} else if ix.Unique {
		prefix = "UNIQUE INDEX"
	}
	return fmt.Sprintf("%s (%s)", prefix, strings.Join(ix.Columns, ", "))
}

// normalizeShardIndexName replaces physical table prefix/name in index names with _T_ so shard clusters match.
func normalizeShardIndexName(idxName, tableName string) string {
	if tableName == "" {
		return idxName
	}
	return strings.ReplaceAll(idxName, tableName, "_T_")
}

// materializeShardIndexName binds a normalized index name to targetShard, keeping schema-global names unique.
func materializeShardIndexName(baselineIdxName, baselineTable, targetShard string) string {
	if baselineTable != "" && strings.Contains(baselineIdxName, baselineTable) {
		return strings.ReplaceAll(baselineIdxName, baselineTable, targetShard)
	}
	if strings.EqualFold(baselineIdxName, "PRIMARY") {
		return "PRIMARY"
	}
	return targetShard + "_" + baselineIdxName
}

// BuildShardAuditFixPlan generates ONLY additive remediation DDL (ADD COLUMN / CREATE INDEX) for anomalous shards.
func BuildShardAuditFixPlan(
	ctx context.Context,
	drv driver.DBDriver,
	rep *ShardAuditReport,
	selectedTables []string,
) (*ChangePlan, error) {
	if rep.BaselineDetail == nil {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.shard_audit_no_baseline_detail"))
	}
	selectedSet := map[string]bool{}
	for _, t := range selectedTables {
		if strings.TrimSpace(t) != "" {
			selectedSet[strings.TrimSpace(t)] = true
		}
	}
	filterActive := len(selectedSet) > 0

	schema := rep.Schema
	dialect := rep.Engine
	if drv != nil {
		dialect = drv.Dialect()
	}

	var env driver.EnvTag = driver.EnvDev
	connID := rep.ConnID
	if drv != nil {
		env = drv.Profile().Env
		connID = drv.Profile().ID
	}

	var steps []PlanStep
	hasExtraReportOnly := false
	hasMismatch := false
	stepIdx := 1

	baseCols := map[string]driver.ColumnMeta{}
	for _, c := range rep.BaselineDetail.Columns {
		baseCols[c.Name] = c
	}
	baseIdxs := map[string]driver.IndexMeta{}
	for _, ix := range rep.BaselineDetail.Indexes {
		baseIdxs[ix.Name] = ix
	}

	for _, c := range rep.Clusters {
		if c.IsBaseline {
			continue
		}
		var targetShards []string
		for _, tbl := range c.AnomalousTables {
			if !filterActive || selectedSet[tbl] {
				targetShards = append(targetShards, tbl)
			}
		}
		if len(targetShards) == 0 {
			continue
		}

		for _, d := range c.Diffs {
			switch d.Kind {
			case "extra_column", "extra_index":
				hasExtraReportOnly = true
			case "column_mismatch", "index_mismatch":
				hasMismatch = true
			case "missing_column":
				col, ok := baseCols[d.Name]
				if !ok {
					continue
				}
				for _, shard := range targetShards {
					stmt := buildAddColumnSQL(dialect, schema, shard, col)
					steps = append(steps, PlanStep{
						Index:     stepIdx,
						Title:     i18n.T(ctx, "dba.shard_audit_step_add_col", shard, col.Name),
						Statement: stmt,
						Lock:      LockNone,
					})
					stepIdx++
				}
			case "missing_index":
				ix, ok := baseIdxs[d.Name]
				if !ok {
					continue
				}
				for _, shard := range targetShards {
					idxName := materializeShardIndexName(ix.Name, rep.BaselineTable, shard)
					stmt, lock, outsideTx := buildAddIndexSQL(dialect, schema, shard, idxName, ix)
					steps = append(steps, PlanStep{
						Index:     stepIdx,
						Title:     i18n.T(ctx, "dba.shard_audit_step_add_idx", shard, idxName),
						Statement: stmt,
						Lock:      lock,
						OutsideTx: outsideTx,
					})
					stepIdx++
				}
			}
		}
	}

	if len(steps) == 0 {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.shard_audit_no_fix_steps"))
	}

	var warnings []string
	if hasExtraReportOnly {
		warnings = append(warnings, i18n.T(ctx, "dba.shard_audit_extra_warn"))
	}
	if hasMismatch {
		warnings = append(warnings, i18n.T(ctx, "dba.shard_audit_mismatch_warn"))
	}

	return &ChangePlan{
		ConnID:       connID,
		Kind:         "shard_audit_fix",
		Schema:       schema,
		Engine:       dialect,
		Env:          env,
		Title:        i18n.T(ctx, "dba.shard_audit_plan_title", rep.GroupKey, len(steps)),
		TargetObject: rep.GroupKey,
		Risk:         RiskHigh,
		ConfirmMode:  ConfirmModeFor(env, RiskHigh),
		Warnings:     warnings,
		Steps:        steps,
	}, nil
}

func buildAddColumnSQL(dialect driver.Dialect, schema, table string, col driver.ColumnMeta) string {
	qTbl := qualifyIdent(dialect, schema, table)
	if dialect == driver.DialectSQLite {
		// SQLite ALTER TABLE only accepts schema-qualified name on some newer syntaxes or fails on ATTACHed; bare table for main/temp is canonical.
		qTbl = quoteIdentFor(dialect, table)
	}
	qCol := quoteIdentFor(dialect, col.Name)
	if dialect.IsMySQLFamily() {
		colDef := buildMySQLColumnDefinition(col, false)
		if col.AutoIncrement || strings.Contains(strings.ToLower(col.Extra), "auto_increment") {
			return fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s;", qTbl, qCol, colDef)
		}
		return fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s, ALGORITHM=INPLACE, LOCK=NONE;", qTbl, qCol, colDef)
	}
	colType := col.Type
	if colType == "" {
		colType = "TEXT"
	}
	nullClause := ""
	if !col.Nullable {
		nullClause = " NOT NULL"
	}
	defClause := ""
	if col.DefaultVal != "" {
		defClause = " DEFAULT " + col.DefaultVal
	}
	return fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s%s%s;", qTbl, qCol, colType, nullClause, defClause)
}

func buildAddIndexSQL(dialect driver.Dialect, schema, table, idxName string, ix driver.IndexMeta) (stmt string, lock LockLevel, outsideTx bool) {
	qTbl := qualifyIdent(dialect, schema, table)
	qIdx := quoteIdentFor(dialect, idxName)
	cols := make([]string, len(ix.Columns))
	for i, c := range ix.Columns {
		cols[i] = quoteIdentFor(dialect, c)
	}
	uniq := ""
	if ix.Unique {
		uniq = "UNIQUE "
	}
	switch dialect {
	case driver.DialectMySQL, driver.DialectMariaDB:
		return fmt.Sprintf("ALTER TABLE %s ADD %sINDEX %s (%s), ALGORITHM=INPLACE, LOCK=NONE;", qTbl, uniq, qIdx, strings.Join(cols, ", ")), LockNone, false
	case driver.DialectPostgres:
		wherePart := ""
		if ix.PartialWhere != "" {
			wherePart = " WHERE " + ix.PartialWhere
		}
		return fmt.Sprintf("CREATE %sINDEX CONCURRENTLY %s ON %s (%s)%s;", uniq, qIdx, qTbl, strings.Join(cols, ", "), wherePart), LockNone, true
	case driver.DialectMongoDB:
		var keys []string
		for _, c := range ix.Columns {
			keys = append(keys, fmt.Sprintf("%q: 1", c))
		}
		opts := fmt.Sprintf("{ name: %q", idxName)
		if ix.Unique {
			opts += ", unique: true"
		}
		opts += " }"
		return fmt.Sprintf("%s.createIndex({ %s }, %s);", mongoCollShellAccessor(table), strings.Join(keys, ", "), opts), LockNone, false
	default: // SQLite: ON <bare_table> is mandatory (schema-prefixed index name optionally before ON)
		if schema != "" && schema != "main" {
			qIdx = quoteIdentFor(dialect, schema) + "." + qIdx
		}
		bareTbl := quoteIdentFor(dialect, table)
		wherePart := ""
		if ix.PartialWhere != "" {
			wherePart = " WHERE " + ix.PartialWhere
		}
		return fmt.Sprintf("CREATE %sINDEX IF NOT EXISTS %s ON %s (%s)%s;", uniq, qIdx, bareTbl, strings.Join(cols, ", "), wherePart), LockExclusiveDB, false
	}
}

func quoteIdentFor(dialect driver.Dialect, id string) string {
	if dialect.UsesDoubleQuoteIdent() {
		return `"` + strings.ReplaceAll(id, `"`, `""`) + `"`
	}
	return "`" + strings.ReplaceAll(id, "`", "``") + "`"
}

func qualifyIdent(dialect driver.Dialect, schema, table string) string {
	if dialect == driver.DialectPostgres && schema != "" {
		schema = driver.PostgresNamespace(schema)
	}
	if schema == "" {
		return quoteIdentFor(dialect, table)
	}
	return quoteIdentFor(dialect, schema) + "." + quoteIdentFor(dialect, table)
}

// ---------- Engine Batch Fingerprint Fetchers ----------

func driverFingerprintFetcher(drv driver.DBDriver, schema string) FingerprintFetcher {
	switch drv.Dialect() {
	case driver.DialectMySQL, driver.DialectMariaDB:
		return func(ctx context.Context, batch []string) (map[string][2]string, error) {
			return fetchMySQLBatchFingerprints(ctx, drv, schema, batch)
		}
	case driver.DialectPostgres:
		return func(ctx context.Context, batch []string) (map[string][2]string, error) {
			return fetchPGBatchFingerprints(ctx, drv, schema, batch)
		}
	case driver.DialectMongoDB:
		return func(ctx context.Context, batch []string) (map[string][2]string, error) {
			return fetchMongoBatchFingerprints(ctx, drv, schema, batch)
		}
	default:
		return func(ctx context.Context, batch []string) (map[string][2]string, error) {
			return fetchSQLiteBatchFingerprints(ctx, drv, schema, batch)
		}
	}
}

func fetchMongoBatchFingerprints(ctx context.Context, drv driver.DBDriver, dbName string, batch []string) (map[string][2]string, error) {
	md, ok := drv.(*driver.MongoDriver)
	if !ok {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.mongo_not_driver"))
	}
	if dbName == "" {
		dbName = drv.Profile().Database
	}
	if dbName == "" {
		dbName = "test"
	}
	db := md.Client().Database(dbName)
	res := make(map[string][2]string, len(batch))
	for _, collName := range batch {
		optFP := "default"
		if cur, err := db.ListCollections(ctx, bson.D{{Key: "name", Value: collName}}); err == nil {
			if cur.Next(ctx) {
				if valRV, err := cur.Current.LookupErr("options"); err == nil {
					if ej, merr := driver.BSONValueToCanonicalEJSON(valRV); merr == nil {
						h := md5.Sum([]byte(ej))
						optFP = hex.EncodeToString(h[:])
					}
				}
			}
			_ = cur.Close(ctx)
		}
		var idxDefs []string
		if ixCur, err := db.Collection(collName).Indexes().List(ctx); err == nil {
			for ixCur.Next(ctx) {
				name := ""
				if rv, err := ixCur.Current.LookupErr("name"); err == nil {
					name = strings.ReplaceAll(rv.StringValue(), collName, "_T_")
				}
				keyStr := ""
				if rv, err := ixCur.Current.LookupErr("key"); err == nil {
					keyStr, _ = driver.BSONValueToCanonicalEJSON(rv)
				}
				uniq := false
				if rv, err := ixCur.Current.LookupErr("unique"); err == nil && rv.Type == bson.TypeBoolean {
					uniq = rv.Boolean()
				}
				idxDefs = append(idxDefs, fmt.Sprintf("%s:%t:%s", name, uniq, keyStr))
			}
			_ = ixCur.Close(ctx)
		}
		sort.Strings(idxDefs)
		ih := md5.Sum([]byte(strings.Join(idxDefs, "|")))
		res[collName] = [2]string{optFP, hex.EncodeToString(ih[:])}
	}
	return res, nil
}

func fetchMySQLBatchFingerprints(ctx context.Context, drv driver.DBDriver, schema string, batch []string) (map[string][2]string, error) {
	conn, _, err := drv.AcquireConn(ctx, schema)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	_, _ = conn.ExecContext(ctx, "SET SESSION group_concat_max_len = 1048576")

	placeholders := make([]string, len(batch))
	args := make([]any, 0, len(batch)+1)
	args = append(args, schema)
	for i, tbl := range batch {
		placeholders[i] = "?"
		args = append(args, tbl)
	}
	inList := strings.Join(placeholders, ",")

	res := make(map[string][2]string, len(batch))
	colSQL := fmt.Sprintf(`
		SELECT c.TABLE_NAME,
		       MD5(GROUP_CONCAT(CONCAT_WS(':', c.COLUMN_NAME, c.COLUMN_TYPE, c.IS_NULLABLE,
		                                  IFNULL(c.COLUMN_DEFAULT, '∅'), IFNULL(c.COLLATION_NAME, '∅'), c.EXTRA)
		                        ORDER BY c.ORDINAL_POSITION SEPARATOR '|'))
		FROM information_schema.COLUMNS c
		WHERE c.TABLE_SCHEMA = ? AND c.TABLE_NAME IN (%s)
		GROUP BY c.TABLE_NAME
	`, inList)
	rows, err := conn.QueryContext(ctx, colSQL, args...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var tbl, fp string
		if rows.Scan(&tbl, &fp) == nil {
			p := res[tbl]
			p[0] = fp
			res[tbl] = p
		}
	}
	rows.Close()

	idxSQL := fmt.Sprintf(`
		SELECT s.TABLE_NAME,
		       MD5(GROUP_CONCAT(CONCAT_WS(':', REPLACE(s.INDEX_NAME, s.TABLE_NAME, '_T_'), s.NON_UNIQUE,
		                                  s.SEQ_IN_INDEX, s.COLUMN_NAME, IFNULL(s.SUB_PART, ''))
		                        ORDER BY REPLACE(s.INDEX_NAME, s.TABLE_NAME, '_T_'), s.SEQ_IN_INDEX SEPARATOR '|'))
		FROM information_schema.STATISTICS s
		WHERE s.TABLE_SCHEMA = ? AND s.TABLE_NAME IN (%s)
		GROUP BY s.TABLE_NAME
	`, inList)
	iRows, err := conn.QueryContext(ctx, idxSQL, args...)
	if err != nil {
		return nil, err
	}
	for iRows.Next() {
		var tbl, fp string
		if iRows.Scan(&tbl, &fp) == nil {
			p := res[tbl]
			p[1] = fp
			res[tbl] = p
		}
	}
	iRows.Close()
	return res, nil
}

func fetchPGBatchFingerprints(ctx context.Context, drv driver.DBDriver, schema string, batch []string) (map[string][2]string, error) {
	if schema == "" {
		schema = "public"
	}
	db := drv.RawDB()
	res := make(map[string][2]string, len(batch))

	rows, err := db.QueryContext(ctx, `
		SELECT c.relname,
		       md5(string_agg(a.attname || ':' || pg_catalog.format_type(a.atttypid, a.atttypmod) || ':' || a.attnotnull
		                      || ':' || coalesce(pg_catalog.pg_get_expr(d.adbin, d.adrelid), '∅') || ':' || coalesce(co.collname, '∅'),
		                      '|' ORDER BY a.attnum))
		FROM pg_catalog.pg_class c
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_catalog.pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
		LEFT JOIN pg_catalog.pg_attrdef d ON d.adrelid = c.oid AND d.adnum = a.attnum
		LEFT JOIN pg_catalog.pg_collation co ON co.oid = a.attcollation AND a.attcollation <> 0
		WHERE n.nspname = $1 AND c.relname = ANY($2)
		GROUP BY c.relname
	`, schema, batch)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var tbl, fp string
		if rows.Scan(&tbl, &fp) == nil {
			p := res[tbl]
			p[0] = fp
			res[tbl] = p
		}
	}
	rows.Close()

	iRows, err := db.QueryContext(ctx, `
		SELECT tablename,
		       md5(string_agg(replace(indexdef, tablename, '_T_'), '|' ORDER BY replace(indexname, tablename, '_T_')))
		FROM pg_catalog.pg_indexes
		WHERE schemaname = $1 AND tablename = ANY($2)
		GROUP BY tablename
	`, schema, batch)
	if err != nil {
		return nil, err
	}
	for iRows.Next() {
		var tbl, fp string
		if iRows.Scan(&tbl, &fp) == nil {
			p := res[tbl]
			p[1] = fp
			res[tbl] = p
		}
	}
	iRows.Close()
	return res, nil
}

func fetchSQLiteBatchFingerprints(ctx context.Context, drv driver.DBDriver, schema string, batch []string) (map[string][2]string, error) {
	if schema == "" {
		schema = "main"
	}
	res := make(map[string][2]string, len(batch))
	for _, tbl := range batch {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		det, err := drv.DescribeTable(ctx, schema, tbl)
		if err != nil {
			return nil, err
		}
		var colParts []string
		for _, c := range det.Columns {
			colParts = append(colParts, fmt.Sprintf("%s:%s:%t:%s", c.Name, c.Type, !c.Nullable, c.DefaultVal))
		}
		var idxParts []string
		for _, ix := range det.Indexes {
			norm := normalizeShardIndexName(ix.Name, tbl)
			idxParts = append(idxParts, fmt.Sprintf("%s:%t:%s:%s", norm, ix.Unique, strings.Join(ix.Columns, ","), ix.PartialWhere))
		}
		sort.Strings(idxParts)
		res[tbl] = [2]string{
			md5Hex(strings.Join(colParts, "|")),
			md5Hex(strings.Join(idxParts, "|")),
		}
	}
	return res, nil
}

func md5Hex(s string) string {
	sum := md5.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}

// PersistShardAuditReport saves a compact JSON report (truncating Baseline AnomalousTables already omitted).
func (r *ShardAuditReport) ToJSON() string {
	raw, _ := json.Marshal(r)
	return string(raw)
}
