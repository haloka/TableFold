package mongoql

import (
	"bufio"
	"context"
	"encoding/csv"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/haloka/TableFold/internal/audit"
	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/executor"
	"github.com/haloka/TableFold/internal/i18n"
	"github.com/haloka/TableFold/internal/store"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// RunRequest configures MQL script execution against a MongoDB connection.
type RunRequest struct {
	RunID         string `json:"runId"`
	TabID         string `json:"tabId"`
	ConnID        string `json:"connId"`
	DB            string `json:"db"`
	Script        string `json:"script"`
	Limit         int    `json:"limit"`
	ReadPref      string `json:"readPref,omitempty"`
	MaxTimeMS     int64  `json:"maxTimeMs,omitempty"`
	AuditReadOnly bool   `json:"auditReadOnly,omitempty"`
}

// LoadMoreResult bundles a paged MongoDB result batch and next cursor.
type LoadMoreResult struct {
	Rows       []map[string]any       `json:"rows"`
	DocsEJSON  []string               `json:"docsEjson,omitempty"`
	Cursor     *executor.KeysetCursor `json:"cursor,omitempty"`
	HasMore    bool                   `json:"hasMore"`
	DurationMs int64                  `json:"durationMs"`
}

// RunScript parses, guards, and executes one or more MQL statements with comment-based cancellation and audit logging.
func RunScript(
	parentCtx context.Context,
	drv *driver.MongoDriver,
	reg *executor.ActiveQueryRegistry,
	st *store.Store,
	clientAddr string,
	req RunRequest,
) executor.ExecOutcome {
	start := time.Now()
	defaultDB := strings.TrimSpace(req.DB)
	if defaultDB == "" {
		defaultDB = drv.Profile().Database
	}
	if defaultDB == "" {
		defaultDB = "test"
	}

	out := executor.ExecOutcome{
		ResultSets: []executor.ResultSet{},
		Messages:   []executor.Message{},
	}

	loc := i18n.FromContext(parentCtx)
	cmds, err := ParseScriptWithLocale(defaultDB, req.Script, loc)
	if err != nil {
		out.Messages = append(out.Messages, makeMsg("error", err.Error(), nil))
		out.DurationMs = time.Since(start).Milliseconds()
		return out
	}
	if len(cmds) == 0 {
		out.Messages = append(out.Messages, makeMsg("info", i18n.TLocale(loc, "mongoql.no_statements"), nil))
		out.DurationMs = time.Since(start).Milliseconds()
		return out
	}

	// Validate all statements before running any mutation.
	for _, cmd := range cmds {
		if verr := ValidateCommandWithLocale(cmd, drv.Profile(), loc); verr != nil {
			if st != nil {
				audit.Record(context.Background(), st, audit.Entry{
					ClientAddr: clientAddr,
					ConnID:     drv.Profile().ID,
					Env:        string(drv.Profile().Env),
					Action:     "mongo:exec",
					Risk:       string(ClassifyRisk(cmd)),
					Statement:  audit.RedactSecrets(cmd.RawText),
					Result:     "rejected",
					Error:      verr.Error(),
				})
			}
			line := cmd.Line
			m := makeMsg("error", verr.Error(), &line)
			m.Rejected = true
			out.Messages = append(out.Messages, m)
			out.DurationMs = time.Since(start).Milliseconds()
			return out
		}
	}

	maxTimeMS := req.MaxTimeMS
	if maxTimeMS <= 0 {
		if drv.Profile().ReadOnly {
			maxTimeMS = 10000
		} else {
			maxTimeMS = 30000
		}
	}

	runCtx, cancel := context.WithTimeout(parentCtx, time.Duration(maxTimeMS+5000)*time.Millisecond)
	defer cancel()

	comment := ""
	if strings.TrimSpace(req.RunID) != "" {
		comment = "tf:" + strings.TrimSpace(req.RunID)
		if reg != nil {
			reg.Register(req.RunID, cancel)
			reg.AddCancelHook(req.RunID, func(cctx context.Context) {
				_ = drv.CancelOperationByComment(cctx, comment)
			})
			defer reg.Unregister(req.RunID)
		}
	}

	dbOpts := options.Database()
	if strings.TrimSpace(req.ReadPref) != "" {
		rp, rerr := driver.ReadPrefFromString(req.ReadPref, drv.Config().MaxStalenessSeconds)
		if rerr != nil {
			out.Messages = append(out.Messages, makeMsg("error", rerr.Error(), nil))
			out.DurationMs = time.Since(start).Milliseconds()
			return out
		}
		if rp != nil {
			dbOpts.SetReadPreference(rp)
		}
	}

	pageLimit := req.Limit
	if pageLimit <= 0 {
		pageLimit = 200
	}

	for idx, cmd := range cmds {
		if runCtx.Err() != nil {
			out.Cancelled = true
			out.Messages = append(out.Messages, makeMsg("warn", i18n.TLocale(loc, "mongoql.exec_cancelled"), &cmd.Line))
			break
		}
		cmdTime := cmd.MaxTimeMS
		if cmdTime <= 0 {
			cmdTime = maxTimeMS
		}
		stmtCtx, stmtCancel := context.WithTimeout(runCtx, time.Duration(cmdTime)*time.Millisecond)
		rs, msgs, execErr := execOneCommand(stmtCtx, drv, dbOpts, cmd, idx, pageLimit, comment, cmdTime)
		stmtCancel()

		out.Messages = append(out.Messages, msgs...)
		if execErr != nil {
			if runCtx.Err() != nil {
				out.Cancelled = true
				out.Messages = append(out.Messages, makeMsg("warn", i18n.TLocale(loc, "mongoql.killop_triggered", execErr.Error()), &cmd.Line))
			} else {
				out.Messages = append(out.Messages, makeMsg("error", execErr.Error(), &cmd.Line))
			}
			if st != nil && (ClassifyRisk(cmd) != RiskRead || req.AuditReadOnly) {
				audit.Record(context.Background(), st, audit.Entry{
					ClientAddr: clientAddr,
					ConnID:     drv.Profile().ID,
					Env:        string(drv.Profile().Env),
					Action:     "mongo:" + cmd.Op,
					Risk:       string(ClassifyRisk(cmd)),
					Statement:  audit.RedactSecrets(cmd.RawText),
					Result:     "error",
					Error:      execErr.Error(),
				})
			}
			break
		}
		if rs != nil {
			out.ResultSets = append(out.ResultSets, *rs)
			out.RowsTotal += len(rs.Rows)
		}
		if st != nil && (ClassifyRisk(cmd) != RiskRead || req.AuditReadOnly) {
			audit.Record(context.Background(), st, audit.Entry{
				ClientAddr: clientAddr,
				ConnID:     drv.Profile().ID,
				Env:        string(drv.Profile().Env),
				Action:     "mongo:" + cmd.Op,
				Risk:       string(ClassifyRisk(cmd)),
				Statement:  audit.RedactSecrets(cmd.RawText),
				Result:     "ok",
			})
		}
	}

	out.DurationMs = time.Since(start).Milliseconds()
	return out
}

func execOneCommand(
	ctx context.Context,
	drv *driver.MongoDriver,
	dbOpts *options.DatabaseOptionsBuilder,
	cmd DocCommand,
	stmtIdx int,
	pageLimit int,
	comment string,
	maxTimeMS int64,
) (*executor.ResultSet, []executor.Message, error) {
	t0 := time.Now()
	db := drv.Client().Database(cmd.DB, dbOpts)
	coll := db.Collection(cmd.Collection)
	line := cmd.Line
	var msgs []executor.Message

	switch cmd.Op {
	case "find", "findOne":
		effLimit := int64(pageLimit)
		if cmd.Limit != nil && *cmd.Limit > 0 {
			effLimit = *cmd.Limit
		}
		if cmd.Op == "findOne" {
			effLimit = 1
		}
		findOpts := options.Find()
		if comment != "" {
			findOpts.SetComment(comment)
		}
		if len(cmd.Projection) > 0 {
			findOpts.SetProjection(cmd.Projection)
		}
		if len(cmd.Sort) > 0 {
			findOpts.SetSort(cmd.Sort)
		}
		if cmd.Skip != nil && *cmd.Skip > 0 {
			findOpts.SetSkip(*cmd.Skip)
		}
		if cmd.Hint != nil {
			findOpts.SetHint(cmd.Hint)
		}
		findOpts.SetLimit(effLimit + 1)

		cur, err := coll.Find(ctx, nonNilDoc(cmd.Filter), findOpts)
		if err != nil {
			return nil, msgs, err
		}
		defer cur.Close(ctx)

		var docs []bson.Raw
		for cur.Next(ctx) {
			cp := make(bson.Raw, len(cur.Current))
			copy(cp, cur.Current)
			docs = append(docs, cp)
		}
		if err := cur.Err(); err != nil {
			return nil, msgs, err
		}

		hasMore := false
		if int64(len(docs)) > effLimit {
			hasMore = true
			docs = docs[:effLimit]
		}

		rs, err := buildMongoResultSet(drv.Profile().ID, cmd, stmtIdx, docs, hasMore, t0)
		if err != nil {
			return nil, msgs, err
		}

		// Attach _id Keyset cursor (or skip fallback with warning)
		if hasMore && len(docs) > 0 && cmd.Op == "find" {
			canKeyset, desc := isIDKeysetCompatible(cmd.Sort)
			lastDoc := docs[len(docs)-1]
			if canKeyset {
				if idRV, err := lastDoc.LookupErr("_id"); err == nil {
					if idEJ, eerr := driver.BSONValueToCanonicalEJSON(idRV); eerr == nil {
						rs.KeysetColumn = "_id"
						rs.KeysetDesc = desc
						rs.Cursor = &executor.KeysetCursor{
							ConnID:     drv.Profile().ID,
							Schema:     cmd.DB,
							Table:      cmd.Collection,
							BaseSQL:    cmd.FilterEJSON,
							KeyCol:     "_id",
							LastVal:    idEJ,
							Desc:       desc,
							PageSize:   int(effLimit),
							LogicalKey: cmd.ProjectionEJSON,
						}
					}
				}
			} else {
				baseSkip := int64(0)
				if cmd.Skip != nil {
					baseSkip = *cmd.Skip
				}
				rs.Cursor = &executor.KeysetCursor{
					ConnID:         drv.Profile().ID,
					Schema:         cmd.DB,
					Table:          cmd.Collection,
					BaseSQL:        cmd.FilterEJSON,
					PageSize:       int(effLimit),
					MongoSkip:      int(baseSkip + effLimit),
					MongoSortEJSON: cmd.SortEJSON,
					LogicalKey:     cmd.ProjectionEJSON,
				}
				msgs = append(msgs, makeMsg("info", i18n.T(ctx, "mongoql.skip_cursor_info"), &line))
			}
		}
		msgs = append(msgs, makeMsg("ok", i18n.T(ctx, "mongoql.find_ok", cmd.DB, cmd.Collection, len(docs), time.Since(t0).Milliseconds()), &line))
		return rs, msgs, nil

	case "aggregate":
		aggOpts := options.Aggregate()
		if comment != "" {
			aggOpts.SetComment(comment)
		}
		if cmd.Hint != nil {
			aggOpts.SetHint(cmd.Hint)
		}
		pipeline := make(bson.A, 0, len(cmd.Pipeline))
		for _, st := range cmd.Pipeline {
			pipeline = append(pipeline, st)
		}
		cur, err := coll.Aggregate(ctx, pipeline, aggOpts)
		if err != nil {
			return nil, msgs, err
		}
		defer cur.Close(ctx)

		var docs []bson.Raw
		for cur.Next(ctx) {
			cp := make(bson.Raw, len(cur.Current))
			copy(cp, cur.Current)
			docs = append(docs, cp)
			if len(docs) >= pageLimit*5 && pageLimit > 0 {
				break
			}
		}
		if err := cur.Err(); err != nil {
			return nil, msgs, err
		}
		rs, err := buildMongoResultSet(drv.Profile().ID, cmd, stmtIdx, docs, false, t0)
		if err != nil {
			return nil, msgs, err
		}
		msgs = append(msgs, makeMsg("ok", i18n.T(ctx, "mongoql.agg_ok", len(docs), time.Since(t0).Milliseconds()), &line))
		return rs, msgs, nil

	case "countDocuments":
		cntOpts := options.Count()
		if comment != "" {
			cntOpts.SetComment(comment)
		}
		n, err := coll.CountDocuments(ctx, nonNilDoc(cmd.Filter), cntOpts)
		if err != nil {
			return nil, msgs, err
		}
		return scalarResultSet(cmd, stmtIdx, "count", n, t0), append(msgs, makeMsg("ok", fmt.Sprintf("countDocuments = %d", n), &line)), nil

	case "estimatedDocumentCount":
		n, err := coll.EstimatedDocumentCount(ctx)
		if err != nil {
			return nil, msgs, err
		}
		return scalarResultSet(cmd, stmtIdx, "estimatedCount", n, t0), append(msgs, makeMsg("ok", fmt.Sprintf("estimatedDocumentCount = %d", n), &line)), nil

	case "distinct":
		distOpts := options.Distinct()
		if comment != "" {
			distOpts.SetComment(comment)
		}
		res := coll.Distinct(ctx, cmd.Field, nonNilDoc(cmd.Filter), distOpts)
		if res.Err() != nil {
			return nil, msgs, res.Err()
		}
		rawArr, err := res.Raw()
		if err != nil {
			return nil, msgs, err
		}
		vals, _ := rawArr.Values()
		docs := make([]bson.Raw, 0, len(vals))
		for _, rv := range vals {
			b, merr := bson.Marshal(bson.D{{Key: "value", Value: rv}})
			if merr == nil {
				docs = append(docs, bson.Raw(b))
			}
		}
		rs, err := buildMongoResultSet(drv.Profile().ID, cmd, stmtIdx, docs, false, t0)
		if err != nil {
			return nil, msgs, err
		}
		msgs = append(msgs, makeMsg("ok", i18n.T(ctx, "mongoql.distinct_ok", cmd.Field, len(docs)), &line))
		return rs, msgs, nil

	case "getIndexes":
		cur, err := coll.Indexes().List(ctx)
		if err != nil {
			return nil, msgs, err
		}
		defer cur.Close(ctx)
		var docs []bson.Raw
		for cur.Next(ctx) {
			cp := make(bson.Raw, len(cur.Current))
			copy(cp, cur.Current)
			docs = append(docs, cp)
		}
		rs, err := buildMongoResultSet(drv.Profile().ID, cmd, stmtIdx, docs, false, t0)
		return rs, append(msgs, makeMsg("ok", i18n.T(ctx, "mongoql.indexes_ok", len(docs)), &line)), err

	case "stats":
		var res bson.Raw
		err := db.RunCommand(ctx, bson.D{{Key: "collStats", Value: cmd.Collection}}).Decode(&res)
		if err != nil {
			return nil, msgs, err
		}
		rs, err := buildMongoResultSet(drv.Profile().ID, cmd, stmtIdx, []bson.Raw{res}, false, t0)
		return rs, append(msgs, makeMsg("ok", i18n.T(ctx, "mongoql.stats_ok"), &line)), err

	case "insertOne":
		res, err := coll.InsertOne(ctx, nonNilDoc(cmd.Document))
		if err != nil {
			return nil, msgs, err
		}
		msgs = append(msgs, makeMsg("ok", i18n.T(ctx, "mongoql.insert_one_ok", res.InsertedID), &line))
		return nil, msgs, nil

	case "insertMany":
		docsAny := make([]any, len(cmd.Documents))
		for i, d := range cmd.Documents {
			docsAny[i] = d
		}
		res, err := coll.InsertMany(ctx, docsAny)
		if err != nil {
			return nil, msgs, err
		}
		msgs = append(msgs, makeMsg("ok", i18n.T(ctx, "mongoql.insert_many_ok", len(res.InsertedIDs)), &line))
		return nil, msgs, nil

	case "updateOne":
		upd := any(nonNilDoc(cmd.Update))
		if len(cmd.UpdatePipeline) > 0 {
			upd = cmd.UpdatePipeline
		}
		res, err := coll.UpdateOne(ctx, nonNilDoc(cmd.Filter), upd)
		if err != nil {
			return nil, msgs, err
		}
		if res.MatchedCount == 0 && len(cmd.Filter) > 1 {
			msgs = append(msgs, makeMsg("warn", i18n.T(ctx, "mongoql.matched_zero_refresh"), &line))
		} else {
			msgs = append(msgs, makeMsg("ok", i18n.T(ctx, "mongoql.update_one_ok", res.MatchedCount, res.ModifiedCount), &line))
		}
		return nil, msgs, nil

	case "updateMany":
		upd := any(nonNilDoc(cmd.Update))
		if len(cmd.UpdatePipeline) > 0 {
			upd = cmd.UpdatePipeline
		}
		res, err := coll.UpdateMany(ctx, nonNilDoc(cmd.Filter), upd)
		if err != nil {
			return nil, msgs, err
		}
		msgs = append(msgs, makeMsg("ok", i18n.T(ctx, "mongoql.update_many_ok", res.MatchedCount, res.ModifiedCount), &line))
		return nil, msgs, nil

	case "replaceOne":
		res, err := coll.ReplaceOne(ctx, nonNilDoc(cmd.Filter), nonNilDoc(cmd.Document))
		if err != nil {
			return nil, msgs, err
		}
		if res.MatchedCount == 0 && len(cmd.Filter) > 1 {
			msgs = append(msgs, makeMsg("warn", i18n.T(ctx, "mongoql.matched_zero"), &line))
		} else {
			msgs = append(msgs, makeMsg("ok", i18n.T(ctx, "mongoql.replace_one_ok", res.MatchedCount, res.ModifiedCount), &line))
		}
		return nil, msgs, nil

	case "deleteOne":
		res, err := coll.DeleteOne(ctx, nonNilDoc(cmd.Filter))
		if err != nil {
			return nil, msgs, err
		}
		msgs = append(msgs, makeMsg("ok", i18n.T(ctx, "mongoql.delete_one_ok", res.DeletedCount), &line))
		return nil, msgs, nil

	case "deleteMany":
		res, err := coll.DeleteMany(ctx, nonNilDoc(cmd.Filter))
		if err != nil {
			return nil, msgs, err
		}
		msgs = append(msgs, makeMsg("ok", i18n.T(ctx, "mongoql.delete_many_ok", res.DeletedCount), &line))
		return nil, msgs, nil

	case "createIndex", "createIndexes":
		idxCmd := bson.D{
			{Key: "createIndexes", Value: cmd.Collection},
			{Key: "indexes", Value: bson.A{buildIndexSpecDoc(cmd.IndexKeys, cmd.IndexOptions)}},
		}
		if maxTimeMS > 0 {
			idxCmd = append(idxCmd, bson.E{Key: "maxTimeMS", Value: maxTimeMS})
		}
		var res bson.Raw
		if err := db.RunCommand(ctx, idxCmd).Decode(&res); err != nil {
			return nil, msgs, err
		}
		rs, err := buildMongoResultSet(drv.Profile().ID, cmd, stmtIdx, []bson.Raw{res}, false, t0)
		return rs, append(msgs, makeMsg("ok", i18n.T(ctx, "mongoql.create_index_ok"), &line)), err

	case "dropIndex":
		var dropTarget any = cmd.IndexName
		if dropTarget == "" {
			dropTarget = cmd.IndexKeys
		}
		var res bson.Raw
		err := db.RunCommand(ctx, bson.D{{Key: "dropIndexes", Value: cmd.Collection}, {Key: "index", Value: dropTarget}}).Decode(&res)
		if err != nil {
			return nil, msgs, err
		}
		return nil, append(msgs, makeMsg("ok", i18n.T(ctx, "mongoql.drop_index_ok", dropTarget), &line)), nil

	case "hideIndex", "unhideIndex":
		hidden := cmd.Op == "hideIndex"
		var res bson.Raw
		err := db.RunCommand(ctx, bson.D{
			{Key: "collMod", Value: cmd.Collection},
			{Key: "index", Value: bson.D{{Key: "name", Value: cmd.IndexName}, {Key: "hidden", Value: hidden}}},
		}).Decode(&res)
		if err != nil {
			return nil, msgs, err
		}
		msgKey := "mongoql.index_hidden_ok"
		if !hidden {
			msgKey = "mongoql.index_visible_ok"
		}
		return nil, append(msgs, makeMsg("ok", i18n.T(ctx, msgKey, cmd.IndexName), &line)), nil

	case "drop":
		if err := coll.Drop(ctx); err != nil {
			return nil, msgs, err
		}
		return nil, append(msgs, makeMsg("ok", i18n.T(ctx, "mongoql.drop_coll_ok", cmd.DB, cmd.Collection), &line)), nil

	case "dropDatabase":
		if err := db.Drop(ctx); err != nil {
			return nil, msgs, err
		}
		return nil, append(msgs, makeMsg("ok", i18n.T(ctx, "mongoql.drop_db_ok", cmd.DB), &line)), nil

	case "renameCollection":
		runDoc := append(bson.D(nil), cmd.Command...)
		if maxTimeMS > 0 && !hasKey(runDoc, "maxTimeMS") {
			runDoc = append(runDoc, bson.E{Key: "maxTimeMS", Value: maxTimeMS})
		}
		var res bson.Raw
		if err := drv.Client().Database("admin").RunCommand(ctx, runDoc).Decode(&res); err != nil {
			return nil, msgs, err
		}
		rs, err := buildMongoResultSet(drv.Profile().ID, cmd, stmtIdx, []bson.Raw{res}, false, t0)
		return rs, append(msgs, makeMsg("ok", i18n.T(ctx, "mongoql.cmd_ok", cmd.Op), &line)), err

	case "createCollection", "createView", "runCommand", "adminCommand":
		runDoc := append(bson.D(nil), cmd.Command...)
		if maxTimeMS > 0 && !hasKey(runDoc, "maxTimeMS") {
			runDoc = append(runDoc, bson.E{Key: "maxTimeMS", Value: maxTimeMS})
		}
		firstCmdKey := ""
		if len(runDoc) > 0 {
			firstCmdKey = runDoc[0].Key
		}
		if comment != "" && !hasKey(runDoc, "comment") && firstCmdKey != "validate" && firstCmdKey != "compact" && firstCmdKey != "create" {
			runDoc = append(runDoc, bson.E{Key: "comment", Value: comment})
		}
		var res bson.Raw
		if err := db.RunCommand(ctx, runDoc).Decode(&res); err != nil {
			return nil, msgs, err
		}
		rs, err := buildMongoResultSet(drv.Profile().ID, cmd, stmtIdx, []bson.Raw{res}, false, t0)
		return rs, append(msgs, makeMsg("ok", i18n.T(ctx, "mongoql.cmd_ok", cmd.Op), &line)), err

	case "explain":
		inner := buildInnerCommandForExplain(cmd)
		verb := cmd.ExplainVerbosity
		if verb == "" {
			verb = "executionStats"
		}
		expCmd := bson.D{
			{Key: "explain", Value: inner},
			{Key: "verbosity", Value: verb},
		}
		var res bson.Raw
		if err := db.RunCommand(ctx, expCmd).Decode(&res); err != nil {
			return nil, msgs, err
		}
		rs, err := buildMongoResultSet(drv.Profile().ID, cmd, stmtIdx, []bson.Raw{res}, false, t0)
		return rs, append(msgs, makeMsg("ok", i18n.T(ctx, "mongoql.explain_ok", verb), &line)), err

	default:
		return nil, msgs, fmt.Errorf("%s", i18n.T(ctx, "mongoql.unsupported_op", cmd.Op))
	}
}

// CountDocumentsForScript evaluates a find() script's filter and runs countDocuments on the collection.
func CountDocumentsForScript(ctx context.Context, drv *driver.MongoDriver, dbName, script string) (int64, int64, error) {
	t0 := time.Now()
	if strings.TrimSpace(dbName) == "" {
		dbName = drv.Profile().Database
	}
	if strings.TrimSpace(dbName) == "" {
		dbName = "test"
	}
	cmds, err := ParseScriptWithLocale(dbName, script, i18n.FromContext(ctx))
	if err != nil {
		return 0, 0, err
	}
	for _, cmd := range cmds {
		if cmd.Collection != "" && cmd.Collection != "$cmd" {
			n, cerr := drv.Client().Database(cmd.DB).Collection(cmd.Collection).CountDocuments(ctx, nonNilDoc(cmd.Filter), options.Count().SetComment("tf:exact-count"))
			return n, time.Since(t0).Milliseconds(), cerr
		}
	}
	return 0, 0, fmt.Errorf("%s", i18n.T(ctx, "mongoql.no_countable_query"))
}

// LoadMore continues paged MongoDB find results via _id keyset or skip fallback.
func LoadMore(ctx context.Context, drv *driver.MongoDriver, cur executor.KeysetCursor) (LoadMoreResult, error) {
	t0 := time.Now()
	dbName := cur.Schema
	if dbName == "" {
		dbName = drv.Profile().Database
	}
	if dbName == "" {
		dbName = "test"
	}
	pageLimit := cur.PageSize
	if pageLimit <= 0 {
		pageLimit = 200
	}

	var baseFilter bson.D
	if strings.TrimSpace(cur.BaseSQL) != "" {
		baseFilter, _ = unmarshalEJSONDoc([]byte(cur.BaseSQL))
	}

	findOpts := options.Find().SetLimit(int64(pageLimit + 1)).SetComment("tf:load-more")
	if strings.TrimSpace(cur.LogicalKey) != "" {
		if proj, err := unmarshalEJSONDoc([]byte(cur.LogicalKey)); err == nil && len(proj) > 0 {
			findOpts.SetProjection(proj)
		}
	}

	if cur.KeyCol == "_id" && cur.LastVal != nil {
		idStr := fmt.Sprintf("%v", cur.LastVal)
		lastRV, err := driver.EJSONValueToRawValue([]byte(idStr))
		if err != nil {
			return LoadMoreResult{}, fmt.Errorf("%s: %w", i18n.T(ctx, "mongoql.bad_cursor_id"), err)
		}
		op := "$gt"
		sortDir := int32(1)
		if cur.Desc {
			op = "$lt"
			sortDir = -1
		}
		findOpts.SetSort(bson.D{{Key: "_id", Value: sortDir}})
		cursorCond := bson.D{{Key: "_id", Value: bson.D{{Key: op, Value: lastRV}}}}
		if len(baseFilter) > 0 {
			baseFilter = bson.D{{Key: "$and", Value: bson.A{baseFilter, cursorCond}}}
		} else {
			baseFilter = cursorCond
		}
	} else {
		if cur.MongoSortEJSON != "" {
			if s, err := unmarshalEJSONDoc([]byte(cur.MongoSortEJSON)); err == nil && len(s) > 0 {
				findOpts.SetSort(s)
			}
		}
		if cur.MongoSkip > 0 {
			findOpts.SetSkip(int64(cur.MongoSkip))
		}
	}

	coll := drv.Client().Database(dbName).Collection(cur.Table)
	mc, err := coll.Find(ctx, nonNilDoc(baseFilter), findOpts)
	if err != nil {
		return LoadMoreResult{}, err
	}
	defer mc.Close(ctx)

	var docs []bson.Raw
	for mc.Next(ctx) {
		cp := make(bson.Raw, len(mc.Current))
		copy(cp, mc.Current)
		docs = append(docs, cp)
	}
	if err := mc.Err(); err != nil {
		return LoadMoreResult{}, err
	}

	hasMore := false
	if len(docs) > pageLimit {
		hasMore = true
		docs = docs[:pageLimit]
	}

	_, rows, docsEJSON, err := driver.FlattenMongoDocuments(docs)
	if err != nil {
		return LoadMoreResult{}, err
	}

	var nextCur *executor.KeysetCursor
	if hasMore && len(docs) > 0 {
		cp := cur
		if cur.KeyCol == "_id" {
			if idRV, err := docs[len(docs)-1].LookupErr("_id"); err == nil {
				if idEJ, eerr := driver.BSONValueToCanonicalEJSON(idRV); eerr == nil {
					cp.LastVal = idEJ
					nextCur = &cp
				}
			}
		} else {
			cp.MongoSkip = cur.MongoSkip + pageLimit
			nextCur = &cp
		}
	}

	return LoadMoreResult{
		Rows:       rows,
		DocsEJSON:  docsEJSON,
		Cursor:     nextCur,
		HasMore:    hasMore,
		DurationMs: time.Since(t0).Milliseconds(),
	}, nil
}

func parseExportCommand(ctx context.Context, drv *driver.MongoDriver, req executor.ExportRequest) (*DocCommand, error) {
	loc := i18n.FromContext(ctx)
	dbName := strings.TrimSpace(req.Schema)
	if dbName == "" {
		dbName = drv.Profile().Database
	}
	if dbName == "" {
		dbName = "test"
	}
	cmds, err := ParseScriptWithLocale(dbName, req.SQL, loc)
	if err != nil {
		return nil, err
	}
	var target *DocCommand
	for i := range cmds {
		if cmds[i].Op == "find" || cmds[i].Op == "aggregate" {
			target = &cmds[i]
			break
		}
	}
	if target == nil {
		return nil, fmt.Errorf("%s", i18n.TLocale(loc, "mongoql.export_no_query"))
	}
	if err := ValidateCommandWithLocale(*target, drv.Profile(), loc); err != nil {
		return nil, err
	}
	switch req.Format {
	case "", executor.ExportCSV, executor.ExportJSONL, executor.ExportEJSON, executor.ExportJSON:
	default:
		return nil, fmt.Errorf("%s", i18n.TLocale(loc, "mongoql.export_bad_format", req.Format))
	}
	return target, nil
}

// StreamExport writes MongoDB find/aggregate results directly to w without buffering all rows in memory.
func StreamExport(ctx context.Context, drv *driver.MongoDriver, req executor.ExportRequest, w io.Writer) (int64, error) {
	return StreamExportWithProgress(ctx, drv, req, w, nil)
}

// StreamExportWithProgress writes MongoDB find/aggregate results to w and emits row-count progress callbacks.
func StreamExportWithProgress(ctx context.Context, drv *driver.MongoDriver, req executor.ExportRequest, w io.Writer, onProgress func(int64)) (int64, error) {
	target, err := parseExportCommand(ctx, drv, req)
	if err != nil {
		return 0, err
	}

	rp, _ := driver.ReadPrefFromString("secondaryPreferred", drv.Config().MaxStalenessSeconds)
	dbOpts := options.Database()
	if rp != nil {
		dbOpts.SetReadPreference(rp)
	}
	coll := drv.Client().Database(target.DB, dbOpts).Collection(target.Collection)

	var cur *mongo.Cursor
	if target.Op == "aggregate" {
		p := make(bson.A, 0, len(target.Pipeline))
		for _, s := range target.Pipeline {
			p = append(p, s)
		}
		if req.MaxRows > 0 {
			p = append(p, bson.D{{Key: "$limit", Value: req.MaxRows}})
		}
		cur, err = coll.Aggregate(ctx, p, options.Aggregate().SetComment("tf:export"))
	} else {
		fo := options.Find().SetComment("tf:export")
		if len(target.Projection) > 0 {
			fo.SetProjection(target.Projection)
		}
		if len(target.Sort) > 0 {
			fo.SetSort(target.Sort)
		}
		if req.MaxRows > 0 {
			fo.SetLimit(req.MaxRows)
		}
		cur, err = coll.Find(ctx, nonNilDoc(target.Filter), fo)
	}
	if err != nil {
		return 0, err
	}
	defer cur.Close(ctx)

	return streamMongoDocSource(ctx, req, w, onProgress, func(cctx context.Context) (bson.Raw, bool, error) {
		if !cur.Next(cctx) {
			return nil, false, cur.Err()
		}
		cp := make(bson.Raw, len(cur.Current))
		copy(cp, cur.Current)
		return cp, true, nil
	})
}

func streamMongoDocSource(
	ctx context.Context,
	req executor.ExportRequest,
	w io.Writer,
	onProgress func(int64),
	nextDoc func(context.Context) (bson.Raw, bool, error),
) (int64, error) {
	bw := bufio.NewWriterSize(w, 256*1024)
	defer bw.Flush()

	var written int64
	reportRow := func(force bool) {
		if onProgress != nil && (force || written%200 == 0) {
			onProgress(written)
		}
	}

	switch req.Format {
	case executor.ExportJSONL, executor.ExportEJSON, "":
		for {
			raw, ok, err := nextDoc(ctx)
			if err != nil {
				return written, err
			}
			if !ok {
				break
			}
			ej, err := driver.BSONRawToCanonicalEJSON(raw)
			if err != nil {
				return written, err
			}
			if _, err := bw.WriteString(ej + "\n"); err != nil {
				return written, err
			}
			written++
			reportRow(false)
		}
	case executor.ExportJSON:
		if _, err := bw.WriteString("[\n"); err != nil {
			return written, err
		}
		first := true
		for {
			raw, ok, err := nextDoc(ctx)
			if err != nil {
				return written, err
			}
			if !ok {
				break
			}
			ej, err := driver.BSONRawToCanonicalEJSON(raw)
			if err != nil {
				return written, err
			}
			if !first {
				if _, err := bw.WriteString(",\n"); err != nil {
					return written, err
				}
			}
			first = false
			if _, err := bw.WriteString("  " + ej); err != nil {
				return written, err
			}
			written++
			reportRow(false)
		}
		if _, err := bw.WriteString("\n]\n"); err != nil {
			return written, err
		}
	case executor.ExportCSV:
		if req.IncludeBOM {
			_, _ = bw.Write([]byte{0xEF, 0xBB, 0xBF})
		}
		cw := csv.NewWriter(bw)
		const csvSchemaSampleLimit = 64
		sampleDocs := make([]bson.Raw, 0, csvSchemaSampleLimit)
		for len(sampleDocs) < csvSchemaSampleLimit {
			raw, ok, err := nextDoc(ctx)
			if err != nil {
				return written, err
			}
			if !ok {
				break
			}
			sampleDocs = append(sampleDocs, raw)
		}
		if len(sampleDocs) == 0 {
			cw.Flush()
			return 0, cw.Error()
		}
		cols, _, _, err := driver.FlattenMongoDocuments(sampleDocs)
		if err != nil {
			return written, err
		}
		colNames := make([]string, len(cols))
		for i, c := range cols {
			colNames[i] = c.Name
		}
		if err := cw.Write(colNames); err != nil {
			return written, err
		}
		writeCSVRow := func(cp bson.Raw) error {
			rec := make([]string, len(colNames))
			for i, name := range colNames {
				rv, ok := driver.ExtractPathFromBSONRaw(cp, strings.Split(name, "."))
				if !ok {
					rec[i] = ""
					continue
				}
				env := driver.BSONRawValueToEnvelope(rv)
				if env.V == nil {
					rec[i] = ""
				} else {
					rec[i] = fmt.Sprintf("%v", env.V)
				}
			}
			if err := cw.Write(rec); err != nil {
				return err
			}
			written++
			reportRow(false)
			return nil
		}
		for _, cp := range sampleDocs {
			if err := writeCSVRow(cp); err != nil {
				return written, err
			}
		}
		for {
			raw, ok, err := nextDoc(ctx)
			if err != nil {
				return written, err
			}
			if !ok {
				break
			}
			if err := writeCSVRow(raw); err != nil {
				return written, err
			}
		}
		cw.Flush()
		if err := cw.Error(); err != nil {
			return written, err
		}
	default:
		return 0, fmt.Errorf("%s", i18n.T(ctx, "mongoql.export_bad_format", req.Format))
	}
	reportRow(true)
	return written, nil
}

// ExecutePlanStatement parses and executes a single MQL/ChangePlan step against a read-write MongoDriver.
func ExecutePlanStatement(ctx context.Context, drv *driver.MongoDriver, dbName, stmt string) error {
	if strings.TrimSpace(dbName) == "" {
		dbName = drv.Profile().Database
	}
	if strings.TrimSpace(dbName) == "" {
		dbName = "test"
	}
	loc := i18n.FromContext(ctx)
	cmds, err := ParseScriptWithLocale(dbName, stmt, loc)
	if err != nil {
		return err
	}
	if len(cmds) == 0 {
		return nil
	}
	for idx, cmd := range cmds {
		if verr := ValidatePlanCommandWithLocale(cmd, drv.Profile(), loc); verr != nil {
			return verr
		}
		if _, _, eerr := execOneCommand(ctx, drv, options.Database(), cmd, idx, 200, "tf:plan", 0); eerr != nil {
			return eerr
		}
	}
	return nil
}

// StartMongoFileExport tracks a background streaming MongoDB export in ExportManager (English locale).
func StartMongoFileExport(mgr *executor.ExportManager, drv *driver.MongoDriver, req executor.ExportRequest) (executor.ExportStatus, error) {
	return StartMongoFileExportContext(context.Background(), mgr, drv, req)
}

// StartMongoFileExportContext tracks a background streaming MongoDB export in ExportManager preserving ctx locale.
func StartMongoFileExportContext(ctx context.Context, mgr *executor.ExportManager, drv *driver.MongoDriver, req executor.ExportRequest) (executor.ExportStatus, error) {
	if req.OutputPath == "" {
		return executor.ExportStatus{}, fmt.Errorf("outputPath is required")
	}
	if _, err := parseExportCommand(ctx, drv, req); err != nil {
		return executor.ExportStatus{}, err
	}
	loc := i18n.FromContext(ctx)
	if mgr != nil {
		return mgr.StartCustomFileExport(req.OutputPath, func(jobCtx context.Context, w io.Writer, onProgress func(int64)) (int64, error) {
			return StreamExportWithProgress(i18n.WithLocale(jobCtx, loc), drv, req, w, onProgress)
		}, nil)
	}
	f, err := os.Create(req.OutputPath)
	if err != nil {
		return executor.ExportStatus{}, err
	}
	start := time.Now()
	n, expErr := StreamExportWithProgress(i18n.WithLocale(context.Background(), loc), drv, req, f, nil)
	_ = f.Close()
	if expErr != nil {
		return executor.ExportStatus{
			JobID:       fmt.Sprintf("mongo-exp-%d", time.Now().UnixNano()),
			State:       "error",
			RowsWritten: n,
			OutputPath:  req.OutputPath,
			ElapsedMs:   time.Since(start).Milliseconds(),
			Error:       expErr.Error(),
		}, expErr
	}
	info, _ := os.Stat(req.OutputPath)
	var bytesWritten int64
	if info != nil {
		bytesWritten = info.Size()
	}
	return executor.ExportStatus{
		JobID:        fmt.Sprintf("mongo-exp-%d", time.Now().UnixNano()),
		State:        "done",
		RowsWritten:  n,
		BytesWritten: bytesWritten,
		OutputPath:   req.OutputPath,
		ElapsedMs:    time.Since(start).Milliseconds(),
	}, nil
}

func buildMongoResultSet(connID string, cmd DocCommand, stmtIdx int, docs []bson.Raw, hasMore bool, t0 time.Time) (*executor.ResultSet, error) {
	cols, rows, docsEJSON, err := driver.FlattenMongoDocuments(docs)
	if err != nil {
		return nil, err
	}
	title := cmd.Collection
	if title == "" || title == "$cmd" {
		title = cmd.Op
	}
	pks := []string{}
	if cmd.Op == "find" || cmd.Op == "findOne" {
		pks = []string{"_id"}
	}
	return &executor.ResultSet{
		ID:                 fmt.Sprintf("rs-mongo-%d-%d", stmtIdx, time.Now().UnixNano()),
		Title:              title,
		StmtIndex:          stmtIdx,
		StmtLine:           cmd.Line,
		Columns:            cols,
		Rows:               rows,
		HasMore:            hasMore,
		SourceTable:        cmd.Collection,
		SourceDB:           cmd.DB,
		MongoOp:            cmd.Op,
		MongoHasProjection: len(cmd.Projection) > 0,
		Editable:           false, // Mongo uses dedicated $set generator instead of SQL grid updates
		PrimaryKeys:        pks,
		UniqueKeys:         [][]string{},
		DurationMs:         time.Since(t0).Milliseconds(),
		DocsEJSON:          docsEJSON,
	}, nil
}

func scalarResultSet(cmd DocCommand, stmtIdx int, colName string, val int64, t0 time.Time) *executor.ResultSet {
	return &executor.ResultSet{
		ID:          fmt.Sprintf("rs-mongo-%d-%d", stmtIdx, time.Now().UnixNano()),
		Title:       cmd.Collection + "." + cmd.Op,
		StmtIndex:   stmtIdx,
		StmtLine:    cmd.Line,
		Columns:     []driver.ResultColumn{{Name: colName, Type: "Int64", Kind: driver.CellInt, Numeric: true, RawNumeric: true}},
		Rows:        []map[string]any{{colName: fmt.Sprintf("%d", val)}},
		PrimaryKeys: []string{},
		UniqueKeys:  [][]string{},
		DurationMs:  time.Since(t0).Milliseconds(),
	}
}

func isIDKeysetCompatible(sortDoc bson.D) (bool, bool) {
	if len(sortDoc) == 0 {
		return true, false
	}
	if len(sortDoc) == 1 && sortDoc[0].Key == "_id" {
		rv := sortDoc[0].Value
		switch v := rv.(type) {
		case int32:
			return true, v < 0
		case int64:
			return true, v < 0
		case float64:
			return true, v < 0
		case bson.RawValue:
			if n, ok := v.AsInt64OK(); ok {
				return true, n < 0
			}
		}
	}
	return false, false
}

func buildInnerCommandForExplain(cmd DocCommand) bson.D {
	innerOp := cmd.ExplainInnerOp
	if innerOp == "" {
		if len(cmd.Pipeline) > 0 {
			innerOp = "aggregate"
		} else {
			innerOp = "find"
		}
	}
	if innerOp == "aggregate" {
		p := make(bson.A, 0, len(cmd.Pipeline))
		for _, s := range cmd.Pipeline {
			p = append(p, s)
		}
		return bson.D{
			{Key: "aggregate", Value: cmd.Collection},
			{Key: "pipeline", Value: p},
			{Key: "cursor", Value: bson.D{}},
		}
	}
	inner := bson.D{
		{Key: "find", Value: cmd.Collection},
		{Key: "filter", Value: nonNilDoc(cmd.Filter)},
	}
	if len(cmd.Sort) > 0 {
		inner = append(inner, bson.E{Key: "sort", Value: cmd.Sort})
	}
	if len(cmd.Projection) > 0 {
		inner = append(inner, bson.E{Key: "projection", Value: cmd.Projection})
	}
	if cmd.Limit != nil && *cmd.Limit > 0 {
		inner = append(inner, bson.E{Key: "limit", Value: *cmd.Limit})
	}
	if cmd.Skip != nil && *cmd.Skip > 0 {
		inner = append(inner, bson.E{Key: "skip", Value: *cmd.Skip})
	}
	if cmd.Hint != nil {
		inner = append(inner, bson.E{Key: "hint", Value: cmd.Hint})
	}
	return inner
}

func buildIndexSpecDoc(keys, opts bson.D) bson.D {
	doc := bson.D{{Key: "key", Value: nonNilDoc(keys)}}
	hasName := false
	for _, el := range opts {
		if el.Key == "name" {
			hasName = true
		}
		doc = append(doc, el)
	}
	if !hasName {
		var parts []string
		for _, el := range keys {
			parts = append(parts, fmt.Sprintf("%s_%v", el.Key, el.Value))
		}
		if len(parts) > 0 {
			doc = append(doc, bson.E{Key: "name", Value: strings.Join(parts, "_")})
		}
	}
	return doc
}

func nonNilDoc(d bson.D) bson.D {
	if d == nil {
		return bson.D{}
	}
	return d
}

func hasKey(d bson.D, key string) bool {
	for _, el := range d {
		if el.Key == key {
			return true
		}
	}
	return false
}

func makeMsg(level, text string, line *int) executor.Message {
	return executor.Message{
		ID:    fmt.Sprintf("m-mongo-%d", time.Now().UnixNano()),
		Time:  time.Now().Format("15:04:05"),
		Level: level,
		Text:  text,
		Line:  line,
	}
}
