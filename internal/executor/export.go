package executor

import (
	"bufio"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/i18n"
	"github.com/haloka/TableFold/internal/sharding"
)

// ExportFormat defines supported streaming output formats.
type ExportFormat string

const (
	ExportCSV   ExportFormat = "csv"
	ExportJSONL ExportFormat = "jsonl"
	ExportEJSON ExportFormat = "ejson"
	ExportJSON  ExportFormat = "json"
	ExportSQL   ExportFormat = "sql"
)

// ExportRequest configures a backend streaming export job.
type ExportRequest struct {
	ConnID       string       `json:"connId"`
	Schema       string       `json:"schema"`
	SQL          string       `json:"sql"`
	TableName    string       `json:"tableName,omitempty"`
	Format       ExportFormat `json:"format"`
	OutputPath   string       `json:"outputPath"`
	IncludeBOM   bool         `json:"includeBom"`
	MaxRows      int64        `json:"maxRows,omitempty"` // 0 = unlimited
	SQLBatchSize int          `json:"sqlBatchSize,omitempty"`
}

// ExportStatus reports live progress of an export job.
type ExportStatus struct {
	JobID        string `json:"jobId"`
	State        string `json:"state"` // "running" | "done" | "cancelled" | "error"
	RowsWritten  int64  `json:"rowsWritten"`
	BytesWritten int64  `json:"bytesWritten"`
	OutputPath   string `json:"outputPath"`
	ElapsedMs    int64  `json:"elapsedMs"`
	Error        string `json:"error,omitempty"`
}

type exportJob struct {
	mu         sync.RWMutex
	status     ExportStatus
	finishedAt time.Time
	cancel     context.CancelFunc
}

// ExportManager tracks background streaming exports without holding full result sets in memory.
type ExportManager struct {
	mu   sync.RWMutex
	jobs map[string]*exportJob
	seq  int64
}

func NewExportManager() *ExportManager {
	return &ExportManager{jobs: map[string]*exportJob{}}
}

// StartFileExport spawns a streaming export job writing directly to req.OutputPath via a 256KB bufio.Writer.
func (m *ExportManager) StartFileExport(drv driver.DBDriver, req ExportRequest, onProgress func(ExportStatus)) (ExportStatus, error) {
	return m.StartFileExportWithShards(drv, req, nil, nil, onProgress)
}

// StartFileExportWithShards spawns a streaming export job supporting both physical tables and @logical_table fan-out.
func (m *ExportManager) StartFileExportWithShards(
	drv driver.DBDriver,
	req ExportRequest,
	rules []sharding.Rule,
	lookup sharding.TableLookup,
	onProgress func(ExportStatus),
) (ExportStatus, error) {
	return m.StartFileExportWithShardsContext(context.Background(), drv, req, rules, lookup, onProgress)
}

