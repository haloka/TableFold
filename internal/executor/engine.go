package executor

import (
	"context"
	"database/sql"
	sqlDriver "database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/i18n"
	"github.com/haloka/TableFold/internal/sharding"
)

// ErrReadOnly indicates a write or DDL attempt against a read-only connection.
var ErrReadOnly = errors.New("read-only connection")

// ErrGuardRejected indicates an execution attempt blocked by safety preflight/circuit-breaker rules.
var ErrGuardRejected = errors.New("guard rejected")

// Message mirrors frontend types.ts Message.
type Message struct {
	ID         string `json:"id"`
	Time       string `json:"time"`
	Level      string `json:"level"` // "ok" | "warn" | "error" | "info"
	Text       string `json:"text"`
	Code       string `json:"code,omitempty"`
	Rejected   bool   `json:"rejected,omitempty"`
	Line       *int   `json:"line,omitempty"`
	Suggestion string `json:"suggestion,omitempty"`
	PlanLink   bool   `json:"planLink,omitempty"`
}

// KeysetCursor captures server-side cursor context for zero-OFFSET pagination.
type KeysetCursor struct {
	ConnID         string   `json:"connId"`
	Schema         string   `json:"schema"`
	Table          string   `json:"table"`
	BaseSQL        string   `json:"baseSql"`
	KeyCol         string   `json:"keyCol"`
	KeyRawNum      bool     `json:"keyRawNum"`
	LastVal        any      `json:"lastVal"`
	Desc           bool     `json:"desc"`
	PageSize       int      `json:"pageSize"`
	Shards         []string `json:"shards,omitempty"`
	LogicalKey     string   `json:"logicalKey,omitempty"`
	MongoSkip      int      `json:"mongoSkip,omitempty"`
	MongoSortEJSON string   `json:"mongoSortEjson,omitempty"`
	RedisCursor    string   `json:"redisCursor,omitempty"`
}

// RedisKeyMeta captures single-key metadata for Redis Key Value Viewer headers & inline editors.
type RedisKeyMeta struct {
	Key         string `json:"key"`
	KeyBase64   string `json:"keyBase64,omitempty"`
	Type        string `json:"type"`
	PTTLms      int64  `json:"pttlMs"`
	Encoding    string `json:"encoding,omitempty"`
	Length      int64  `json:"length,omitempty"`
	MemoryBytes int64  `json:"memoryBytes,omitempty"`
	Slot        uint16 `json:"slot"`
}

// ResultSet mirrors frontend types.ts ResultSet with lossless columns and Keyset cursor.
type ResultSet struct {
	ID             string                `json:"id"`
	Title          string                `json:"title"`
	StmtIndex      int                   `json:"stmtIndex"`
	StmtLine       int                   `json:"stmtLine"`
	Columns        []driver.ResultColumn `json:"columns"`
	Rows           []map[string]any      `json:"rows"`
	HasMore        bool                  `json:"hasMore"`
	KeysetColumn   string                `json:"keysetColumn,omitempty"`
	KeysetDesc     bool                  `json:"keysetDesc,omitempty"`
	EstimatedTotal *int64                `json:"estimatedTotal,omitempty"`
	SourceTable        string                `json:"sourceTable,omitempty"`
	SourceDB           string                `json:"sourceDb,omitempty"`
	MongoOp            string                `json:"mongoOp,omitempty"`
	MongoHasProjection bool                  `json:"mongoHasProjection,omitempty"`
	Editable           bool                  `json:"editable"`
	PrimaryKeys    []string              `json:"primaryKeys"`
	UniqueKeys     [][]string            `json:"uniqueKeys"`
	ShardsHit      int                   `json:"shardsHit,omitempty"`
	DurationMs     int64                 `json:"durationMs"`
	Cursor         *KeysetCursor         `json:"cursor,omitempty"`
	DocsEJSON      []string              `json:"docsEjson,omitempty"`
	RedisKey       *RedisKeyMeta         `json:"redisKey,omitempty"`
}

// ExecRequest describes a query script execution request from the UI.
type ExecRequest struct {
	RunID         string `json:"runId"`
	TabID         string `json:"tabId"`
	ConnID        string `json:"connId"`
	Schema        string `json:"schema"`
	SQL           string `json:"sql"`
	Limit         int    `json:"limit"`
	TxMode        string `json:"txMode"` // "auto" | "manual"
	IncludePlan   bool   `json:"includePlan"`
	Concurrency   int    `json:"concurrency"`
	ConfirmFanout bool   `json:"confirmFanout"`
}