// StartFileExportWithShardsContext spawns a streaming export job preserving the locale from parentCtx.
func (m *ExportManager) StartFileExportWithShardsContext(
	parentCtx context.Context,
	drv driver.DBDriver,
	req ExportRequest,
	rules []sharding.Rule,
	lookup sharding.TableLookup,
	onProgress func(ExportStatus),
) (ExportStatus, error) {
	if req.OutputPath == "" {
		return ExportStatus{}, fmt.Errorf("outputPath is required")
	}
	if req.Format == "" {
		req.Format = ExportCSV
	}
	jobBaseCtx := i18n.WithLocale(context.Background(), i18n.FromContext(parentCtx))
	if _, _, err := prepareExportPlan(jobBaseCtx, drv, req, rules, lookup); err != nil {
		return ExportStatus{}, err
	}

	m.mu.Lock()
	m.pruneLocked()
	m.seq++
	jobID := fmt.Sprintf("exp-%d-%d", time.Now().Unix(), m.seq)
	ctx, cancel := context.WithCancel(jobBaseCtx)
	job := &exportJob{
		status: ExportStatus{
			JobID:      jobID,
			State:      "running",
			OutputPath: req.OutputPath,
		},
		cancel: cancel,
	}
	m.jobs[jobID] = job
	m.mu.Unlock()

	go func() {
		start := time.Now()
		tmpPath := req.OutputPath + ".part"
		f, err := os.Create(tmpPath)
		if err != nil {
			job.setError(err, start, onProgress)
			return
		}
		cw := &countingWriter{w: bufio.NewWriterSize(f, 256*1024)}
		rowsWritten, err := StreamExportWithShards(ctx, drv, req, rules, lookup, cw, nil, func(rows int64) {
			job.mu.Lock()
			job.status.RowsWritten = rows
			job.status.BytesWritten = cw.n
			job.status.ElapsedMs = time.Since(start).Milliseconds()
			st := job.status
			job.mu.Unlock()
			if onProgress != nil {
				onProgress(st)
			}
		})
		flushErr := cw.Flush()
		closeErr := f.Close()
		if err == nil && flushErr != nil {
			err = flushErr
		}
		if err == nil && closeErr != nil {
			err = closeErr
		}
		if err != nil {
			_ = os.Remove(tmpPath)
			if ctx.Err() != nil {
				job.mu.Lock()
				job.status.State = "cancelled"
				job.status.RowsWritten = rowsWritten
				job.status.BytesWritten = cw.n
				job.status.ElapsedMs = time.Since(start).Milliseconds()
				job.finishedAt = time.Now()
				st := job.status
				job.mu.Unlock()
				if onProgress != nil {
					onProgress(st)
				}
				return
			}
			job.setError(err, start, onProgress)
			return
		}
		if err := os.Rename(tmpPath, req.OutputPath); err != nil {
			_ = os.Remove(tmpPath)
			job.setError(err, start, onProgress)
			return
		}
		job.mu.Lock()
		job.status.State = "done"
		job.status.RowsWritten = rowsWritten
		job.status.BytesWritten = cw.n
		job.status.ElapsedMs = time.Since(start).Milliseconds()
		job.finishedAt = time.Now()
		st := job.status
		job.mu.Unlock()
		if onProgress != nil {
			onProgress(st)
		}
	}()

	return job.snapshot(), nil
}

// StartCustomFileExport runs a caller-supplied streaming writer under ExportManager tracking & cancellation.
func (m *ExportManager) StartCustomFileExport(
	outputPath string,
	streamFn func(ctx context.Context, w io.Writer, onProgress func(rows int64)) (int64, error),
	onProgress func(ExportStatus),
) (ExportStatus, error) {
	if strings.TrimSpace(outputPath) == "" {
		return ExportStatus{}, fmt.Errorf("outputPath is required")
	}
	if streamFn == nil {
		return ExportStatus{}, fmt.Errorf("stream function is required")
	}

	m.mu.Lock()
	m.pruneLocked()
	m.seq++
	jobID := fmt.Sprintf("exp-%d-%d", time.Now().Unix(), m.seq)
	ctx, cancel := context.WithCancel(context.Background())
	job := &exportJob{
		status: ExportStatus{
			JobID:      jobID,
			State:      "running",
			OutputPath: outputPath,
		},
		cancel: cancel,
	}
	m.jobs[jobID] = job
	m.mu.Unlock()

	go func() {
		start := time.Now()
		tmpPath := outputPath + ".part"
		f, err := os.Create(tmpPath)
		if err != nil {
			job.setError(err, start, onProgress)
			return
		}
		cw := &countingWriter{w: bufio.NewWriterSize(f, 256*1024)}
		rowsWritten, err := streamFn(ctx, cw, func(rows int64) {
			job.mu.Lock()
			job.status.RowsWritten = rows
			job.status.BytesWritten = cw.n
			job.status.ElapsedMs = time.Since(start).Milliseconds()
			st := job.status
			job.mu.Unlock()
			if onProgress != nil {
				onProgress(st)
			}
		})
		flushErr := cw.Flush()
		closeErr := f.Close()
		if err == nil && flushErr != nil {
			err = flushErr
		}
		if err == nil && closeErr != nil {
			err = closeErr
		}
		if err != nil {
			_ = os.Remove(tmpPath)
			if ctx.Err() != nil {
				job.mu.Lock()
				job.status.State = "cancelled"
				job.status.RowsWritten = rowsWritten
				job.status.BytesWritten = cw.n
				job.status.ElapsedMs = time.Since(start).Milliseconds()
				job.finishedAt = time.Now()
				st := job.status
				job.mu.Unlock()
				if onProgress != nil {
					onProgress(st)
				}
				return
			}
			job.setError(err, start, onProgress)
			return
		}
		if err := os.Rename(tmpPath, outputPath); err != nil {
			_ = os.Remove(tmpPath)
			job.setError(err, start, onProgress)
			return
		}
		job.mu.Lock()
		job.status.State = "done"
		job.status.RowsWritten = rowsWritten
		job.status.BytesWritten = cw.n
		job.status.ElapsedMs = time.Since(start).Milliseconds()
		job.finishedAt = time.Now()
		st := job.status
		job.mu.Unlock()
		if onProgress != nil {
			onProgress(st)
		}
	}()

	return job.snapshot(), nil
}