// ExecOutcome mirrors frontend types.ts ExecOutcome.
type ExecOutcome struct {
	ResultSets         []ResultSet     `json:"resultSets"`
	Messages           []Message       `json:"messages"`
	Plan               *PlanResult     `json:"plan,omitempty"`
	DurationMs         int64           `json:"durationMs"`
	RowsTotal          int             `json:"rowsTotal"`
	Cancelled          bool            `json:"cancelled,omitempty"`
	NeedsFanoutConfirm bool            `json:"needsFanoutConfirm,omitempty"`
	FanoutCount        int             `json:"fanoutCount,omitempty"`
	TxStatus           driver.TxStatus `json:"txStatus"`
}

// ---------- Active Query Registry (KILL QUERY / pg_cancel_backend) ----------

type activeBackend struct {
	drv       driver.DBDriver
	backendID int64
}

type activeRun struct {
	cancel   context.CancelFunc
	backends []activeBackend
	hooks    []func(context.Context)
}

type ActiveQueryRegistry struct {
	mu   sync.Mutex
	runs map[string]*activeRun
}

func NewActiveQueryRegistry() *ActiveQueryRegistry {
	return &ActiveQueryRegistry{runs: map[string]*activeRun{}}
}

func (r *ActiveQueryRegistry) Register(runID string, cancel context.CancelFunc) {
	r.mu.Lock()
	r.runs[runID] = &activeRun{cancel: cancel}
	r.mu.Unlock()
}

func (r *ActiveQueryRegistry) AddBackend(runID string, drv driver.DBDriver, backendID int64) {
	if backendID <= 0 {
		return
	}
	r.mu.Lock()
	if ar, ok := r.runs[runID]; ok {
		ar.backends = append(ar.backends, activeBackend{drv: drv, backendID: backendID})
	}
	r.mu.Unlock()
}

// AddCancelHook attaches an engine-specific cancellation callback (e.g. MongoDB killOp by comment).
func (r *ActiveQueryRegistry) AddCancelHook(runID string, fn func(ctx context.Context)) {
	if fn == nil {
		return
	}
	r.mu.Lock()
	if ar, ok := r.runs[runID]; ok {
		ar.hooks = append(ar.hooks, fn)
	}
	r.mu.Unlock()
}

func (r *ActiveQueryRegistry) Unregister(runID string) {
	r.mu.Lock()
	delete(r.runs, runID)
	r.mu.Unlock()
}

// Cancel terminates the Go context and immediately sends KILL QUERY / pg_cancel_backend to all active backends.
func (r *ActiveQueryRegistry) Cancel(runID string) []int64 {
	r.mu.Lock()
	ar := r.runs[runID]
	var backends []activeBackend
	var hooks []func(context.Context)
	if ar != nil {
		backends = append(backends, ar.backends...)
		hooks = append(hooks, ar.hooks...)
	}
	r.mu.Unlock()

	if ar == nil {
		return nil
	}
	ar.cancel()

	var killed []int64
	for _, b := range backends {
		cctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = b.drv.CancelQuery(cctx, b.backendID)
		cancel()
		killed = append(killed, b.backendID)
	}
	for _, fn := range hooks {
		cctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		fn(cctx)
		cancel()
	}
	return killed
}

// ---------- Execution Engine ----------

type SchemaProvider func(ctx context.Context, schema, table string) (*driver.TableDetail, error)

type Engine struct {
	manager  *driver.Manager
	registry *ActiveQueryRegistry
}

func NewEngine(manager *driver.Manager) *Engine {
	return &Engine{
		manager:  manager,
		registry: NewActiveQueryRegistry(),
	}
}

func (e *Engine) CancelRun(runID string) []int64 {
	return e.registry.Cancel(runID)
}

func (e *Engine) Registry() *ActiveQueryRegistry {
	return e.registry
}

// ExecuteScript runs one or more SQL statements safely with read-only & PROD guards, fan-out routing, and Keyset cursors.
func (e *Engine) ExecuteScript(
	parentCtx context.Context,
	req ExecRequest,
	drv driver.DBDriver,
	rules []sharding.Rule,
	lookup sharding.TableLookup,
	schemaFn SchemaProvider,
) ExecOutcome {
	outcome := ExecOutcome{
		ResultSets: []ResultSet{},
		Messages:   []Message{},
		TxStatus:   e.manager.TabTxStatus(req.TabID),
	}

	dialect := drv.Dialect()
	stmts := SplitStatementsWithDialect(req.SQL, dialect)
	if len(stmts) == 0 {
		outcome.Messages = append(outcome.Messages, makeMsg("info", i18n.T(parentCtx, "executor.no_statements"), 1))
		return outcome
	}

	profile := drv.Profile()
	ruleMap := map[string]sharding.Rule{}
	for _, r := range rules {
		ruleMap["@"+r.LogicalTable] = r
	}

	type preflightPlan struct {
		meta  StatementMeta
		route sharding.RouteResult
	}
	plans := make([]preflightPlan, len(stmts))

	// Whole-batch lexical + routing preflight BEFORE executing any statement:
	// blocks read-only violations, PROD unbounded writes, missing shard rules, and manual-tx shard writes.
	var batchErrs []Message
	confirmNeededIdx := -1
	confirmFanoutCount := 0

	for idx, s := range stmts {
		meta := AnalyzeStatementWithDialect(s.Text, dialect)
		plans[idx].meta = meta

		if profile.ReadOnly && (meta.Kind == KindWrite || meta.Kind == KindDDL || meta.IsMutatingPragma) {
			m := makeMsg("error", i18n.T(parentCtx, "executor.read_only_blocked", s.Index+1, s.StartLine, meta.Head), s.StartLine)
			m.Rejected = true
			m.Code = "ERR_READ_ONLY"
			batchErrs = append(batchErrs, m)
		}
		if profile.Env == driver.EnvProd && !profile.ReadOnly && meta.IsUnboundedWrite {
			m := makeMsg("error", i18n.T(parentCtx, "executor.prod_unbounded_blocked", s.Index+1, s.StartLine, meta.Head), s.StartLine)
			m.Rejected = true
			m.Code = "ERR_PROD_UNBOUNDED_WRITE"
			batchErrs = append(batchErrs, m)
		}
		if meta.LogicalTable != "" {
			if req.TxMode == "manual" && meta.Kind != KindQuery {
				m := makeMsg("error", i18n.T(parentCtx, "executor.shard_write_manual_tx", s.Index+1, s.StartLine), s.StartLine)
				m.Rejected = true
				batchErrs = append(batchErrs, m)
				continue
			}
			rule, ok := ruleMap[meta.LogicalTable]
			if !ok {
				m := makeMsg("error", i18n.T(parentCtx, "executor.shard_rule_missing", s.Index+1, s.StartLine, meta.LogicalTable), s.StartLine)
				m.Rejected = true
				batchErrs = append(batchErrs, m)
				continue
			}
			effectiveParams := sharding.MergeParams(meta.ShardHint, sharding.ExtractParamsFromWhere(s.Text, rule))
			routeRes, err := sharding.ResolveRoute(parentCtx, rule, effectiveParams, lookup)
			if err != nil {
				batchErrs = append(batchErrs, makeMsg("error", i18n.T(parentCtx, "executor.route_failed", s.Index+1, err), s.StartLine))
				continue
			}
			plans[idx].route = routeRes
			if routeRes.HitCount > 64 && !req.ConfirmFanout && confirmNeededIdx < 0 {
				confirmNeededIdx = idx
				confirmFanoutCount = routeRes.HitCount
			}
		}
	}
	if len(batchErrs) > 0 {
		outcome.Messages = append(batchErrs, makeMsg("info", i18n.T(parentCtx, "executor.batch_aborted", len(stmts)), 0))
		return outcome
	}
	if confirmNeededIdx >= 0 {
		s := stmts[confirmNeededIdx]
		outcome.NeedsFanoutConfirm = true
		outcome.FanoutCount = confirmFanoutCount
		outcome.Messages = append(outcome.Messages, makeMsg("warn", i18n.T(parentCtx, "executor.fanout_confirm", s.Index+1, confirmFanoutCount), s.StartLine))
		return outcome
	}

	runID := req.RunID
	if runID == "" {
		runID = fmt.Sprintf("run-%d", time.Now().UnixNano())
	}
	ctx, cancel := context.WithCancel(parentCtx)
	e.registry.Register(runID, cancel)
	defer func() {
		cancel()
		e.registry.Unregister(runID)
	}()

	// Lazily acquired shared connection for non-fanout auto-commit scripts so SET @var / USE schema span statements.
	// If any statement mutates session state (SET/USE/LOCK/PREPARE/TEMPORARY/Other), discard connection before returning to pool.
	var scriptConn *sql.Conn
	taintConn := false
	defer func() {
		if scriptConn != nil {
			if taintConn {
				_ = scriptConn.Raw(func(any) error { return sqlDriver.ErrBadConn })
			}
			_ = scriptConn.Close()
		}
	}()

	totalStart := time.Now()
	for idx, s := range stmts {
		if ctx.Err() != nil {
			outcome.Cancelled = true
			break
		}
		meta := plans[idx].meta

		// Logical sharded table query/write (@logical_table)
		if meta.LogicalTable != "" {
			routeRes := plans[idx].route
			if !routeRes.Complete {
				outcome.Messages = append(outcome.Messages, makeMsg("warn", i18n.T(ctx, "executor.fanout_partial_params", s.Index+1, meta.LogicalTable, routeRes.HitCount), s.StartLine))
			}

			rs, msgs, err := e.ExecuteFanout(ctx, runID, drv, req.Schema, s, meta, routeRes.Tables, req.Limit, req.Concurrency)
			if err != nil {
				if ctx.Err() != nil {
					outcome.Cancelled = true
					break
				}
				outcome.Messages = append(outcome.Messages, makeMsg("error", i18n.T(ctx, "executor.fanout_failed", s.Index+1, err), s.StartLine))
				break
			}
			outcome.Messages = append(outcome.Messages, msgs...)
			if rs != nil {
				if schemaFn != nil && len(routeRes.Tables) > 0 {
					if det, derr := schemaFn(ctx, req.Schema, routeRes.Tables[0]); derr == nil && det != nil {
						if det.PrimaryKeys != nil {
							rs.PrimaryKeys = det.PrimaryKeys
						}
						if det.UniqueKeys != nil {
							rs.UniqueKeys = det.UniqueKeys
						}
						markPKColumns(rs.Columns, det.PrimaryKeys)
					}
				}
				outcome.ResultSets = append(outcome.ResultSets, *rs)
				outcome.RowsTotal += len(rs.Rows)
			}
			if req.IncludePlan && outcome.Plan == nil && meta.Kind == KindQuery && len(routeRes.Tables) > 0 {
				repSQL := strings.TrimSpace(reHintStrip.ReplaceAllString(s.Text, ""))
				repSQL = strings.TrimSpace(strings.TrimSuffix(repSQL, ";"))
				repSQL = strings.ReplaceAll(repSQL, meta.LogicalTable, quoteIdent(dialect, routeRes.Tables[0]))
				if req.Limit > 0 && !meta.HasLimit && meta.Head == "SELECT" && !hasTrailingLockClause(repSQL, dialect) {
					repSQL = fmt.Sprintf("%s\nLIMIT %d", repSQL, req.Limit+1)
				}
				if p, perr := ExplainStatement(ctx, drv, req.Schema, i18n.T(ctx, "executor.stmt_line_label", s.Index+1, s.StartLine), repSQL, routeRes.Tables[0], len(routeRes.Tables), routeRes.Tables, "analyze"); perr == nil {
					outcome.Plan = p
				}
			}
			continue
		}

		// Standard physical table / arbitrary SQL execution
		var det *driver.TableDetail
		singleTable := len(meta.ReferencedTables) == 1 && !meta.HasJoin && !meta.HasGroupBy && !meta.HasDistinct && !meta.HasSubquery
		if meta.Kind == KindQuery && meta.Head == "SELECT" && singleTable && schemaFn != nil {
			if d, derr := schemaFn(ctx, req.Schema, meta.ReferencedTables[0]); derr == nil && d != nil {
				det = d
			}
		}

		var (
			rs       *ResultSet
			msg      *Message
			execSQL  string
			affected int64
			stop     bool
		)

		if req.TxMode == "manual" {
			sess, err := e.manager.EnsureTabTx(ctx, req.TabID, drv, req.Schema)
			if err != nil {
				m := makeMsg("error", i18n.T(ctx, "executor.begin_manual_tx_failed", err), s.StartLine)
				outcome.Messages = append(outcome.Messages, m)
				break
			}
			e.registry.AddBackend(runID, drv, sess.BackendID)
			if lockErr := sess.WithLockContext(ctx, func(conn *sql.Conn, _ int64) error {
				if ctx.Err() != nil {
					stop = true
					return nil
				}
				rs, msg, execSQL, affected, stop = e.execSingleStatement(ctx, conn, req, dialect, s, meta, det)
				return nil
			}); lockErr != nil {
				outcome.Messages = append(outcome.Messages, makeMsg("error", lockErr.Error(), s.StartLine))
				break
			}
		} else {
			if scriptConn == nil {
				conn, backendID, err := drv.AcquireConn(ctx, req.Schema)
				if err != nil {
					m := makeMsg("error", i18n.T(ctx, "executor.acquire_conn_failed", err), s.StartLine)
					outcome.Messages = append(outcome.Messages, m)
					break
				}
				scriptConn = conn
				e.registry.AddBackend(runID, drv, backendID)
			}
			if isSessionTaintStatement(meta, s.Text) {
				taintConn = true
			}
			rs, msg, execSQL, affected, stop = e.execSingleStatement(ctx, scriptConn, req, dialect, s, meta, det)
		}

		if msg != nil {
			outcome.Messages = append(outcome.Messages, *msg)
		}
		if rs != nil {
			outcome.ResultSets = append(outcome.ResultSets, *rs)
			outcome.RowsTotal += len(rs.Rows)
		} else if affected > 0 {
			outcome.RowsTotal += int(affected)
		}
		if stop {
			if ctx.Err() != nil {
				outcome.Cancelled = true
			}
			break
		}
		if req.IncludePlan && outcome.Plan == nil && meta.Kind == KindQuery && len(meta.ReferencedTables) > 0 {
			planSQL := execSQL
			if planSQL == "" {
				planSQL = s.Text
			}
			if p, perr := ExplainStatement(ctx, drv, req.Schema, i18n.T(ctx, "executor.stmt_line_label", s.Index+1, s.StartLine), planSQL, meta.ReferencedTables[0], 1, nil, "analyze"); perr == nil {
				outcome.Plan = p
			}
		}
	}

	if outcome.Cancelled {
		cancelMsg := i18n.T(parentCtx, "executor.cancelled_mysql")
		if dialect == driver.DialectPostgres {
			cancelMsg = i18n.T(parentCtx, "executor.cancelled_postgres")
		} else if dialect == driver.DialectSQLite {
			cancelMsg = i18n.T(parentCtx, "executor.cancelled_sqlite")
		}
		outcome.Messages = append(outcome.Messages, makeMsg("warn", cancelMsg, 0))
	}

	outcome.DurationMs = time.Since(totalStart).Milliseconds()
	outcome.TxStatus = e.manager.TabTxStatus(req.TabID)
	return outcome
}