func (m *ExportManager) pruneLocked() {
	if len(m.jobs) <= 32 {
		return
	}
	cutoff := time.Now().Add(-1 * time.Hour)
	for id, j := range m.jobs {
		j.mu.RLock()
		done := j.status.State != "running" && !j.finishedAt.IsZero() && j.finishedAt.Before(cutoff)
		j.mu.RUnlock()
		if done {
			delete(m.jobs, id)
		}
	}
}

func (j *exportJob) setError(err error, start time.Time, onProgress func(ExportStatus)) {
	j.mu.Lock()
	j.status.State = "error"
	j.status.Error = err.Error()
	j.status.ElapsedMs = time.Since(start).Milliseconds()
	j.finishedAt = time.Now()
	st := j.status
	j.mu.Unlock()
	if onProgress != nil {
		onProgress(st)
	}
}

func (j *exportJob) snapshot() ExportStatus {
	j.mu.RLock()
	defer j.mu.RUnlock()
	return j.status
}

func (m *ExportManager) Status(jobID string) (ExportStatus, bool) {
	m.mu.RLock()
	j, ok := m.jobs[jobID]
	m.mu.RUnlock()
	if !ok {
		return ExportStatus{}, false
	}
	return j.snapshot(), true
}

func (m *ExportManager) Cancel(jobID string) bool {
	m.mu.RLock()
	j, ok := m.jobs[jobID]
	m.mu.RUnlock()
	if !ok {
		return false
	}
	j.cancel()
	return true
}

type countingWriter struct {
	w *bufio.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

func (c *countingWriter) Flush() error { return c.w.Flush() }

type exportShardTarget struct {
	shardName string
	sql       string
}

func prepareExportPlan(ctx context.Context, drv driver.DBDriver, req ExportRequest, rules []sharding.Rule, lookup sharding.TableLookup) (StatementMeta, []exportShardTarget, error) {
	cleanSQL := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(req.SQL), ";"))
	if cleanSQL == "" {
		return StatementMeta{}, nil, fmt.Errorf("%s", i18n.T(ctx, "executor.export_empty_sql"))
	}
	stmts := SplitStatementsWithDialect(cleanSQL, drv.Dialect())
	if len(stmts) != 1 {
		return StatementMeta{}, nil, fmt.Errorf("%s", i18n.T(ctx, "executor.export_single_select"))
	}
	meta := AnalyzeStatementWithDialect(stmts[0].Text, drv.Dialect())
	if meta.Kind != KindQuery {
		return StatementMeta{}, nil, fmt.Errorf("%s", i18n.T(ctx, "executor.export_readonly_only", meta.Head))
	}

	if meta.LogicalTable == "" {
		return meta, []exportShardTarget{{sql: cleanSQL}}, nil
	}

	var matchedRule *sharding.Rule
	for i := range rules {
		if "@"+rules[i].LogicalTable == meta.LogicalTable {
			matchedRule = &rules[i]
			break
		}
	}
	if matchedRule == nil {
		return StatementMeta{}, nil, fmt.Errorf("%s", i18n.T(ctx, "executor.export_shard_rule_missing", meta.LogicalTable))
	}
	effectiveParams := sharding.MergeParams(meta.ShardHint, sharding.ExtractParamsFromWhere(stmts[0].Text, *matchedRule))
	routeRes, err := sharding.ResolveRoute(ctx, *matchedRule, effectiveParams, lookup)
	if err != nil {
		return StatementMeta{}, nil, fmt.Errorf("%s: %w", i18n.T(ctx, "executor.export_route_failed"), err)
	}
	if len(routeRes.Tables) == 0 {
		return StatementMeta{}, nil, fmt.Errorf("%s", i18n.T(ctx, "executor.export_no_shards", meta.LogicalTable))
	}

	cleanNoHint := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(reHintStrip.ReplaceAllString(stmts[0].Text, "")), ";"))
	logicalRe := regexp.MustCompile(regexp.QuoteMeta(meta.LogicalTable) + `\b`)
	targets := make([]exportShardTarget, 0, len(routeRes.Tables))
	for _, tbl := range routeRes.Tables {
		targets = append(targets, exportShardTarget{
			shardName: tbl,
			sql:       logicalRe.ReplaceAllString(cleanNoHint, quoteIdent(drv.Dialect(), tbl)),
		})
	}
	return meta, targets, nil
}