func (e *Engine) execSingleStatement(
	ctx context.Context,
	conn *sql.Conn,
	req ExecRequest,
	dialect driver.Dialect,
	s Statement,
	meta StatementMeta,
	det *driver.TableDetail,
) (*ResultSet, *Message, string, int64, bool) {
	start := time.Now()
	cleanSQL := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s.Text), ";"))

	if meta.Kind == KindQuery {
		execSQL := cleanSQL
		maxRows := req.Limit
		singleTable := len(meta.ReferencedTables) == 1 && !meta.HasJoin && !meta.HasGroupBy && !meta.HasDistinct && !meta.HasSubquery
		injectedPKOrder := false

		if meta.Head == "SELECT" && !hasTrailingLockClause(cleanSQL, dialect) {
			hasOrderOrLimit := FindTrailingOrderOrLimitOffset(cleanSQL, dialect) >= 0
			if singleTable && !meta.HasLimit && !meta.HasOffset && !hasOrderOrLimit && det != nil && len(det.PrimaryKeys) == 1 {
				execSQL = fmt.Sprintf("%s\nORDER BY %s ASC", execSQL, quoteIdent(dialect, det.PrimaryKeys[0]))
				injectedPKOrder = true
			}
			if maxRows > 0 && !meta.HasLimit {
				execSQL = fmt.Sprintf("%s\nLIMIT %d", execSQL, maxRows+1)
			}
		}

		sqlRows, err := conn.QueryContext(ctx, execSQL)
		if err != nil {
			m := makeMsg("error", i18n.T(ctx, "executor.stmt_error", s.Index+1, s.StartLine, err), s.StartLine)
			return nil, &m, execSQL, 0, true
		}
		var declaredTypes map[string]string
		if det != nil && len(det.Columns) > 0 {
			declaredTypes = make(map[string]string, len(det.Columns))
			for _, col := range det.Columns {
				declaredTypes[col.Name] = col.Type
			}
		}
		cols, data, hasMore, err := driver.DecodeRowsWithOptions(sqlRows, maxRows, driver.DecodeOptions{
			Dialect:         dialect,
			EnableEnvelopes: dialect == driver.DialectSQLite,
			DeclaredTypes:   declaredTypes,
		})
		_ = sqlRows.Close()
		if err != nil {
			m := makeMsg("error", i18n.T(ctx, "executor.read_rows_failed", err), s.StartLine)
			return nil, &m, execSQL, 0, true
		}

		if cols == nil {
			cols = []driver.ResultColumn{}
		}
		if data == nil {
			data = []map[string]any{}
		}
		elapsed := time.Since(start).Milliseconds()
		rs := &ResultSet{
			ID:          fmt.Sprintf("rs-%d-%d", time.Now().UnixNano(), s.Index),
			Title:       i18n.T(ctx, "executor.result_title", s.Index+1),
			StmtIndex:   s.Index,
			StmtLine:    s.StartLine,
			Columns:     cols,
			Rows:        data,
			HasMore:     hasMore,
			Editable:    false,
			PrimaryKeys: []string{},
			UniqueKeys:  [][]string{},
			ShardsHit:   1,
			DurationMs:  elapsed,
		}

		// Enrich single-table queries with PK/UK metadata and Keyset cursor eligibility.
		if singleTable && meta.Head == "SELECT" {
			tbl := meta.ReferencedTables[0]
			rs.SourceTable = tbl
			rs.Editable = true
			if det != nil {
				if det.PrimaryKeys != nil {
					rs.PrimaryKeys = det.PrimaryKeys
				}
				if det.UniqueKeys != nil {
					rs.UniqueKeys = det.UniqueKeys
				}
				if det.EstimatedRow > 0 {
					est := det.EstimatedRow
					rs.EstimatedTotal = &est
				}
				markPKColumns(rs.Columns, det.PrimaryKeys)

				// Set up true Keyset pagination cursor if strictly ordered by single PK and rows exist.
				if len(det.PrimaryKeys) == 1 && len(data) > 0 && !meta.HasOffset {
					pk := det.PrimaryKeys[0]
					ordCol, ordDesc, singleOrd := ExtractSingleTopLevelOrderBy(cleanSQL, dialect)
					if injectedPKOrder || (singleOrd && strings.EqualFold(ordCol, pk)) {
						if injectedPKOrder {
							ordDesc = false
						}
						if lastVal, ok := data[len(data)-1][pk]; ok && lastVal != nil {
							unwrappedLast := driver.UnwrapCellValue(lastVal)
							rs.KeysetColumn = pk
							rs.KeysetDesc = ordDesc
							pkRaw := false
							for _, c := range rs.Columns {
								if c.Name == pk {
									pkRaw = c.RawNumeric
									break
								}
							}
							rs.Cursor = &KeysetCursor{
								ConnID:    req.ConnID,
								Schema:    req.Schema,
								Table:     tbl,
								BaseSQL:   cleanSQL,
								KeyCol:    pk,
								KeyRawNum: pkRaw,
								LastVal:   unwrappedLast,
								Desc:      ordDesc,
								PageSize:  max(req.Limit, 200),
							}
						}
					}
				}
			}
		}

		m := makeMsg("ok", i18n.T(ctx, "executor.query_ok", s.Index+1, s.StartLine, len(data), elapsed), s.StartLine)
		return rs, &m, execSQL, 0, false
	}

	// Write / DDL / Other statement
	res, err := conn.ExecContext(ctx, cleanSQL)
	if err != nil {
		m := makeMsg("error", i18n.T(ctx, "executor.stmt_error", s.Index+1, s.StartLine, err), s.StartLine)
		return nil, &m, cleanSQL, 0, true
	}
	affected, _ := res.RowsAffected()
	if affected < 0 {
		affected = 0
	}
	elapsed := time.Since(start).Milliseconds()
	text := i18n.T(ctx, "executor.dml_ok", s.Index+1, s.StartLine, meta.Head, affected, elapsed)
	if meta.Kind == KindDDL {
		text = i18n.T(ctx, "executor.ddl_ok", s.Index+1, s.StartLine, meta.Head, elapsed)
		affected = 0
	}
	m := makeMsg("ok", text, s.StartLine)
	return nil, &m, cleanSQL, affected, false
}

// LoadMoreKeyset fetches the next page using a true Keyset WHERE predicate (no OFFSET).
func (e *Engine) LoadMoreKeyset(ctx context.Context, drv driver.DBDriver, cur KeysetCursor) ([]map[string]any, *KeysetCursor, bool, int64, error) {
	if cur.KeyCol == "" || cur.LastVal == nil {
		return nil, nil, false, 0, fmt.Errorf("invalid keyset cursor")
	}
	dialect := drv.Dialect()
	start := time.Now()
	op := ">"
	dir := "ASC"
	if cur.Desc {
		op = "<"
		dir = "DESC"
	}
	qKey := quoteIdent(dialect, cur.KeyCol)
	pred := fmt.Sprintf("%s %s %s", qKey, op, formatLiteral(dialect, cur.LastVal, cur.KeyRawNum))

	// Build a safe next-page query stripping trailing ORDER BY / LIMIT / OFFSET and parenthesizing top-level WHERE OR predicates.
	base := StripTrailingOrderLimit(cur.BaseSQL, dialect)
	beforeWhere, whereExpr, afterWhere, hasWhere := SplitTopLevelWhere(base, dialect)
	var nextSQL string
	switch {
	case hasWhere && afterWhere == "":
		nextSQL = fmt.Sprintf("%s WHERE (%s) AND (%s)\nORDER BY %s %s\nLIMIT %d", beforeWhere, whereExpr, pred, qKey, dir, cur.PageSize+1)
	case !hasWhere && afterWhere == "" && !hasTopLevelUnionOrLock(base, dialect):
		nextSQL = fmt.Sprintf("%s WHERE %s\nORDER BY %s %s\nLIMIT %d", base, pred, qKey, dir, cur.PageSize+1)
	default:
		nextSQL = fmt.Sprintf("SELECT * FROM (%s\n) AS _tf_page WHERE %s\nORDER BY %s %s\nLIMIT %d", base, pred, qKey, dir, cur.PageSize+1)
	}

	conn, _, err := drv.AcquireConn(ctx, cur.Schema)
	if err != nil {
		return nil, nil, false, 0, err
	}
	defer conn.Close()

	rows, err := conn.QueryContext(ctx, nextSQL)
	if err != nil {
		return nil, nil, false, 0, err
	}
	_, data, hasMore, err := driver.DecodeRowsWithOptions(rows, cur.PageSize, driver.DecodeOptions{
		Dialect:         dialect,
		EnableEnvelopes: dialect == driver.DialectSQLite,
	})
	_ = rows.Close()
	if err != nil {
		return nil, nil, false, 0, err
	}

	nextCur := cur
	if len(data) > 0 {
		if lv, ok := data[len(data)-1][cur.KeyCol]; ok && lv != nil {
			nextCur.LastVal = driver.UnwrapCellValue(lv)
		}
	}
	return data, &nextCur, hasMore, time.Since(start).Milliseconds(), nil
}