// StreamQueryToWriter streams rows directly from drv to w in the requested format with O(1) memory.
func StreamQueryToWriter(ctx context.Context, drv driver.DBDriver, req ExportRequest, w io.Writer, onRows func(int64)) (int64, error) {
	return StreamExportWithShards(ctx, drv, req, nil, nil, w, nil, onRows)
}

// StreamExportWithShards enforces read-only query checks, supports @logical_table sequential fan-out streaming,
// invokes onStart only after the first query opens cleanly, and cancels server cursors early on MaxRows hit.
func StreamExportWithShards(
	ctx context.Context,
	drv driver.DBDriver,
	req ExportRequest,
	rules []sharding.Rule,
	lookup sharding.TableLookup,
	w io.Writer,
	onStart func(),
	onRows func(int64),
) (int64, error) {
	meta, targets, err := prepareExportPlan(ctx, drv, req, rules, lookup)
	if err != nil {
		return 0, err
	}
	if req.Format == "" {
		req.Format = ExportCSV
	}

	conn, backendID, err := drv.AcquireConn(ctx, req.Schema)
	if err != nil {
		return 0, err
	}
	defer conn.Close()

	var totalWritten int64
	started := false
	isLogical := meta.LogicalTable != ""

	var (
		csvW         *csv.Writer
		headerCols   []driver.ResultColumn
		insertPrefix string
		sqlBatch     []string
		batchSize    int
	)

	initOutput := func(baseCols []driver.ResultColumn) error {
		started = true
		if onStart != nil {
			onStart()
		}
		if isLogical {
			headerCols = make([]driver.ResultColumn, 0, len(baseCols)+1)
			headerCols = append(headerCols, driver.ResultColumn{
				Name:       "_shard_table",
				Kind:       driver.CellString,
				Type:       "varchar",
				Provenance: true,
			})
			headerCols = append(headerCols, baseCols...)
		} else {
			headerCols = baseCols
		}
		driver.DeduplicateColumnNames(headerCols)

		switch req.Format {
		case ExportCSV:
			if req.IncludeBOM {
				if _, err := w.Write([]byte{0xEF, 0xBB, 0xBF}); err != nil {
					return err
				}
			}
			csvW = csv.NewWriter(w)
			hdr := make([]string, len(headerCols))
			for i, c := range headerCols {
				hdr[i] = c.Name
			}
			return csvW.Write(hdr)
		case ExportJSON:
			_, err := io.WriteString(w, "[\n")
			return err
		case ExportSQL:
			tblName := req.TableName
			if tblName == "" {
				tblName = "exported_table"
			}
			batchSize = req.SQLBatchSize
			if batchSize <= 0 {
				batchSize = 100
			}
			colHdrSQL := make([]string, len(headerCols))
			for i, c := range headerCols {
				colHdrSQL[i] = quoteIdent(drv.Dialect(), c.Name)
			}
			insertPrefix = fmt.Sprintf("INSERT INTO %s (%s) VALUES\n", quoteIdent(drv.Dialect(), tblName), strings.Join(colHdrSQL, ", "))
			sqlBatch = make([]string, 0, batchSize)
		}
		return nil
	}

	flushSQLBatch := func() error {
		if len(sqlBatch) == 0 {
			return nil
		}
		if _, err := io.WriteString(w, insertPrefix+strings.Join(sqlBatch, ",\n")+";\n"); err != nil {
			return err
		}
		sqlBatch = sqlBatch[:0]
		return nil
	}

	for _, target := range targets {
		if ctx.Err() != nil {
			return totalWritten, ctx.Err()
		}
		if req.MaxRows > 0 && totalWritten >= req.MaxRows {
			break
		}

		qCtx, cancelQuery := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			select {
			case <-qCtx.Done():
				cctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				_ = drv.CancelQuery(cctx, backendID)
				cancel()
			case <-done:
			}
		}()

		rows, err := conn.QueryContext(qCtx, target.sql)
		if err != nil {
			cancelQuery()
			close(done)
			return totalWritten, err
		}

		colNames, err := rows.Columns()
		if err != nil {
			_ = rows.Close()
			cancelQuery()
			close(done)
			return totalWritten, err
		}
		colTypes, _ := rows.ColumnTypes()
		baseCols := make([]driver.ResultColumn, len(colNames))
		for i, name := range colNames {
			dbType := ""
			if i < len(colTypes) && colTypes[i] != nil {
				dbType = colTypes[i].DatabaseTypeName()
			}
			baseCols[i] = driver.ClassifyColumnType(name, dbType)
		}

		if !started {
			if err := initOutput(baseCols); err != nil {
				_ = rows.Close()
				cancelQuery()
				close(done)
				return totalWritten, err
			}
		}

		rawVals := make([]any, len(baseCols))
		ptrs := make([]any, len(baseCols))
		for i := range rawVals {
			ptrs[i] = &rawVals[i]
		}

		hitMax := false
		for rows.Next() {
			if ctx.Err() != nil {
				_ = rows.Close()
				cancelQuery()
				close(done)
				return totalWritten, ctx.Err()
			}
			if req.MaxRows > 0 && totalWritten >= req.MaxRows {
				hitMax = true
				break
			}
			if err := rows.Scan(ptrs...); err != nil {
				_ = rows.Close()
				cancelQuery()
				close(done)
				return totalWritten, err
			}

			rowVals := rawVals
			if isLogical {
				rowVals = make([]any, len(baseCols)+1)
				rowVals[0] = target.shardName
				copy(rowVals[1:], rawVals)
			}

			switch req.Format {
			case ExportCSV:
				rec := make([]string, len(headerCols))
				for i := range headerCols {
					rec[i] = exportCellText(rowVals[i])
				}
				if err := csvW.Write(rec); err != nil {
					_ = rows.Close()
					cancelQuery()
					close(done)
					return totalWritten, err
				}
			case ExportJSONL, ExportJSON:
				obj := make(map[string]any, len(headerCols))
				for i, c := range headerCols {
					obj[c.Name] = exportCellJSON(rowVals[i])
				}
				line, err := json.Marshal(obj)
				if err != nil {
					_ = rows.Close()
					cancelQuery()
					close(done)
					return totalWritten, err
				}
				if req.Format == ExportJSON && totalWritten > 0 {
					if _, err := io.WriteString(w, ",\n"); err != nil {
						_ = rows.Close()
						cancelQuery()
						close(done)
						return totalWritten, err
					}
				}
				if _, err := w.Write(line); err != nil {
					_ = rows.Close()
					cancelQuery()
					close(done)
					return totalWritten, err
				}
				if _, err := io.WriteString(w, "\n"); err != nil {
					_ = rows.Close()
					cancelQuery()
					close(done)
					return totalWritten, err
				}
			case ExportSQL:
				vals := make([]string, len(headerCols))
				for i, c := range headerCols {
					vals[i] = formatLiteral(drv.Dialect(), exportCellJSON(rowVals[i]), c.RawNumeric)
				}
				sqlBatch = append(sqlBatch, "  ("+strings.Join(vals, ", ")+")")
				if len(sqlBatch) >= batchSize {
					if err := flushSQLBatch(); err != nil {
						_ = rows.Close()
						cancelQuery()
						close(done)
						return totalWritten, err
					}
				}
			}

			totalWritten++
			if onRows != nil && totalWritten%2000 == 0 {
				onRows(totalWritten)
			}
		}

		// Cancel server cursor BEFORE rows.Close() when stopping early on MaxRows so Close doesn't drain GBs.
		if hitMax {
			cancelQuery()
		}
		_ = rows.Close()
		if !hitMax {
			if rerr := rows.Err(); rerr != nil {
				cancelQuery()
				close(done)
				return totalWritten, rerr
			}
		}
		cancelQuery()
		close(done)
	}

	switch req.Format {
	case ExportCSV:
		if csvW != nil {
			csvW.Flush()
			if err := csvW.Error(); err != nil {
				return totalWritten, err
			}
		}
	case ExportJSON:
		if _, err := io.WriteString(w, "]\n"); err != nil {
			return totalWritten, err
		}
	case ExportSQL:
		if err := flushSQLBatch(); err != nil {
			return totalWritten, err
		}
	}
	if onRows != nil {
		onRows(totalWritten)
	}
	return totalWritten, nil
}