// ExactCount explicitly runs SELECT COUNT(*) on the source query when the user clicks "Exact Count".
func (e *Engine) ExactCount(ctx context.Context, drv driver.DBDriver, schema, baseSQL string) (int64, int64, error) {
	start := time.Now()
	clean := StripTrailingOrderLimit(baseSQL, drv.Dialect())
	countSQL := fmt.Sprintf("SELECT COUNT(*) FROM (%s\n) AS _tf_cnt", clean)

	conn, _, err := drv.AcquireConn(ctx, schema)
	if err != nil {
		return 0, 0, err
	}
	defer conn.Close()

	var total int64
	if err := conn.QueryRowContext(ctx, countSQL).Scan(&total); err != nil {
		return 0, 0, err
	}
	return total, time.Since(start).Milliseconds(), nil
}

// ApplyEdits executes reviewed single-row UPDATE and DELETE statements inside one transaction, asserting RowsAffected == 1 per statement.
func (e *Engine) ApplyEdits(ctx context.Context, drv driver.DBDriver, schema string, sqls []string) (Message, error) {
	if drv.Profile().ReadOnly {
		return Message{}, fmt.Errorf("%w: %s", ErrReadOnly, i18n.T(ctx, "executor.apply_readonly"))
	}
	if len(sqls) == 0 {
		return makeMsg("info", i18n.T(ctx, "executor.apply_no_edits"), 0), nil
	}
	dialect := drv.Dialect()
	heads := make([]string, len(sqls))
	execSQLs := make([]string, len(sqls))
	updateCount := 0
	deleteCount := 0
	for i, s := range sqls {
		parts := SplitStatementsWithDialect(s, dialect)
		if len(parts) != 1 {
			return Message{}, fmt.Errorf("%w: %s", ErrGuardRejected, i18n.T(ctx, "executor.apply_unsafe_stmt", i+1))
		}
		stmtText := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(parts[0].Text), ";"))
		meta := AnalyzeStatementWithDialect(stmtText, dialect)
		if (meta.Head != "UPDATE" && meta.Head != "DELETE") || !meta.HasTopLevelWhere || meta.IsUnboundedWrite {
			return Message{}, fmt.Errorf("%w: %s", ErrGuardRejected, i18n.T(ctx, "executor.apply_unsafe_stmt", i+1))
		}
		heads[i] = meta.Head
		execSQLs[i] = stmtText
		if meta.Head == "DELETE" {
			deleteCount++
		} else {
			updateCount++
		}
	}

	conn, _, err := drv.AcquireConn(ctx, schema)
	if err != nil {
		return Message{}, err
	}
	defer conn.Close()

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return Message{}, fmt.Errorf("%s: %w", i18n.T(ctx, "executor.apply_begin_tx_failed"), err)
	}
	defer tx.Rollback()

	var totalAffected int64
	for i, stmtText := range execSQLs {
		res, err := tx.ExecContext(ctx, stmtText)
		if err != nil {
			return Message{}, fmt.Errorf("%s: %w", i18n.T(ctx, "executor.apply_stmt_failed", heads[i], i+1), err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return Message{}, fmt.Errorf("%s: %w", i18n.T(ctx, "executor.apply_rows_affected_unknown_stmt", heads[i], i+1), err)
		}
		if n != 1 {
			return Message{}, fmt.Errorf("%w: %s", ErrGuardRejected, i18n.T(ctx, "executor.apply_circuit_breaker_stmt", heads[i], i+1, n))
		}
		totalAffected += n
	}

	if err := tx.Commit(); err != nil {
		return Message{}, fmt.Errorf("%s: %w", i18n.T(ctx, "executor.apply_commit_failed"), err)
	}
	switch {
	case deleteCount == 0:
		return makeMsg("ok", i18n.T(ctx, "executor.apply_committed", updateCount, totalAffected, drv.Profile().Name), 0), nil
	case updateCount == 0:
		return makeMsg("ok", i18n.T(ctx, "executor.apply_committed_delete", deleteCount, totalAffected, drv.Profile().Name), 0), nil
	default:
		return makeMsg("ok", i18n.T(ctx, "executor.apply_committed_mixed", updateCount, deleteCount, totalAffected, drv.Profile().Name), 0), nil
	}
}

func isSessionTaintStatement(meta StatementMeta, rawSQL string) bool {
	if meta.Kind == KindOther {
		return true
	}
	switch meta.Head {
	case "SET", "USE", "LOCK", "UNLOCK", "PREPARE", "DEALLOCATE", "RESET":
		return true
	}
	return strings.Contains(strings.ToUpper(rawSQL), "TEMPORARY")
}

func hasTrailingLockClause(sqlText string, dialect driver.Dialect) bool {
	for _, tok := range tokenizeWithOffsets(sqlText, dialect) {
		if tok.depth == 0 && (tok.upper == "FOR" || tok.upper == "LOCK") {
			return true
		}
	}
	return false
}

func hasTopLevelUnionOrLock(sqlText string, dialect driver.Dialect) bool {
	for _, tok := range tokenizeWithOffsets(sqlText, dialect) {
		if tok.depth == 0 {
			switch tok.upper {
			case "UNION", "INTERSECT", "EXCEPT", "FOR", "LOCK":
				return true
			}
		}
	}
	return false
}

func markPKColumns(cols []driver.ResultColumn, pks []string) {
	pkSet := map[string]bool{}
	for _, k := range pks {
		pkSet[k] = true
	}
	for i := range cols {
		if pkSet[cols[i].Name] {
			cols[i].PK = true
		}
	}
}

func makeMsg(level, text string, line int) Message {
	m := Message{
		ID:    fmt.Sprintf("m-%d", time.Now().UnixNano()),
		Time:  time.Now().Format("15:04:05"),
		Level: level,
		Text:  text,
	}
	if line > 0 {
		l := line
		m.Line = &l
	}
	return m
}