// WriteStreamRows formats a live *sql.Rows cursor directly to w (also unit-testable with SQLite rows).
func WriteStreamRows(ctx context.Context, rows interface {
	Next() bool
	Scan(dest ...any) error
	Err() error
}, cols []driver.ResultColumn, dialect driver.Dialect, req ExportRequest, w io.Writer, onRows func(int64)) (int64, error) {
	driver.DeduplicateColumnNames(cols)
	rawVals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range rawVals {
		ptrs[i] = &rawVals[i]
	}

	var csvW *csv.Writer
	switch req.Format {
	case ExportCSV:
		if req.IncludeBOM {
			if _, err := w.Write([]byte{0xEF, 0xBB, 0xBF}); err != nil {
				return 0, err
			}
		}
		csvW = csv.NewWriter(w)
		header := make([]string, len(cols))
		for i, c := range cols {
			header[i] = c.Name
		}
		if err := csvW.Write(header); err != nil {
			return 0, err
		}
	case ExportJSON:
		if _, err := io.WriteString(w, "[\n"); err != nil {
			return 0, err
		}
	}

	tableName := req.TableName
	if tableName == "" {
		tableName = "exported_table"
	}
	batchSize := req.SQLBatchSize
	if batchSize <= 0 {
		batchSize = 100
	}
	colHeaderSQL := make([]string, len(cols))
	for i, c := range cols {
		colHeaderSQL[i] = quoteIdent(dialect, c.Name)
	}
	insertPrefix := fmt.Sprintf("INSERT INTO %s (%s) VALUES\n", quoteIdent(dialect, tableName), strings.Join(colHeaderSQL, ", "))
	sqlBatch := make([]string, 0, batchSize)

	flushSQLBatch := func() error {
		if len(sqlBatch) == 0 {
			return nil
		}
		if _, err := io.WriteString(w, insertPrefix+strings.Join(sqlBatch, ",\n")+";\n"); err != nil {
			return err
		}
		sqlBatch = sqlBatch[:0]
		return nil
	}

	var written int64
	for rows.Next() {
		if ctx.Err() != nil {
			return written, ctx.Err()
		}
		if req.MaxRows > 0 && written >= req.MaxRows {
			break
		}
		if err := rows.Scan(ptrs...); err != nil {
			return written, err
		}

		switch req.Format {
		case ExportCSV:
			rec := make([]string, len(cols))
			for i := range cols {
				rec[i] = exportCellText(rawVals[i])
			}
			if err := csvW.Write(rec); err != nil {
				return written, err
			}
		case ExportJSONL, ExportJSON:
			obj := make(map[string]any, len(cols))
			for i, c := range cols {
				obj[c.Name] = exportCellJSON(rawVals[i])
			}
			line, err := json.Marshal(obj)
			if err != nil {
				return written, err
			}
			if req.Format == ExportJSON && written > 0 {
				if _, err := io.WriteString(w, ",\n"); err != nil {
					return written, err
				}
			}
			if _, err := w.Write(line); err != nil {
				return written, err
			}
			if _, err := io.WriteString(w, "\n"); err != nil {
				return written, err
			}
		case ExportSQL:
			vals := make([]string, len(cols))
			for i, c := range cols {
				vals[i] = formatLiteral(dialect, exportCellJSON(rawVals[i]), c.RawNumeric)
			}
			sqlBatch = append(sqlBatch, "  ("+strings.Join(vals, ", ")+")")
			if len(sqlBatch) >= batchSize {
				if err := flushSQLBatch(); err != nil {
					return written, err
				}
			}
		}

		written++
		if onRows != nil && written%2000 == 0 {
			onRows(written)
		}
	}
	if err := rows.Err(); err != nil {
		return written, err
	}

	switch req.Format {
	case ExportCSV:
		csvW.Flush()
		if err := csvW.Error(); err != nil {
			return written, err
		}
	case ExportJSON:
		if _, err := io.WriteString(w, "]\n"); err != nil {
			return written, err
		}
	case ExportSQL:
		if err := flushSQLBatch(); err != nil {
			return written, err
		}
	}
	if onRows != nil {
		onRows(written)
	}
	return written, nil
}

func exportCellText(v any) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case []byte:
		return string(x)
	case time.Time:
		if x.Nanosecond() > 0 {
			return x.Format("2006-01-02 15:04:05.999999")
		}
		return x.Format("2006-01-02 15:04:05")
	default:
		return fmt.Sprintf("%v", x)
	}
}

func exportCellJSON(v any) any {
	if v == nil {
		return nil
	}
	switch x := v.(type) {
	case []byte:
		return string(x)
	case time.Time:
		if x.Nanosecond() > 0 {
			return x.Format("2006-01-02 15:04:05.999999")
		}
		return x.Format("2006-01-02 15:04:05")
	default:
		return x
	}
}
