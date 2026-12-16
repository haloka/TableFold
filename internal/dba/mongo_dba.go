package dba

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/executor"
	"github.com/haloka/TableFold/internal/i18n"
	"github.com/haloka/TableFold/internal/jobs"
	"github.com/haloka/TableFold/internal/mongoql"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// ---------- Explain (Classic + 7.0+ SBE + Sharded) ----------

// ExplainMongoScript runs MongoDB explain (queryPlanner or executionStats) and produces a unified PlanResult.
func ExplainMongoScript(ctx context.Context, drv *driver.MongoDriver, dbName, script, mode string) (*executor.PlanResult, error) {
	if strings.TrimSpace(dbName) == "" {
		dbName = drv.Profile().Database
	}
	if strings.TrimSpace(dbName) == "" {
		dbName = "test"
	}
	loc := i18n.FromContext(ctx)
	cmds, err := mongoql.ParseScriptWithLocale(dbName, script, loc)
	if err != nil {
		return nil, err
	}
	var target *mongoql.DocCommand
	for i := range cmds {
		if cmds[i].Op == "find" || cmds[i].Op == "findOne" || cmds[i].Op == "aggregate" || cmds[i].Op == "explain" {
			target = &cmds[i]
			break
		}
	}
	if target == nil {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.mongo_explain_no_query"))
	}
	if err := mongoql.ValidateCommandWithLocale(*target, drv.Profile(), loc); err != nil {
		return nil, err
	}

	verbosity := "executionStats"
	if mode == "estimate" {
		verbosity = "queryPlanner"
	}
	inner := buildExplainInnerFromCmd(*target)
	var expRaw bson.Raw
	if err := drv.Client().Database(target.DB).RunCommand(ctx, bson.D{
		{Key: "explain", Value: inner},
		{Key: "verbosity", Value: verbosity},
	}).Decode(&expRaw); err != nil {
		return nil, err
	}

	return ParseMongoExplainBSONContext(ctx, expRaw, target.DB, target.Collection, target.Collection+"."+target.Op, target.RawText, mode)
}

func buildExplainInnerFromCmd(cmd mongoql.DocCommand) bson.D {
	if cmd.Op == "aggregate" || cmd.ExplainInnerOp == "aggregate" {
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
	filter := cmd.Filter
	if filter == nil {
		filter = bson.D{}
	}
	inner := bson.D{
		{Key: "find", Value: cmd.Collection},
		{Key: "filter", Value: filter},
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

// ParseMongoExplainBSON converts MongoDB explain output into PlanResult (English locale).
func ParseMongoExplainBSON(raw bson.Raw, dbName, collName, stmtLabel, stmtText, mode string) (*executor.PlanResult, error) {
	return ParseMongoExplainBSONContext(context.Background(), raw, dbName, collName, stmtLabel, stmtText, mode)
}

// ParseMongoExplainBSONContext converts MongoDB explain output (Classic, SBE 7.0+, Aggregation, or Sharded) into PlanResult using ctx locale.
func ParseMongoExplainBSONContext(ctx context.Context, raw bson.Raw, dbName, collName, stmtLabel, stmtText, mode string) (*executor.PlanResult, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.mongo_explain_empty"))
	}
	res := &executor.PlanResult{
		StmtLabel:   stmtLabel,
		StmtText:    stmtText,
		Mode:        mode,
		Shard:       dbName + "." + collName,
		Fanout:      1,
		Diagnostics: []executor.PlanDiagnostic{},
	}

	var diagTracker mongoExplainDiagAcc

	// 1. Aggregation stages[]
	if stagesRV, err := raw.LookupErr("stages"); err == nil && stagesRV.Type == bson.TypeArray {
		vals, _ := stagesRV.Array().Values()
		root := executor.PlanNode{
			Op:       "AGGREGATE_PIPELINE",
			Detail:   fmt.Sprintf("%s.%s (%d stages)", dbName, collName, len(vals)),
			Children: []executor.PlanNode{},
		}
		for _, v := range vals {
			if v.Type != bson.TypeEmbeddedDocument {
				continue
			}
			sd := v.Document()
			if curRV, err := sd.LookupErr("$cursor"); err == nil && curRV.Type == bson.TypeEmbeddedDocument {
				cursorNode := parseSingleMongoExplainDoc(ctx, curRV.Document(), &diagTracker)
				if cursorNode != nil {
					root.Children = append(root.Children, *cursorNode)
				}
				continue
			}
			elems, _ := sd.Elements()
			for _, el := range elems {
				if el.Key() == "nReturned" || el.Key() == "executionTimeMillisEstimate" {
					continue
				}
				node := executor.PlanNode{
					Op:     el.Key(),
					Detail: formatBriefBSONValue(el.Value()),
				}
				if nr, err := sd.LookupErr("nReturned"); err == nil {
					if n, ok := nr.AsInt64OK(); ok {
						nv := n
						node.Rows = &nv
					}
				}
				if msRV, err := sd.LookupErr("executionTimeMillisEstimate"); err == nil {
					if ms, ok := msRV.AsFloat64OK(); ok {
						node.SelfMs = &ms
					}
				}
				if strings.EqualFold(el.Key(), "$sort") {
					if usedDiskRV, err := sd.LookupErr("usedDisk"); err == nil && usedDiskRV.Type == bson.TypeBoolean && usedDiskRV.Boolean() {
						diagTracker.usedDisk = true
						node.Tag = i18n.T(ctx, "dba.mongo_explain_spilled")
						node.Hot = true
					}
				}
				root.Children = append(root.Children, node)
			}
		}
		res.Root = root
	} else if shardsRV, err := raw.LookupErr("shards"); err == nil && shardsRV.Type == bson.TypeEmbeddedDocument {
		// 2. Sharded explain (mongos)
		shardsDoc := shardsRV.Document()
		elems, _ := shardsDoc.Elements()
		res.Fanout = len(elems)
		root := executor.PlanNode{
			Op:       "SHARDED_MERGE",
			Detail:   i18n.T(ctx, "dba.mongo_explain_sharded_merge", len(elems)),
			Children: []executor.PlanNode{},
		}
		var maxMs float64
		for _, el := range elems {
			if el.Value().Type != bson.TypeEmbeddedDocument {
				continue
			}
			shardNode := parseSingleMongoExplainDoc(ctx, el.Value().Document(), &diagTracker)
			if shardNode != nil {
				shardNode.Relation = el.Key()
				shardNode.Detail = fmt.Sprintf("[%s] %s", el.Key(), shardNode.Detail)
				if shardNode.SelfMs != nil && *shardNode.SelfMs > maxMs {
					maxMs = *shardNode.SelfMs
				}
				root.Children = append(root.Children, *shardNode)
			}
		}
		if maxMs > 0 {
			res.TotalMs = &maxMs
			res.ShardMs = &maxMs
		}
		res.Root = root
	} else {
		// 3. Single-shard / standalone / replica set
		root := parseSingleMongoExplainDoc(ctx, raw, &diagTracker)
		if root == nil {
			root = &executor.PlanNode{Op: "EXPLAIN", Detail: i18n.T(ctx, "dba.mongo_explain_unrecognized")}
		}
		res.Root = *root
		if root.SelfMs != nil {
			res.TotalMs = root.SelfMs
			res.ShardMs = root.SelfMs
		}
	}

	// Build diagnostics
	if diagTracker.collScan {
		res.Diagnostics = append(res.Diagnostics, executor.PlanDiagnostic{
			Level:  "warn",
			Code:   "collscan",
			Title:  i18n.T(ctx, "dba.mongo_diag_collscan_title"),
			Detail: i18n.T(ctx, "dba.mongo_diag_collscan_detail", dbName, collName),
			SQL:    fmt.Sprintf("%s.createIndex({ /* filter_field: 1, sort_field: 1 */ })", mongoCollShellAccessor(collName)),
		})
	}
	if diagTracker.totalDocsExamined > 100 && diagTracker.totalDocsExamined > diagTracker.nReturned*100 {
		res.Diagnostics = append(res.Diagnostics, executor.PlanDiagnostic{
			Level:  "warn",
			Code:   "high_scan_ratio",
			Title:  i18n.T(ctx, "dba.mongo_diag_ratio_title"),
			Detail: i18n.T(ctx, "dba.mongo_diag_ratio_detail", diagTracker.totalDocsExamined, diagTracker.nReturned),
		})
	}
	if diagTracker.memSort {
		res.Diagnostics = append(res.Diagnostics, executor.PlanDiagnostic{
			Level:  "warn",
			Code:   "mem_sort",
			Title:  i18n.T(ctx, "dba.mongo_diag_memsort_title"),
			Detail: i18n.T(ctx, "dba.mongo_diag_memsort_detail"),
		})
	}
	if diagTracker.usedDisk {
		res.Diagnostics = append(res.Diagnostics, executor.PlanDiagnostic{
			Level:  "warn",
			Code:   "used_disk",
			Title:  i18n.T(ctx, "dba.mongo_diag_disk_title"),
			Detail: i18n.T(ctx, "dba.mongo_diag_disk_detail"),
		})
	}
	if diagTracker.rejectedCount > 0 {
		res.Diagnostics = append(res.Diagnostics, executor.PlanDiagnostic{
			Level:  "info",
			Code:   "rejected_plans",
			Title:  i18n.T(ctx, "dba.mongo_diag_rejected_title", diagTracker.rejectedCount),
			Detail: strings.Join(diagTracker.rejectedSummaries, "；"),
		})
	}
	return res, nil
}

type mongoExplainDiagAcc struct {
	collScan          bool
	memSort           bool
	usedDisk          bool
	totalDocsExamined int64
	nReturned         int64
	rejectedCount     int
	rejectedSummaries []string
}

func parseSingleMongoExplainDoc(ctx context.Context, doc bson.Raw, acc *mongoExplainDiagAcc) *executor.PlanNode {
	// Check rejectedPlans count
	if qp, err := doc.LookupErr("queryPlanner"); err == nil && qp.Type == bson.TypeEmbeddedDocument {
		qpDoc := qp.Document()
		if rej, err := qpDoc.LookupErr("rejectedPlans"); err == nil && rej.Type == bson.TypeArray {
			vals, _ := rej.Array().Values()
			acc.rejectedCount += len(vals)
			for i, v := range vals {
				if i >= 3 || v.Type != bson.TypeEmbeddedDocument {
					continue
				}
				acc.rejectedSummaries = append(acc.rejectedSummaries, summarizePlanStage(v.Document()))
			}
		}
	}

	// Prefer executionStats.executionStages when available (analyze mode)
	if esRV, err := doc.LookupErr("executionStats"); err == nil && esRV.Type == bson.TypeEmbeddedDocument {
		esDoc := esRV.Document()
		if nRetRV, err := esDoc.LookupErr("nReturned"); err == nil {
			if n, ok := nRetRV.AsInt64OK(); ok {
				acc.nReturned += n
			}
		}
		if docsExRV, err := esDoc.LookupErr("totalDocsExamined"); err == nil {
			if n, ok := docsExRV.AsInt64OK(); ok {
				acc.totalDocsExamined += n
			}
		}
		if stageRV, err := esDoc.LookupErr("executionStages"); err == nil && stageRV.Type == bson.TypeEmbeddedDocument {
			node := parseMongoStageTree(ctx, stageRV.Document(), acc)
			if msRV, err := esDoc.LookupErr("executionTimeMillis"); err == nil {
				if ms, ok := msRV.AsFloat64OK(); ok {
					node.SelfMs = &ms
				}
			}
			// Check SBE slotBasedPlan hint
			if qpRV, err := doc.LookupErr("queryPlanner"); err == nil && qpRV.Type == bson.TypeEmbeddedDocument {
				if wpRV, err := qpRV.Document().LookupErr("winningPlan"); err == nil && wpRV.Type == bson.TypeEmbeddedDocument {
					if _, err := wpRV.Document().LookupErr("slotBasedPlan"); err == nil {
						if node.Tag == "" {
							node.Tag = "SBE"
						} else {
							node.Tag += " · SBE"
						}
					}
				}
			}
			return node
		}
	}

	// Fallback to queryPlanner.winningPlan (Classic or 7.0+ SBE queryPlan)
	if qpRV, err := doc.LookupErr("queryPlanner"); err == nil && qpRV.Type == bson.TypeEmbeddedDocument {
		if wpRV, err := qpRV.Document().LookupErr("winningPlan"); err == nil && wpRV.Type == bson.TypeEmbeddedDocument {
			wpDoc := wpRV.Document()
			if innerQP, err := wpDoc.LookupErr("queryPlan"); err == nil && innerQP.Type == bson.TypeEmbeddedDocument {
				node := parseMongoStageTree(ctx, innerQP.Document(), acc)
				if node.Tag == "" {
					node.Tag = "SBE"
				}
				return node
			}
			return parseMongoStageTree(ctx, wpDoc, acc)
		}
	}
	return nil
}

func summarizePlanStage(stageDoc bson.Raw) string {
	name := ""
	if rv, err := stageDoc.LookupErr("stage"); err == nil {
		name = rv.StringValue()
	} else if inner, err := stageDoc.LookupErr("queryPlan"); err == nil && inner.Type == bson.TypeEmbeddedDocument {
		return summarizePlanStage(inner.Document())
	}
	if ix, err := stageDoc.LookupErr("indexName"); err == nil {
		return fmt.Sprintf("%s(%s)", name, ix.StringValue())
	}
	if in, err := stageDoc.LookupErr("inputStage"); err == nil && in.Type == bson.TypeEmbeddedDocument {
		return name + " <- " + summarizePlanStage(in.Document())
	}
	return name
}

func parseMongoStageTree(ctx context.Context, stageDoc bson.Raw, acc *mongoExplainDiagAcc) *executor.PlanNode {
	stageName := "STAGE"
	if rv, err := stageDoc.LookupErr("stage"); err == nil && rv.Type == bson.TypeString {
		stageName = rv.StringValue()
	}

	var details []string
	if ix, err := stageDoc.LookupErr("indexName"); err == nil && ix.Type == bson.TypeString {
		details = append(details, "index="+ix.StringValue())
	}
	if kp, err := stageDoc.LookupErr("keyPattern"); err == nil {
		details = append(details, "key="+formatBriefBSONValue(kp))
	}
	if sp, err := stageDoc.LookupErr("sortPattern"); err == nil {
		details = append(details, "sort="+formatBriefBSONValue(sp))
	}
	if dir, err := stageDoc.LookupErr("direction"); err == nil && dir.Type == bson.TypeString {
		details = append(details, dir.StringValue())
	}
	if docsEx, err := stageDoc.LookupErr("docsExamined"); err == nil {
		if n, ok := docsEx.AsInt64OK(); ok {
			details = append(details, fmt.Sprintf("docsExamined=%d", n))
		}
	}
	if keysEx, err := stageDoc.LookupErr("keysExamined"); err == nil {
		if n, ok := keysEx.AsInt64OK(); ok {
			details = append(details, fmt.Sprintf("keysExamined=%d", n))
		}
	}

	node := &executor.PlanNode{
		Op:     stageName,
		Detail: strings.Join(details, " · "),
	}
	if nRet, err := stageDoc.LookupErr("nReturned"); err == nil {
		if n, ok := nRet.AsInt64OK(); ok {
			nv := n
			node.Rows = &nv
		}
	}
	if msRV, err := stageDoc.LookupErr("executionTimeMillisEstimate"); err == nil {
		if ms, ok := msRV.AsFloat64OK(); ok {
			node.SelfMs = &ms
		}
	}

	upper := strings.ToUpper(stageName)
	if upper == "COLLSCAN" {
		acc.collScan = true
		node.Tag = i18n.T(ctx, "dba.mongo_tag_full_scan")
		node.TagKind = "full_scan"
		node.Hot = true
	} else if upper == "SORT" || upper == "SORT_KEY_GENERATOR" {
		if upper == "SORT" {
			acc.memSort = true
			node.Tag = i18n.T(ctx, "dba.mongo_tag_mem_sort")
			node.Hot = true
		}
	}
	if usedDiskRV, err := stageDoc.LookupErr("usedDisk"); err == nil && usedDiskRV.Type == bson.TypeBoolean && usedDiskRV.Boolean() {
		acc.usedDisk = true
		node.Tag = i18n.T(ctx, "dba.mongo_explain_spilled")
		node.Hot = true
	}

	if inRV, err := stageDoc.LookupErr("inputStage"); err == nil && inRV.Type == bson.TypeEmbeddedDocument {
		if ch := parseMongoStageTree(ctx, inRV.Document(), acc); ch != nil {
			node.Children = append(node.Children, *ch)
		}
	}
	if insRV, err := stageDoc.LookupErr("inputStages"); err == nil && insRV.Type == bson.TypeArray {
		vals, _ := insRV.Array().Values()
		for _, v := range vals {
			if v.Type == bson.TypeEmbeddedDocument {
				if ch := parseMongoStageTree(ctx, v.Document(), acc); ch != nil {
					node.Children = append(node.Children, *ch)
				}
			}
		}
	}
	return node
}

func formatBriefBSONValue(rv bson.RawValue) string {
	ej, err := driver.BSONValueToCanonicalEJSON(rv)
	if err != nil {
		return rv.String()
	}
	if len(ej) > 100 {
		return ej[:97] + "..."
	}
	return ej
}

// ---------- Object Inspector, $indexStats & Two-Step Index Governance ----------

func enrichMongoObject(ctx context.Context, drv driver.DBDriver, dbName, collName string, out *ObjectDetail) {
	md, ok := drv.(*driver.MongoDriver)
	if !ok {
		return
	}
	if dbName == "" {
		dbName = md.Profile().Database
	}
	if dbName == "" {
		dbName = "test"
	}
	db := md.Client().Database(dbName)
	coll := db.Collection(collName)

	// 1. Collection options & validator
	if cur, err := db.ListCollections(ctx, bson.D{{Key: "name", Value: collName}}); err == nil {
		if cur.Next(ctx) {
			var spec struct {
				Type    string   `bson:"type"`
				Options bson.Raw `bson:"options"`
			}
			if cur.Decode(&spec) == nil && len(spec.Options) > 0 {
				if rv, err := spec.Options.LookupErr("capped"); err == nil && rv.Type == bson.TypeBoolean && rv.Boolean() {
					out.StorageSummary["capped"] = "true"
				}
				if rv, err := spec.Options.LookupErr("size"); err == nil {
					if n, ok := rv.AsInt64OK(); ok {
						out.StorageSummary["maxSize"] = fmt.Sprintf("%d", n)
					}
				}
				if rv, err := spec.Options.LookupErr("timeseries"); err == nil {
					out.StorageSummary["timeseries"] = formatBriefBSONValue(rv)
				}
				if rv, err := spec.Options.LookupErr("validator"); err == nil {
					if ej, merr := driver.BSONValueToCanonicalEJSON(rv); merr == nil {
						out.EngineMeta["validatorJson"] = ej
					}
				}
				if rv, err := spec.Options.LookupErr("validationLevel"); err == nil && rv.Type == bson.TypeString {
					out.EngineMeta["validationLevel"] = rv.StringValue()
				}
				if rv, err := spec.Options.LookupErr("validationAction"); err == nil && rv.Type == bson.TypeString {
					out.EngineMeta["validationAction"] = rv.StringValue()
				}
			}
		}
		_ = cur.Close(ctx)
	}

	// 2. $indexStats (access counts, node-local)
	opsByIdx := map[string]int64{}
	sinceByIdx := map[string]string{}
	idxHost := ""
	if stCur, err := coll.Aggregate(ctx, bson.A{bson.D{{Key: "$indexStats", Value: bson.D{}}}}); err == nil {
		for stCur.Next(ctx) {
			var row struct {
				Name     string `bson:"name"`
				Host     string `bson:"host"`
				Accesses struct {
					Ops   int64     `bson:"ops"`
					Since time.Time `bson:"since"`
				} `bson:"accesses"`
			}
			if stCur.Decode(&row) == nil && row.Name != "" {
				opsByIdx[row.Name] = row.Accesses.Ops
				if !row.Accesses.Since.IsZero() {
					sinceByIdx[row.Name] = row.Accesses.Since.UTC().Format(time.RFC3339)
				}
				if idxHost == "" {
					idxHost = row.Host
				}
			}
		}
		_ = stCur.Close(ctx)
	}
	out.IndexCaveats = append(out.IndexCaveats, i18n.T(ctx, "dba.mongo_idx_caveat"))
	if idxHost != "" {
		out.EngineMeta["indexStatsHost"] = idxHost
	}

	// 3. $collStats storageStats (sizes + indexSizes)
	idxSizes := map[string]int64{}
	if csCur, err := coll.Aggregate(ctx, bson.A{bson.D{{Key: "$collStats", Value: bson.D{{Key: "storageStats", Value: bson.D{}}}}}}); err == nil {
		if csCur.Next(ctx) {
			var cs struct {
				StorageStats struct {
					Count          int64            `bson:"count"`
					Size           int64            `bson:"size"`
					StorageSize    int64            `bson:"storageSize"`
					TotalIndexSize int64            `bson:"totalIndexSize"`
					IndexSizes     map[string]int64 `bson:"indexSizes"`
				} `bson:"storageStats"`
			}
			if csCur.Decode(&cs) == nil {
				out.EstimatedRow = cs.StorageStats.Count
				out.StorageSummary["dataBytes"] = strconv.FormatInt(cs.StorageStats.Size, 10)
				out.StorageSummary["storageBytes"] = strconv.FormatInt(cs.StorageStats.StorageSize, 10)
				out.StorageSummary["indexBytes"] = strconv.FormatInt(cs.StorageStats.TotalIndexSize, 10)
				idxSizes = cs.StorageStats.IndexSizes
			}
		}
		_ = csCur.Close(ctx)
	}

	// 4. listIndexes detail
	if ixCur, err := coll.Indexes().List(ctx); err == nil {
		for ixCur.Next(ctx) {
			var raw bson.Raw
			if ixCur.Decode(&raw) != nil {
				continue
			}
			name := ""
			if rv, err := raw.LookupErr("name"); err == nil {
				name = rv.StringValue()
			}
			unique := false
			if rv, err := raw.LookupErr("unique"); err == nil && rv.Type == bson.TypeBoolean {
				unique = rv.Boolean()
			}
			hidden := false
			if rv, err := raw.LookupErr("hidden"); err == nil && rv.Type == bson.TypeBoolean {
				hidden = rv.Boolean()
			}
			var cols []string
			keyLit := "{}"
			if rv, err := raw.LookupErr("key"); err == nil && rv.Type == bson.TypeEmbeddedDocument {
				if lit, _, lerr := driver.BSONRawValueToShellLiteral(rv); lerr == nil {
					keyLit = lit
				}
				elems, _ := rv.Document().Elements()
				for _, el := range elems {
					cols = append(cols, el.Key())
				}
			}
			partial := ""
			if rv, err := raw.LookupErr("partialFilterExpression"); err == nil {
				partial, _ = driver.BSONValueToCanonicalEJSON(rv)
			}
			isPK := name == "_id_"
			var szPtr *int64
			if sz, ok := idxSizes[name]; ok {
				v := sz
				szPtr = &v
			}
			var scanPtr *int64
			unused := false
			if ops, ok := opsByIdx[name]; ok {
				v := ops
				scanPtr = &v
				unused = ops == 0 && !isPK
			}
			idxType := "BTREE"
			if rv, err := raw.LookupErr("expireAfterSeconds"); err == nil {
				if n, ok := rv.AsInt64OK(); ok {
					idxType = fmt.Sprintf("TTL(%ds)", n)
				}
			}
			dropSQL := ""
			if !isPK {
				dropSQL = fmt.Sprintf("%s.dropIndex(%q)", mongoCollShellAccessor(collName), name)
			}
			out.IndexStats = append(out.IndexStats, InspectorIndexStat{
				Name:         name,
				Columns:      cols,
				Unique:       unique,
				Primary:      isPK,
				IndexType:    idxType,
				Visible:      !hidden,
				Valid:        true,
				SizeBytes:    szPtr,
				ScanCount:    scanPtr,
				Unused:       unused,
				PartialWhere: partial,
				Definition:   fmt.Sprintf("%s.createIndex(%s, { name: %q })", mongoCollShellAccessor(collName), keyLit, name),
				DropHintSQL:  dropSQL,
			})
		}
		_ = ixCur.Close(ctx)
	}
}

func scriptMongoObject(ctx context.Context, drv driver.DBDriver, path driver.CatalogPath) (string, error) {
	det, err := drv.DescribeTable(ctx, path.Catalog, path.Name)
	if err != nil {
		return "", err
	}
	var lines []string
	lines = append(lines, fmt.Sprintf("db.createCollection(%q);", det.Table))
	for _, ix := range det.Indexes {
		if ix.Name == "_id_" {
			continue
		}
		var keys []string
		for _, c := range ix.Columns {
			keys = append(keys, fmt.Sprintf("%q: 1", c))
		}
		opts := fmt.Sprintf("{ name: %q", ix.Name)
		if ix.Unique {
			opts += ", unique: true"
		}
		opts += " }"
		lines = append(lines, fmt.Sprintf("%s.createIndex({ %s }, %s);", mongoCollShellAccessor(det.Table), strings.Join(keys, ", "), opts))
	}
	return strings.Join(lines, "\n"), nil
}

func computeMongoObjectFingerprint(ctx context.Context, drv *driver.MongoDriver, dbName, collName string) (string, bool, error) {
	if dbName == "" {
		dbName = drv.Profile().Database
	}
	if dbName == "" {
		dbName = "test"
	}
	db := drv.Client().Database(dbName)
	cur, err := db.ListCollections(ctx, bson.D{{Key: "name", Value: collName}})
	if err != nil {
		return "", false, err
	}
	exists := cur.Next(ctx)
	var optBytes []byte
	if exists {
		optBytes = cur.Current
	}
	_ = cur.Close(ctx)
	if !exists {
		return "", false, nil
	}

	var idxSig []string
	if ixCur, err := db.Collection(collName).Indexes().List(ctx); err == nil {
		for ixCur.Next(ctx) {
			ej, _ := driver.BSONRawToCanonicalEJSON(ixCur.Current)
			idxSig = append(idxSig, ej)
		}
		_ = ixCur.Close(ctx)
	}
	sort.Strings(idxSig)
	h := sha256.Sum256(append(optBytes, []byte(strings.Join(idxSig, "|"))...))
	return hex.EncodeToString(h[:12]), true, nil
}

// PlanMongoIndexAction builds a reviewable two-step index maintenance ChangePlan (English locale).
func PlanMongoIndexAction(drv driver.DBDriver, dbName, collName, indexName, action string) (*ChangePlan, error) {
	return PlanMongoIndexActionWithLocale(drv, dbName, collName, indexName, action, i18n.LocaleEN)
}

// PlanMongoIndexActionWithLocale builds a reviewable two-step index maintenance ChangePlan using loc.
func PlanMongoIndexActionWithLocale(drv driver.DBDriver, dbName, collName, indexName, action string, loc i18n.Locale) (*ChangePlan, error) {
	if strings.TrimSpace(collName) == "" || strings.TrimSpace(indexName) == "" {
		return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.mongo_idx_missing_args"))
	}
	if indexName == "_id_" {
		return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.mongo_idx_protect_id"))
	}
	if dbName == "" {
		dbName = drv.Profile().Database
	}
	if dbName == "" {
		dbName = "test"
	}
	env := drv.Profile().Env
	switch action {
	case "hide", "unhide":
		hide := action == "hide"
		stmt := fmt.Sprintf("db.runCommand({ collMod: %q, index: { name: %q, hidden: %t } })", collName, indexName, hide)
		rb := fmt.Sprintf("db.runCommand({ collMod: %q, index: { name: %q, hidden: %t } })", collName, indexName, !hide)
		title := i18n.TLocale(loc, "dba.mongo_idx_hide_title", collName, indexName)
		if !hide {
			title = i18n.TLocale(loc, "dba.mongo_idx_unhide_title", collName, indexName)
		}
		return &ChangePlan{
			ConnID:         drv.Profile().ID,
			Kind:           "mongo_index",
			Schema:         dbName,
			Engine:         driver.DialectMongoDB,
			Env:            env,
			Title:          title,
			TargetObject:   collName + "." + indexName,
			Risk:           RiskLow,
			ConfirmMode:    ConfirmModeFor(env, RiskLow),
			Steps:          []PlanStep{{Index: 1, Title: title, Statement: stmt, Lock: LockNone}},
			CombinedScript: stmt,
			RollbackScript: rb,
		}, nil
	case "drop":
		stmt := fmt.Sprintf("%s.dropIndex(%q)", mongoCollShellAccessor(collName), indexName)
		return &ChangePlan{
			ConnID:         drv.Profile().ID,
			Kind:           "mongo_index",
			Schema:         dbName,
			Engine:         driver.DialectMongoDB,
			Env:            env,
			Title:          i18n.TLocale(loc, "dba.mongo_idx_drop_title", collName, indexName),
			TargetObject:   collName + "." + indexName,
			Risk:           RiskDestructive,
			ConfirmMode:    ConfirmModeFor(env, RiskDestructive),
			Warnings:       []string{i18n.TLocale(loc, "dba.mongo_idx_drop_warn")},
			Steps:          []PlanStep{{Index: 1, Title: i18n.TLocale(loc, "dba.mongo_idx_drop_step"), Statement: stmt, Lock: LockMetadata}},
			CombinedScript: stmt,
		}, nil
	default:
		return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.mongo_idx_unknown_action", action))
	}
}

// MongoCollectionActionParams configures collection-level lifecycle operations in PlanMongoCollectionActionWithLocale.
type MongoCollectionActionParams struct {
	TargetName    string `json:"targetName,omitempty"`
	DropTarget    bool   `json:"dropTarget,omitempty"`
	PipelineEJSON string `json:"pipelineEjson,omitempty"`
	FullValidate  bool   `json:"fullValidate,omitempty"`
}

// PlanMongoCollectionActionWithLocale builds a reviewable ChangePlan for rename, duplicate, createView, validate, compact, clear, or drop.
func PlanMongoCollectionActionWithLocale(drv driver.DBDriver, dbName, collName, action string, params MongoCollectionActionParams, loc i18n.Locale) (*ChangePlan, error) {
	if strings.TrimSpace(collName) == "" {
		return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.mongo_coll_missing"))
	}
	if dbName == "" {
		dbName = drv.Profile().Database
	}
	if dbName == "" {
		dbName = "test"
	}
	env := drv.Profile().Env
	collRef := mongoCollShellAccessor(collName)
	target := strings.TrimSpace(params.TargetName)

	switch strings.TrimSpace(action) {
	case "rename":
		if target == "" {
			return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.mongo_coll_missing_target"))
		}
		stmt := fmt.Sprintf("%s.renameCollection(%q, %t)", collRef, target, params.DropTarget)
		rb := fmt.Sprintf("%s.renameCollection(%q, false)", mongoCollShellAccessor(target), collName)
		title := i18n.TLocale(loc, "dba.mongo_coll_rename_title", collName, target)
		risk := RiskHigh
		targetObj := collName
		var warnings []string
		if params.DropTarget {
			risk = RiskDestructive
			targetObj = target
			warnings = append(warnings, i18n.TLocale(loc, "dba.mongo_coll_rename_drop_warn", target))
		}
		return &ChangePlan{
			ConnID:         drv.Profile().ID,
			Kind:           "mongo_collection",
			Schema:         dbName,
			Engine:         driver.DialectMongoDB,
			Env:            env,
			Title:          title,
			TargetObject:   targetObj,
			Risk:           risk,
			ConfirmMode:    ConfirmModeFor(env, risk),
			Warnings:       warnings,
			Steps:          []PlanStep{{Index: 1, Title: title, Statement: stmt, Lock: LockMetadata}},
			CombinedScript: stmt,
			RollbackScript: rb,
		}, nil

	case "duplicate":
		if target == "" {
			target = collName + "_copy"
		}
		stmt := fmt.Sprintf("%s.aggregate([{ $match: {} }, { $out: %q }])", collRef, target)
		rb := fmt.Sprintf("%s.drop()", mongoCollShellAccessor(target))
		title := i18n.TLocale(loc, "dba.mongo_coll_duplicate_title", collName, target)
		return &ChangePlan{
			ConnID:         drv.Profile().ID,
			Kind:           "mongo_collection",
			Schema:         dbName,
			Engine:         driver.DialectMongoDB,
			Env:            env,
			Title:          title,
			TargetObject:   collName,
			Risk:           RiskHigh,
			ConfirmMode:    ConfirmModeFor(env, RiskHigh),
			Warnings:       []string{i18n.TLocale(loc, "dba.mongo_coll_duplicate_warn", target)},
			Steps:          []PlanStep{{Index: 1, Title: title, Statement: stmt, Lock: LockNone}},
			CombinedScript: stmt,
			RollbackScript: rb,
		}, nil

	case "createView":
		if target == "" {
			target = collName + "_view"
		}
		pipe := strings.TrimSpace(params.PipelineEJSON)
		if pipe == "" {
			pipe = "[]"
		}
		rv, err := driver.EJSONValueToRawValue([]byte(pipe))
		if err != nil || rv.Type != bson.TypeArray {
			if err != nil {
				return nil, fmt.Errorf("%s: %w", i18n.TLocale(loc, "dba.mongo_coll_bad_pipeline"), err)
			}
			return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.mongo_coll_bad_pipeline"))
		}
		elems, err := rv.Array().Values()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", i18n.TLocale(loc, "dba.mongo_coll_bad_pipeline"), err)
		}
		cleanStages := make([]string, 0, len(elems))
		for _, el := range elems {
			if el.Type != bson.TypeEmbeddedDocument {
				return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.mongo_coll_bad_pipeline"))
			}
			stageLit, _, merr := driver.BSONRawValueToShellLiteral(el)
			if merr != nil {
				return nil, fmt.Errorf("%s: %w", i18n.TLocale(loc, "dba.mongo_coll_bad_pipeline"), merr)
			}
			cleanStages = append(cleanStages, stageLit)
		}
		safePipe := "[" + strings.Join(cleanStages, ", ") + "]"
		stmt := fmt.Sprintf("db.createView(%q, %q, %s)", target, collName, safePipe)
		rb := fmt.Sprintf("%s.drop()", mongoCollShellAccessor(target))
		title := i18n.TLocale(loc, "dba.mongo_coll_view_title", target, collName)
		return &ChangePlan{
			ConnID:         drv.Profile().ID,
			Kind:           "mongo_collection",
			Schema:         dbName,
			Engine:         driver.DialectMongoDB,
			Env:            env,
			Title:          title,
			TargetObject:   target,
			Risk:           RiskLow,
			ConfirmMode:    ConfirmModeFor(env, RiskLow),
			Steps:          []PlanStep{{Index: 1, Title: title, Statement: stmt, Lock: LockMetadata}},
			CombinedScript: stmt,
			RollbackScript: rb,
		}, nil

	case "validate":
		stmt := fmt.Sprintf("%s.validate({ background: true })", collRef)
		if params.FullValidate {
			stmt = fmt.Sprintf("%s.validate({ full: true })", collRef)
		}
		title := i18n.TLocale(loc, "dba.mongo_coll_validate_title", collName)
		return &ChangePlan{
			ConnID:         drv.Profile().ID,
			Kind:           "mongo_collection",
			Schema:         dbName,
			Engine:         driver.DialectMongoDB,
			Env:            env,
			Title:          title,
			TargetObject:   collName,
			Risk:           RiskRead,
			ConfirmMode:    ConfirmModeFor(env, RiskRead),
			Warnings:       []string{i18n.TLocale(loc, "dba.mongo_coll_validate_warn")},
			Steps:          []PlanStep{{Index: 1, Title: title, Statement: stmt, Lock: LockMetadata}},
			CombinedScript: stmt,
		}, nil

	case "compact":
		stmt := fmt.Sprintf("%s.compact()", collRef)
		title := i18n.TLocale(loc, "dba.mongo_coll_compact_title", collName)
		return &ChangePlan{
			ConnID:         drv.Profile().ID,
			Kind:           "mongo_collection",
			Schema:         dbName,
			Engine:         driver.DialectMongoDB,
			Env:            env,
			Title:          title,
			TargetObject:   collName,
			Risk:           RiskHigh,
			ConfirmMode:    ConfirmModeFor(env, RiskHigh),
			Warnings:       []string{i18n.TLocale(loc, "dba.mongo_coll_compact_warn")},
			Steps:          []PlanStep{{Index: 1, Title: title, Statement: stmt, Lock: LockMetadata}},
			CombinedScript: stmt,
		}, nil

	case "clear":
		stmt := fmt.Sprintf("%s.deleteMany({})", collRef)
		title := i18n.TLocale(loc, "dba.mongo_coll_clear_title", collName)
		return &ChangePlan{
			ConnID:         drv.Profile().ID,
			Kind:           "mongo_collection",
			Schema:         dbName,
			Engine:         driver.DialectMongoDB,
			Env:            env,
			Title:          title,
			TargetObject:   collName,
			Risk:           RiskDestructive,
			ConfirmMode:    ConfirmModeFor(env, RiskDestructive),
			Warnings:       []string{i18n.TLocale(loc, "dba.mongo_coll_clear_warn")},
			Steps:          []PlanStep{{Index: 1, Title: title, Statement: stmt, Lock: LockNone}},
			CombinedScript: stmt,
		}, nil

	case "drop":
		stmt := fmt.Sprintf("%s.drop()", collRef)
		title := i18n.TLocale(loc, "dba.mongo_coll_drop_title", collName)
		return &ChangePlan{
			ConnID:         drv.Profile().ID,
			Kind:           "mongo_collection",
			Schema:         dbName,
			Engine:         driver.DialectMongoDB,
			Env:            env,
			Title:          title,
			TargetObject:   collName,
			Risk:           RiskDestructive,
			ConfirmMode:    ConfirmModeFor(env, RiskDestructive),
			Warnings:       []string{i18n.TLocale(loc, "dba.mongo_coll_drop_warn")},
			Steps:          []PlanStep{{Index: 1, Title: title, Statement: stmt, Lock: LockMetadata}},
			CombinedScript: stmt,
		}, nil

	default:
		return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.mongo_coll_unknown_action", action))
	}
}

// MongoCreateIndexKey specifies one ordered key in a compound/single MongoDB index.
type MongoCreateIndexKey struct {
	Field     string `json:"field"`
	Direction any    `json:"direction"` // 1, -1, "text", "hashed", "2dsphere"
}

// MongoCreateIndexSpec captures options for the Visual Create Index Wizard.
type MongoCreateIndexSpec struct {
	Keys               []MongoCreateIndexKey `json:"keys"`
	Name               string                `json:"name,omitempty"`
	Unique             bool                  `json:"unique,omitempty"`
	Sparse             bool                  `json:"sparse,omitempty"`
	Hidden             bool                  `json:"hidden,omitempty"`
	ExpireAfterSeconds *int64                `json:"expireAfterSeconds,omitempty"`
	PartialFilterEJSON string                `json:"partialFilterEjson,omitempty"`
	CollationLocale    string                `json:"collationLocale,omitempty"`
	CollationStrength  int                   `json:"collationStrength,omitempty"`
}

// PlanMongoCreateIndexWithLocale builds a reviewable ChangePlan for creating a MongoDB index.
func PlanMongoCreateIndexWithLocale(drv driver.DBDriver, dbName, collName string, spec MongoCreateIndexSpec, loc i18n.Locale) (*ChangePlan, error) {
	if strings.TrimSpace(collName) == "" {
		return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.mongo_coll_missing"))
	}
	if len(spec.Keys) == 0 {
		return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.mongo_create_idx_no_keys"))
	}
	if dbName == "" {
		dbName = drv.Profile().Database
	}
	if dbName == "" {
		dbName = "test"
	}

	var keyPairs []string
	var autoNameParts []string
	for _, k := range spec.Keys {
		fld := strings.TrimSpace(k.Field)
		if fld == "" {
			return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.mongo_create_idx_empty_field"))
		}
		dirLit := formatIndexDirectionLiteral(k.Direction)
		keyPairs = append(keyPairs, fmt.Sprintf("%q: %s", fld, dirLit))
		autoNameParts = append(autoNameParts, fmt.Sprintf("%s_%v", fld, strings.Trim(dirLit, `"`)))
	}

	idxName := strings.TrimSpace(spec.Name)
	if idxName == "" {
		idxName = "idx_" + strings.Join(autoNameParts, "_")
	}

	var optPairs []string
	optPairs = append(optPairs, fmt.Sprintf("name: %q", idxName))
	if spec.Unique {
		optPairs = append(optPairs, "unique: true")
	}
	if spec.Sparse {
		optPairs = append(optPairs, "sparse: true")
	}
	if spec.Hidden {
		optPairs = append(optPairs, "hidden: true")
	}
	var warnings []string
	if spec.ExpireAfterSeconds != nil {
		if *spec.ExpireAfterSeconds < 0 {
			return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.mongo_create_idx_ttl_neg"))
		}
		optPairs = append(optPairs, fmt.Sprintf("expireAfterSeconds: %d", *spec.ExpireAfterSeconds))
		if *spec.ExpireAfterSeconds == 0 {
			warnings = append(warnings, i18n.TLocale(loc, "dba.mongo_create_idx_ttl_zero_warn"))
		}
		if len(spec.Keys) != 1 {
			warnings = append(warnings, i18n.TLocale(loc, "dba.mongo_create_idx_ttl_warn"))
		}
	}
	if pfe := strings.TrimSpace(spec.PartialFilterEJSON); pfe != "" && pfe != "{}" {
		var pfeDoc bson.D
		if err := bson.UnmarshalExtJSON([]byte(pfe), false, &pfeDoc); err != nil {
			return nil, fmt.Errorf("%s: %w", i18n.TLocale(loc, "dba.mongo_create_idx_bad_partial"), err)
		}
		if shellPartial, _, err := driver.EJSONValueToShellLiteral([]byte(pfe)); err == nil {
			optPairs = append(optPairs, "partialFilterExpression: "+shellPartial)
		} else {
			optPairs = append(optPairs, "partialFilterExpression: "+pfe)
		}
	}
	if cl := strings.TrimSpace(spec.CollationLocale); cl != "" {
		strength := spec.CollationStrength
		if strength <= 0 {
			strength = 3
		}
		optPairs = append(optPairs, fmt.Sprintf("collation: { locale: %q, strength: %d }", cl, strength))
	}

	collRef := mongoCollShellAccessor(collName)
	stmt := fmt.Sprintf("%s.createIndex({ %s }, { %s })", collRef, strings.Join(keyPairs, ", "), strings.Join(optPairs, ", "))
	rb := fmt.Sprintf("%s.dropIndex(%q)", collRef, idxName)
	env := drv.Profile().Env
	if env == driver.EnvProd {
		warnings = append(warnings, i18n.TLocale(loc, "dba.mongo_create_idx_prod_warn"))
	}
	title := i18n.TLocale(loc, "dba.mongo_create_idx_title", collName, idxName)

	return &ChangePlan{
		ConnID:         drv.Profile().ID,
		Kind:           "mongo_create_index",
		Schema:         dbName,
		Engine:         driver.DialectMongoDB,
		Env:            env,
		Title:          title,
		TargetObject:   collName + "." + idxName,
		Risk:           RiskHigh,
		ConfirmMode:    ConfirmModeFor(env, RiskHigh),
		Warnings:       warnings,
		Steps:          []PlanStep{{Index: 1, Title: title, Statement: stmt, Lock: LockNone}},
		CombinedScript: stmt,
		RollbackScript: rb,
	}, nil
}

func formatIndexDirectionLiteral(dir any) string {
	switch v := dir.(type) {
	case string:
		s := strings.TrimSpace(v)
		switch s {
		case "1", "-1":
			return s
		case "asc":
			return "1"
		case "desc":
			return "-1"
		case "text", "hashed", "2dsphere", "2d":
			return fmt.Sprintf("%q", s)
		default:
			if n, err := strconv.Atoi(s); err == nil {
				if n < 0 {
					return "-1"
				}
				return "1"
			}
			return "1"
		}
	case float64:
		if v < 0 {
			return "-1"
		}
		return "1"
	case int:
		if v < 0 {
			return "-1"
		}
		return "1"
	case int32:
		if v < 0 {
			return "-1"
		}
		return "1"
	case int64:
		if v < 0 {
			return "-1"
		}
		return "1"
	default:
		return "1"
	}
}

func mongoCollShellAccessor(coll string) string {
	for i, r := range coll {
		isAlpha := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '_'
		isDigit := r >= '0' && r <= '9'
		if !(isAlpha || (i > 0 && isDigit)) {
			return fmt.Sprintf("db.getCollection(%q)", coll)
		}
	}
	return "db." + coll
}

// ---------- Schema Polymorphic Profiler & $jsonSchema Validator ----------

// SchemaTypeShare represents one BSON type occurrence share at a field path.
type SchemaTypeShare struct {
	BsonType string  `json:"bsonType"`
	Count    int     `json:"count"`
	Pct      float64 `json:"pct"`
}

// SchemaTopValue holds a Space-Saving frequent value sample.
type SchemaTopValue struct {
	Value string `json:"value"`
	Count int    `json:"count"`
}

// SchemaFieldProfile summarizes polymorphic distribution for one field path (depth <= 5).
type SchemaFieldProfile struct {
	Path        string            `json:"path"`
	Depth       int               `json:"depth"`
	Count       int               `json:"count"`
	PresencePct float64           `json:"presencePct"`
	Types       []SchemaTypeShare `json:"types"`
	Polymorphic bool              `json:"polymorphic"`
	MinValue    string            `json:"minValue,omitempty"`
	MaxValue    string            `json:"maxValue,omitempty"`
	TopValues   []SchemaTopValue  `json:"topValues,omitempty"`
}

// SchemaProfileReport holds the complete polymorphic schema analysis and synthesized $jsonSchema validator.
type SchemaProfileReport struct {
	ProfileID          string               `json:"profileId"`
	ConnID             string               `json:"connId"`
	DB                 string               `json:"db"`
	Collection         string               `json:"collection"`
	SampleSize         int                  `json:"sampleSize"`
	EstimatedTotal     int64                `json:"estimatedTotal"`
	RandomCursorUsed   bool                 `json:"randomCursorUsed"`
	LargeSampleWarning string               `json:"largeSampleWarning,omitempty"`
	DurationMs         int64                `json:"durationMs"`
	Fields             []SchemaFieldProfile `json:"fields"`
	CurrentValidator   string               `json:"currentValidator,omitempty"`
	ValidationLevel    string               `json:"validationLevel,omitempty"`
	ValidationAction   string               `json:"validationAction,omitempty"`
	DraftValidatorJSON string               `json:"draftValidatorJson"`
	CandidateRequired  []string             `json:"candidateRequired"`
}

// ValidatorPrecheckResult reports pre-deployment non-compliant document count.
type ValidatorPrecheckResult struct {
	NonCompliantCount int64  `json:"nonCompliantCount"`
	SampleFindMQL     string `json:"sampleFindMql"`
	DurationMs        int64  `json:"durationMs"`
}

// Space-Saving counter (Metwally et al.) keeping at most K=20 items in constant memory.
type spaceSavingCounter struct {
	cap   int
	items map[string]int
}

func newSpaceSavingCounter(k int) *spaceSavingCounter {
	return &spaceSavingCounter{cap: k, items: map[string]int{}}
}

func (s *spaceSavingCounter) Add(key string) {
	if key == "" {
		return
	}
	if _, ok := s.items[key]; ok {
		s.items[key]++
		return
	}
	if len(s.items) < s.cap {
		s.items[key] = 1
		return
	}
	// Replace item with minimum count
	minKey := ""
	minVal := math.MaxInt32
	for k, v := range s.items {
		if v < minVal {
			minVal = v
			minKey = k
		}
	}
	if minKey != "" {
		delete(s.items, minKey)
	}
	s.items[key] = minVal + 1
}

func (s *spaceSavingCounter) Top() []SchemaTopValue {
	out := make([]SchemaTopValue, 0, len(s.items))
	for k, v := range s.items {
		out = append(out, SchemaTopValue{Value: k, Count: v})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Value < out[j].Value
	})
	return out
}

// ProfileMongoDocuments aggregates field paths (depth <= 5, array paths as items[]), type shares, min/max, and Top-20 values.
func ProfileMongoDocuments(docs []bson.Raw) SchemaProfileReport {
	type fieldAcc struct {
		path      string
		depth     int
		order     int
		count     int
		typeCnt   map[string]int
		ss        *spaceSavingCounter
		minNum    *float64
		maxNum    *float64
		minNumStr string
		maxNumStr string
		minDate   *int64
		maxDate   *int64
		minDateS  string
		maxDateS  string
	}

	accs := map[string]*fieldAcc{}
	seq := 0

	getAcc := func(path string, depth int) *fieldAcc {
		if a, ok := accs[path]; ok {
			return a
		}
		seq++
		a := &fieldAcc{
			path:    path,
			depth:   depth,
			order:   seq,
			typeCnt: map[string]int{},
			ss:      newSpaceSavingCounter(20),
		}
		accs[path] = a
		return a
	}

	var walk func(doc bson.Raw, prefix string, depth int, seen map[string]bool)
	var walkValue func(path string, depth int, rv bson.RawValue, seen map[string]bool)

	walkValue = func(path string, depth int, rv bson.RawValue, seen map[string]bool) {
		if depth > 5 {
			return
		}
		a := getAcc(path, depth)
		if !seen[path] {
			seen[path] = true
			a.count++
		}
		bType := bsonTypeToJSONSchemaName(rv)
		a.typeCnt[bType]++

		switch rv.Type {
		case bson.TypeInt32, bson.TypeInt64, bson.TypeDouble, bson.TypeDecimal128:
			var f float64
			var s string
			switch rv.Type {
			case bson.TypeInt32:
				v := rv.Int32()
				f = float64(v)
				s = strconv.FormatInt(int64(v), 10)
			case bson.TypeInt64:
				v := rv.Int64()
				f = float64(v)
				s = strconv.FormatInt(v, 10)
			case bson.TypeDouble:
				f = rv.Double()
				s = strconv.FormatFloat(f, 'g', -1, 64)
			case bson.TypeDecimal128:
				s = rv.Decimal128().String()
				f, _ = strconv.ParseFloat(s, 64)
			}
			if !math.IsNaN(f) {
				if a.minNum == nil || f < *a.minNum {
					v := f
					a.minNum = &v
					a.minNumStr = s
				}
				if a.maxNum == nil || f > *a.maxNum {
					v := f
					a.maxNum = &v
					a.maxNumStr = s
				}
			}
		case bson.TypeDateTime:
			ms := rv.DateTime()
			iso := time.UnixMilli(ms).UTC().Format(time.RFC3339)
			if a.minDate == nil || ms < *a.minDate {
				v := ms
				a.minDate = &v
				a.minDateS = iso
			}
			if a.maxDate == nil || ms > *a.maxDate {
				v := ms
				a.maxDate = &v
				a.maxDateS = iso
			}
		case bson.TypeString, bson.TypeBoolean, bson.TypeObjectID:
			env := driver.BSONRawValueToEnvelope(rv)
			valStr := fmt.Sprintf("%v", env.V)
			if len(valStr) > 64 {
				valStr = valStr[:64] + "…"
			}
			a.ss.Add(valStr)
		case bson.TypeEmbeddedDocument:
			if depth < 5 {
				walk(rv.Document(), path, depth+1, seen)
			}
		case bson.TypeArray:
			if depth < 5 {
				vals, _ := rv.Array().Values()
				arrPath := path + "[]"
				for _, item := range vals {
					if item.Type == bson.TypeEmbeddedDocument {
						elemAcc := getAcc(arrPath, depth+1)
						if !seen[arrPath] {
							seen[arrPath] = true
							elemAcc.count++
						}
						elemAcc.typeCnt["object"]++
						walk(item.Document(), arrPath, depth+1, seen)
					} else {
						walkValue(arrPath, depth+1, item, seen)
					}
				}
			}
		}
	}

	walk = func(doc bson.Raw, prefix string, depth int, seen map[string]bool) {
		elems, err := doc.Elements()
		if err != nil {
			return
		}
		for _, el := range elems {
			p := el.Key()
			if prefix != "" {
				p = prefix + "." + el.Key()
			}
			walkValue(p, depth, el.Value(), seen)
		}
	}

	for _, doc := range docs {
		seen := map[string]bool{}
		walk(doc, "", 1, seen)
	}

	nDocs := max(1, len(docs))
	fields := make([]SchemaFieldProfile, 0, len(accs))
	var candidateReq []string
	topProps := map[string]any{}

	ordered := make([]*fieldAcc, 0, len(accs))
	for _, a := range accs {
		ordered = append(ordered, a)
	}
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].path == "_id" && ordered[j].path != "_id" {
			return true
		}
		if ordered[j].path == "_id" && ordered[i].path != "_id" {
			return false
		}
		return ordered[i].order < ordered[j].order
	})

	for _, a := range ordered {
		totalObs := 0
		for _, cnt := range a.typeCnt {
			totalObs += cnt
		}
		if totalObs == 0 {
			totalObs = 1
		}
		shares := make([]SchemaTypeShare, 0, len(a.typeCnt))
		nonNullTypes := 0
		var schemaTypes []string
		for bt, cnt := range a.typeCnt {
			pct := math.Round(float64(cnt)/float64(totalObs)*1000) / 10
			shares = append(shares, SchemaTypeShare{BsonType: bt, Count: cnt, Pct: pct})
			if bt != "null" {
				nonNullTypes++
			}
			if pct >= 1.0 {
				schemaTypes = append(schemaTypes, bt)
			}
		}
		sort.Slice(shares, func(i, j int) bool {
			if shares[i].Count != shares[j].Count {
				return shares[i].Count > shares[j].Count
			}
			return shares[i].BsonType < shares[j].BsonType
		})
		sort.Strings(schemaTypes)

		presPct := math.Round(float64(a.count)/float64(nDocs)*1000) / 10
		if len(docs) == 0 {
			presPct = 0
		}

		minV := a.minNumStr
		maxV := a.maxNumStr
		if minV == "" {
			minV = a.minDateS
			maxV = a.maxDateS
		}

		fp := SchemaFieldProfile{
			Path:        a.path,
			Depth:       a.depth,
			Count:       a.count,
			PresencePct: presPct,
			Types:       shares,
			Polymorphic: nonNullTypes >= 2,
			MinValue:    minV,
			MaxValue:    maxV,
			TopValues:   a.ss.Top(),
		}
		fields = append(fields, fp)

		if a.depth == 1 && !strings.HasSuffix(a.path, "[]") {
			if a.count == len(docs) && len(docs) > 0 {
				candidateReq = append(candidateReq, a.path)
			}
			if len(schemaTypes) == 1 {
				topProps[a.path] = map[string]any{"bsonType": schemaTypes[0]}
			} else if len(schemaTypes) > 1 {
				topProps[a.path] = map[string]any{"bsonType": schemaTypes}
			}
		}
	}

	draftSchema := map[string]any{
		"$jsonSchema": map[string]any{
			"bsonType":   "object",
			"required":   candidateReq,
			"properties": topProps,
		},
	}
	draftBytes, _ := json.MarshalIndent(draftSchema, "", "  ")

	return SchemaProfileReport{
		SampleSize:         len(docs),
		Fields:             fields,
		DraftValidatorJSON: string(draftBytes),
		CandidateRequired:  candidateReq,
	}
}

func bsonTypeToJSONSchemaName(rv bson.RawValue) string {
	switch rv.Type {
	case bson.TypeObjectID:
		return "objectId"
	case bson.TypeInt32:
		return "int"
	case bson.TypeInt64:
		return "long"
	case bson.TypeDouble:
		return "double"
	case bson.TypeDecimal128:
		return "decimal"
	case bson.TypeString:
		return "string"
	case bson.TypeBoolean:
		return "bool"
	case bson.TypeDateTime:
		return "date"
	case bson.TypeTimestamp:
		return "timestamp"
	case bson.TypeBinary:
		return "binData"
	case bson.TypeRegex:
		return "regex"
	case bson.TypeArray:
		return "array"
	case bson.TypeEmbeddedDocument:
		return "object"
	case bson.TypeNull:
		return "null"
	default:
		return strings.ToLower(rv.Type.String())
	}
}

// RunMongoSchemaProfile samples N documents using WiredTiger random-cursor $sample on secondaryPreferred.
func RunMongoSchemaProfile(ctx context.Context, drv *driver.MongoDriver, dbName, collName string, size int, rep *jobs.Reporter) (*SchemaProfileReport, error) {
	start := time.Now()
	if dbName == "" {
		dbName = drv.Profile().Database
	}
	if dbName == "" {
		dbName = "test"
	}
	if size <= 0 {
		size = 1000
	}
	if size > 10000 {
		size = 10000
	}

	if rep != nil {
		rep.Log(i18n.T(ctx, "dba.mongo_prof_start", dbName, collName, size))
		rep.SetProgress(0.1, 1, 10)
	}

	rp, _ := driver.ReadPrefFromString("secondaryPreferred", drv.Config().MaxStalenessSeconds)
	dbOpts := options.Database()
	if rp != nil {
		dbOpts.SetReadPreference(rp)
	}
	db := drv.Client().Database(dbName, dbOpts)
	coll := db.Collection(collName)

	estTotal, _ := coll.EstimatedDocumentCount(ctx)
	randomCursor := estTotal > 0 && float64(size) < float64(estTotal)*0.05
	largeWarn := ""
	if estTotal > 0 && !randomCursor {
		largeWarn = i18n.T(ctx, "dba.mongo_prof_large_warn", size, estTotal)
	}

	cur, err := coll.Aggregate(ctx, bson.A{bson.D{{Key: "$sample", Value: bson.D{{Key: "size", Value: size}}}}},
		options.Aggregate().SetAllowDiskUse(false).SetComment("tf:schema-profile"))
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)

	var docs []bson.Raw
	for cur.Next(ctx) {
		cp := make(bson.Raw, len(cur.Current))
		copy(cp, cur.Current)
		docs = append(docs, cp)
	}
	if err := cur.Err(); err != nil {
		return nil, err
	}
	if rep != nil {
		rep.SetProgress(0.8, 8, 10)
	}

	report := ProfileMongoDocuments(docs)
	report.ProfileID = fmt.Sprintf("mprof-%d", time.Now().UnixNano())
	report.ConnID = drv.Profile().ID
	report.DB = dbName
	report.Collection = collName
	report.EstimatedTotal = estTotal
	report.RandomCursorUsed = randomCursor
	report.LargeSampleWarning = largeWarn
	report.DurationMs = time.Since(start).Milliseconds()

	// Read existing validator from listCollections
	if lCur, err := db.ListCollections(ctx, bson.D{{Key: "name", Value: collName}}); err == nil {
		if lCur.Next(ctx) {
			var sp struct {
				Options bson.Raw `bson:"options"`
			}
			if lCur.Decode(&sp) == nil && len(sp.Options) > 0 {
				if rv, err := sp.Options.LookupErr("validator"); err == nil {
					report.CurrentValidator, _ = driver.BSONValueToCanonicalEJSON(rv)
				}
				if rv, err := sp.Options.LookupErr("validationLevel"); err == nil && rv.Type == bson.TypeString {
					report.ValidationLevel = rv.StringValue()
				}
				if rv, err := sp.Options.LookupErr("validationAction"); err == nil && rv.Type == bson.TypeString {
					report.ValidationAction = rv.StringValue()
				}
			}
		}
		_ = lCur.Close(ctx)
	}

	if rep != nil {
		rep.SetProgress(1.0, 10, 10)
		rep.Log(i18n.T(ctx, "dba.mongo_prof_done", len(docs), len(report.Fields), report.DurationMs))
	}
	return &report, nil
}

// PrecheckMongoValidator runs countDocuments({ $nor: [<validator>] }) on secondaryPreferred before collMod rollout.
func PrecheckMongoValidator(ctx context.Context, drv *driver.MongoDriver, dbName, collName, validatorJSON string) (ValidatorPrecheckResult, error) {
	t0 := time.Now()
	if dbName == "" {
		dbName = drv.Profile().Database
	}
	if dbName == "" {
		dbName = "test"
	}
	var valDoc bson.D
	if err := bson.UnmarshalExtJSON([]byte(validatorJSON), false, &valDoc); err != nil {
		return ValidatorPrecheckResult{}, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.mongo_val_bad_json"), err)
	}
	rp, _ := driver.ReadPrefFromString("secondaryPreferred", drv.Config().MaxStalenessSeconds)
	dbOpts := options.Database()
	if rp != nil {
		dbOpts.SetReadPreference(rp)
	}
	coll := drv.Client().Database(dbName, dbOpts).Collection(collName)
	preCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	filter := bson.D{{Key: "$nor", Value: bson.A{valDoc}}}
	cnt, err := coll.CountDocuments(preCtx, filter, options.Count().SetComment("tf:validator-precheck"))
	if err != nil {
		return ValidatorPrecheckResult{}, err
	}
	sampleMQL := fmt.Sprintf("%s.find({ $nor: [%s] }).limit(50)", mongoCollShellAccessor(collName), strings.TrimSpace(validatorJSON))
	return ValidatorPrecheckResult{
		NonCompliantCount: cnt,
		SampleFindMQL:     sampleMQL,
		DurationMs:        time.Since(t0).Milliseconds(),
	}, nil
}

// DocValidatorCheckResult reports whether a single candidate EJSON document passes the collection's validator.
type DocValidatorCheckResult struct {
	Valid           bool   `json:"valid"`
	HasValidator    bool   `json:"hasValidator"`
	ValidationLevel string `json:"validationLevel,omitempty"`
	Message         string `json:"message"`
}

// CheckMongoDocValidator checks a candidate document against the collection's configured validator in MongoDB.
func CheckMongoDocValidator(ctx context.Context, drv *driver.MongoDriver, dbName, collName, docEJSON string) (DocValidatorCheckResult, error) {
	if dbName == "" {
		dbName = drv.Profile().Database
	}
	if dbName == "" {
		dbName = "test"
	}
	var candDoc bson.D
	if err := bson.UnmarshalExtJSON([]byte(strings.TrimSpace(docEJSON)), false, &candDoc); err != nil {
		return DocValidatorCheckResult{
			Valid:   false,
			Message: err.Error(),
		}, nil
	}

	chkCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()

	var validatorDoc bson.D
	var hasValidator bool
	var valLevel string

	cur, err := drv.Client().Database(dbName).ListCollections(chkCtx, bson.D{{Key: "name", Value: collName}})
	if err == nil {
		defer cur.Close(chkCtx)
		if cur.Next(chkCtx) {
			if optsRV, oerr := cur.Current.LookupErr("options"); oerr == nil && optsRV.Type == bson.TypeEmbeddedDocument {
				oDoc := optsRV.Document()
				if vlRV, verr := oDoc.LookupErr("validationLevel"); verr == nil && vlRV.Type == bson.TypeString {
					valLevel = vlRV.StringValue()
				}
				if vRV, verr := oDoc.LookupErr("validator"); verr == nil && vRV.Type == bson.TypeEmbeddedDocument {
					if uerr := bson.Unmarshal(vRV.Document(), &validatorDoc); uerr == nil && len(validatorDoc) > 0 {
						hasValidator = true
					}
				}
			}
		}
	}

	if !hasValidator || strings.EqualFold(valLevel, "off") {
		return DocValidatorCheckResult{
			Valid:           true,
			HasValidator:    false,
			ValidationLevel: valLevel,
			Message:         i18n.T(ctx, "dba.mongo_doc_val_none"),
		}, nil
	}

	// Evaluate validator server-side via $documents + $match (MongoDB 5.1+ read-only pipeline).
	aggCmd := bson.D{
		{Key: "aggregate", Value: 1},
		{Key: "pipeline", Value: bson.A{
			bson.D{{Key: "$documents", Value: bson.A{candDoc}}},
			bson.D{{Key: "$match", Value: validatorDoc}},
		}},
		{Key: "cursor", Value: bson.D{}},
	}
	var aggRes bson.Raw
	if aerr := drv.Client().Database(dbName).RunCommand(chkCtx, aggCmd).Decode(&aggRes); aerr == nil {
		if cursorRV, cerr := aggRes.LookupErr("cursor"); cerr == nil && cursorRV.Type == bson.TypeEmbeddedDocument {
			if batchRV, berr := cursorRV.Document().LookupErr("firstBatch"); berr == nil && batchRV.Type == bson.TypeArray {
				vals, _ := batchRV.Array().Values()
				if len(vals) > 0 {
					return DocValidatorCheckResult{
						Valid:           true,
						HasValidator:    true,
						ValidationLevel: valLevel,
						Message:         i18n.T(ctx, "dba.mongo_doc_val_pass"),
					}, nil
				}
				return DocValidatorCheckResult{
					Valid:           false,
					HasValidator:    true,
					ValidationLevel: valLevel,
					Message:         i18n.T(ctx, "dba.mongo_doc_val_fail"),
				}, nil
			}
		}
	}

	// Fallback for MongoDB < 5.1: check top-level $jsonSchema.required fields locally.
	for _, el := range validatorDoc {
		if el.Key != "$jsonSchema" {
			continue
		}
		if schemaDoc, ok := el.Value.(bson.D); ok {
			present := make(map[string]bool, len(candDoc))
			for _, f := range candDoc {
				present[f.Key] = true
			}
			for _, sel := range schemaDoc {
				if sel.Key != "required" {
					continue
				}
				if reqArr, ok := sel.Value.(bson.A); ok {
					var missing []string
					for _, rv := range reqArr {
						if k, ok := rv.(string); ok && !present[k] {
							missing = append(missing, k)
						}
					}
					if len(missing) > 0 {
						return DocValidatorCheckResult{
							Valid:           false,
							HasValidator:    true,
							ValidationLevel: valLevel,
							Message:         i18n.T(ctx, "dba.mongo_doc_val_missing_req", strings.Join(missing, ", ")),
						}, nil
					}
				}
			}
		}
	}

	return DocValidatorCheckResult{
		Valid:           true,
		HasValidator:    true,
		ValidationLevel: valLevel,
		Message:         i18n.T(ctx, "dba.mongo_doc_val_fallback_ok"),
	}, nil
}

// PlanMongoValidator generates a reviewable collMod ChangePlan for applying a $jsonSchema validator (English locale).
func PlanMongoValidator(drv driver.DBDriver, dbName, collName, validatorJSON, level, action string) (*ChangePlan, error) {
	return PlanMongoValidatorWithLocale(drv, dbName, collName, validatorJSON, level, action, i18n.LocaleEN)
}

// PlanMongoValidatorWithLocale generates a reviewable collMod ChangePlan using loc.
func PlanMongoValidatorWithLocale(drv driver.DBDriver, dbName, collName, validatorJSON, level, action string, loc i18n.Locale) (*ChangePlan, error) {
	if dbName == "" {
		dbName = drv.Profile().Database
	}
	if dbName == "" {
		dbName = "test"
	}
	if level == "" {
		level = "moderate"
	}
	if action == "" {
		action = "warn"
	}
	rawVal, err := driver.EJSONValueToRawValue([]byte(strings.TrimSpace(validatorJSON)))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", i18n.TLocale(loc, "dba.mongo_val_bad_json"), err)
	}
	if rawVal.Type != bson.TypeEmbeddedDocument {
		return nil, fmt.Errorf("%s", i18n.TLocale(loc, "dba.mongo_val_bad_json"))
	}
	valLit, _, err := driver.BSONRawValueToShellLiteral(rawVal)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", i18n.TLocale(loc, "dba.mongo_val_bad_json"), err)
	}
	stmt := fmt.Sprintf("db.runCommand({ collMod: %q, validator: %s, validationLevel: %q, validationAction: %q })",
		collName, valLit, level, action)
	rb := fmt.Sprintf("db.runCommand({ collMod: %q, validator: {}, validationLevel: \"off\" })", collName)
	env := drv.Profile().Env
	return &ChangePlan{
		ConnID:         drv.Profile().ID,
		Kind:           "mongo_validator",
		Schema:         dbName,
		Engine:         driver.DialectMongoDB,
		Env:            env,
		Title:          i18n.TLocale(loc, "dba.mongo_val_plan_title", dbName, collName, level, action),
		TargetObject:   collName,
		Risk:           RiskHigh,
		ConfirmMode:    ConfirmModeFor(env, RiskHigh),
		Steps:          []PlanStep{{Index: 1, Title: i18n.TLocale(loc, "dba.mongo_val_plan_step"), Statement: stmt, Lock: LockMetadata}},
		CombinedScript: stmt,
		RollbackScript: rb,
	}, nil
}

// ---------- Storage, Sharding (by data bytes) & WiredTiger ----------

type MongoShardStat struct {
	ShardName  string  `json:"shardName"`
	DataBytes  int64   `json:"dataBytes"`
	ChunkCount int64   `json:"chunkCount"`
	JumboCount int64   `json:"jumboCount"`
	SkewFactor float64 `json:"skewFactor"`
}

type MongoShardedCollectionInfo struct {
	Namespace  string           `json:"namespace"`
	ShardKey   string           `json:"shardKey"`
	Unique     bool             `json:"unique"`
	SkewRatio  float64          `json:"skewRatio"`
	TotalBytes int64            `json:"totalBytes"`
	TotalJumbo int64            `json:"totalJumbo"`
	Shards     []MongoShardStat `json:"shards"`
}

type MongoStorageReport struct {
	Topology            string                       `json:"topology"`
	CacheUsedBytes      int64                        `json:"cacheUsedBytes"`
	CacheMaxBytes       int64                        `json:"cacheMaxBytes"`
	CacheDirtyBytes     int64                        `json:"cacheDirtyBytes"`
	DirtyPct            float64                      `json:"dirtyPct"`
	EvictionTriggerPct  float64                      `json:"evictionTriggerPct"`
	ReadTicketsAvail    int64                        `json:"readTicketsAvail"`
	ReadTicketsTotal    int64                        `json:"readTicketsTotal"`
	WriteTicketsAvail   int64                        `json:"writeTicketsAvail"`
	WriteTicketsTotal   int64                        `json:"writeTicketsTotal"`
	TicketSource        string                       `json:"ticketSource"`
	BalancerEnabled     bool                         `json:"balancerEnabled"`
	BalancerState       string                       `json:"balancerState,omitempty"`
	ActiveWindow        string                       `json:"activeWindow,omitempty"`
	OplogWindowHours    float64                      `json:"oplogWindowHours"`
	OplogMaxBytes       int64                        `json:"oplogMaxBytes"`
	OplogUsedBytes      int64                        `json:"oplogUsedBytes"`
	ShardedCollections  []MongoShardedCollectionInfo `json:"shardedCollections,omitempty"`
	Warnings            []string                     `json:"warnings,omitempty"`
}

func CollectMongoStorageReport(ctx context.Context, drv driver.DBDriver, dbName string) (*MongoStorageReport, error) {
	md, ok := drv.(*driver.MongoDriver)
	if !ok {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.mongo_not_driver"))
	}
	rep := &MongoStorageReport{
		EvictionTriggerPct: 20.0,
	}
	srvInfo, _ := md.ServerInfo(ctx)
	rep.Topology = srvInfo.Topology

	// 1. serverStatus -> WiredTiger cache + 7.0 queues.execution (or concurrentTransactions)
	var ss bson.Raw
	if err := md.Client().Database("admin").RunCommand(ctx, bson.D{{Key: "serverStatus", Value: 1}}).Decode(&ss); err == nil {
		if wtRV, err := ss.LookupErr("wiredTiger"); err == nil && wtRV.Type == bson.TypeEmbeddedDocument {
			wt := wtRV.Document()
			if cacheRV, err := wt.LookupErr("cache"); err == nil && cacheRV.Type == bson.TypeEmbeddedDocument {
				c := cacheRV.Document()
				if rv, err := c.LookupErr("bytes currently in the cache"); err == nil {
					rep.CacheUsedBytes, _ = rv.AsInt64OK()
				}
				if rv, err := c.LookupErr("maximum bytes configured"); err == nil {
					rep.CacheMaxBytes, _ = rv.AsInt64OK()
				}
				if rv, err := c.LookupErr("tracked dirty bytes in the cache"); err == nil {
					rep.CacheDirtyBytes, _ = rv.AsInt64OK()
				}
				if rep.CacheMaxBytes > 0 {
					rep.DirtyPct = math.Round(float64(rep.CacheDirtyBytes)/float64(rep.CacheMaxBytes)*1000) / 10
				}
			}
		}
		if qRV, err := ss.LookupErr("queues"); err == nil && qRV.Type == bson.TypeEmbeddedDocument {
			if exRV, err := qRV.Document().LookupErr("execution"); err == nil && exRV.Type == bson.TypeEmbeddedDocument {
				ex := exRV.Document()
				rep.TicketSource = "queues.execution (7.0+)"
				if rRV, err := ex.LookupErr("read"); err == nil && rRV.Type == bson.TypeEmbeddedDocument {
					rep.ReadTicketsAvail, _ = rRV.Document().Lookup("available").AsInt64OK()
					rep.ReadTicketsTotal, _ = rRV.Document().Lookup("totalTickets").AsInt64OK()
				}
				if wRV, err := ex.LookupErr("write"); err == nil && wRV.Type == bson.TypeEmbeddedDocument {
					rep.WriteTicketsAvail, _ = wRV.Document().Lookup("available").AsInt64OK()
					rep.WriteTicketsTotal, _ = wRV.Document().Lookup("totalTickets").AsInt64OK()
				}
			}
		}
		if rep.TicketSource == "" {
			if wtRV, err := ss.LookupErr("wiredTiger"); err == nil && wtRV.Type == bson.TypeEmbeddedDocument {
				if ctRV, err := wtRV.Document().LookupErr("concurrentTransactions"); err == nil && ctRV.Type == bson.TypeEmbeddedDocument {
					ct := ctRV.Document()
					rep.TicketSource = "wiredTiger.concurrentTransactions"
					if rRV, err := ct.LookupErr("read"); err == nil && rRV.Type == bson.TypeEmbeddedDocument {
						rep.ReadTicketsAvail, _ = rRV.Document().Lookup("available").AsInt64OK()
						rep.ReadTicketsTotal, _ = rRV.Document().Lookup("totalTickets").AsInt64OK()
					}
					if wRV, err := ct.LookupErr("write"); err == nil && wRV.Type == bson.TypeEmbeddedDocument {
						rep.WriteTicketsAvail, _ = wRV.Document().Lookup("available").AsInt64OK()
						rep.WriteTicketsTotal, _ = wRV.Document().Lookup("totalTickets").AsInt64OK()
					}
				}
			}
		}
	} else {
		rep.Warnings = append(rep.Warnings, i18n.T(ctx, "dba.mongo_server_status_err", err))
	}

	// 2. Oplog window (standalone/replica set)
	if srvInfo.Topology != "mongos" {
		hours, maxB, usedB, oWarn := readMongoOplogWindow(ctx, md)
		rep.OplogWindowHours = hours
		rep.OplogMaxBytes = maxB
		rep.OplogUsedBytes = usedB
		if oWarn != "" {
			rep.Warnings = append(rep.Warnings, oWarn)
		}
	}

	// 3. Sharded collections via config db + per-shard $collStats (mongos)
	if srvInfo.Topology == "mongos" {
		var bal struct {
			Mode              string `bson:"mode"`
			InBalancerRound   bool   `bson:"inBalancerRound"`
		}
		if err := md.Client().Database("admin").RunCommand(ctx, bson.D{{Key: "balancerStatus", Value: 1}}).Decode(&bal); err == nil {
			rep.BalancerEnabled = bal.Mode == "full"
			rep.BalancerState = bal.Mode
		}
		var balSetting struct {
			ActiveWindow struct {
				Start string `bson:"start"`
				Stop  string `bson:"stop"`
			} `bson:"activeWindow"`
		}
		if err := md.Client().Database("config").Collection("settings").FindOne(ctx, bson.D{{Key: "_id", Value: "balancer"}}).Decode(&balSetting); err == nil {
			if balSetting.ActiveWindow.Start != "" {
				rep.ActiveWindow = balSetting.ActiveWindow.Start + "–" + balSetting.ActiveWindow.Stop
			}
		}

		// List sharded collections
		filter := bson.D{{Key: "dropped", Value: bson.D{{Key: "$ne", Value: true}}}}
		if dbName != "" {
			filter = append(filter, bson.E{Key: "_id", Value: bson.Regex{Pattern: "^" + dbName + `\.`}})
		}
		if cCur, err := md.Client().Database("config").Collection("collections").Find(ctx, filter, options.Find().SetLimit(25)); err == nil {
			defer cCur.Close(ctx)
			for cCur.Next(ctx) {
				var cDoc bson.Raw
				if cCur.Decode(&cDoc) != nil {
					continue
				}
				ns := cDoc.Lookup("_id").StringValue()
				if strings.HasPrefix(ns, "config.") {
					continue
				}
				keyStr := "{}"
				if rv, err := cDoc.LookupErr("key"); err == nil {
					keyStr, _ = driver.BSONValueToCanonicalEJSON(rv)
				}
				uniq := false
				if rv, err := cDoc.LookupErr("unique"); err == nil && rv.Type == bson.TypeBoolean {
					uniq = rv.Boolean()
				}
				uuidRV, hasUUID := cDoc.LookupErr("uuid")

				// Chunk & Jumbo counts from config.chunks (uuid on 5.0+, fallback ns)
				chunkFilter := bson.D{{Key: "ns", Value: ns}}
				if hasUUID == nil {
					chunkFilter = bson.D{{Key: "uuid", Value: uuidRV}}
				}
				chunksByShard := map[string]int64{}
				jumboByShard := map[string]int64{}
				if chCur, err := md.Client().Database("config").Collection("chunks").Aggregate(ctx, bson.A{
					bson.D{{Key: "$match", Value: chunkFilter}},
					bson.D{{Key: "$group", Value: bson.D{
						{Key: "_id", Value: "$shard"},
						{Key: "chunks", Value: bson.D{{Key: "$sum", Value: 1}}},
						{Key: "jumbo", Value: bson.D{{Key: "$sum", Value: bson.D{{Key: "$cond", Value: bson.A{bson.D{{Key: "$eq", Value: bson.A{"$jumbo", true}}}, 1, 0}}}}}},
					}}},
				}); err == nil {
					for chCur.Next(ctx) {
						var gr struct {
							Shard  string `bson:"_id"`
							Chunks int64  `bson:"chunks"`
							Jumbo  int64  `bson:"jumbo"`
						}
						if chCur.Decode(&gr) == nil {
							chunksByShard[gr.Shard] = gr.Chunks
							jumboByShard[gr.Shard] = gr.Jumbo
						}
					}
					_ = chCur.Close(ctx)
				}

				// Per-shard data bytes via $collStats (6.0+ balancer balances by data size!)
				dataByShard := map[string]int64{}
				parts := strings.SplitN(ns, ".", 2)
				if len(parts) == 2 {
					if csCur, err := md.Client().Database(parts[0]).Collection(parts[1]).Aggregate(ctx, bson.A{
						bson.D{{Key: "$collStats", Value: bson.D{{Key: "storageStats", Value: bson.D{}}}}},
					}); err == nil {
						for csCur.Next(ctx) {
							var sr struct {
								Shard        string `bson:"shard"`
								StorageStats struct {
									Size int64 `bson:"size"`
								} `bson:"storageStats"`
							}
							if csCur.Decode(&sr) == nil && sr.Shard != "" {
								dataByShard[sr.Shard] = sr.StorageStats.Size
							}
						}
						_ = csCur.Close(ctx)
					}
				}

				shardNames := map[string]bool{}
				for k := range chunksByShard {
					shardNames[k] = true
				}
				for k := range dataByShard {
					shardNames[k] = true
				}
				var stats []MongoShardStat
				var sizes []int64
				var totalBytes, totalJumbo int64
				for sName := range shardNames {
					b := dataByShard[sName]
					j := jumboByShard[sName]
					totalBytes += b
					totalJumbo += j
					sizes = append(sizes, b)
					stats = append(stats, MongoShardStat{
						ShardName:  sName,
						DataBytes:  b,
						ChunkCount: chunksByShard[sName],
						JumboCount: j,
					})
				}
				sort.Slice(stats, func(i, j int) bool { return stats[i].DataBytes > stats[j].DataBytes })
				skew := 1.0
				if len(sizes) > 0 {
					sort.Slice(sizes, func(i, j int) bool { return sizes[i] < sizes[j] })
					med := sizes[len(sizes)/2]
					maxB := sizes[len(sizes)-1]
					if med > 0 {
						skew = math.Round(float64(maxB)/float64(med)*100) / 100
						for i := range stats {
							stats[i].SkewFactor = math.Round(float64(stats[i].DataBytes)/float64(med)*100) / 100
						}
					}
				}
				rep.ShardedCollections = append(rep.ShardedCollections, MongoShardedCollectionInfo{
					Namespace:  ns,
					ShardKey:   keyStr,
					Unique:     uniq,
					SkewRatio:  skew,
					TotalBytes: totalBytes,
					TotalJumbo: totalJumbo,
					Shards:     stats,
				})
			}
		}
	}

	return rep, nil
}

func readMongoOplogWindow(ctx context.Context, md *driver.MongoDriver) (hours float64, maxBytes int64, usedBytes int64, warn string) {
	oplog := md.Client().Database("local").Collection("oplog.rs")
	var headDoc, tailDoc struct {
		TS bson.Timestamp `bson:"ts"`
	}
	err1 := oplog.FindOne(ctx, bson.D{}, options.FindOne().SetSort(bson.D{{Key: "$natural", Value: 1}})).Decode(&headDoc)
	err2 := oplog.FindOne(ctx, bson.D{}, options.FindOne().SetSort(bson.D{{Key: "$natural", Value: -1}})).Decode(&tailDoc)
	if err1 == nil && err2 == nil && tailDoc.TS.T >= headDoc.TS.T {
		hours = math.Round((float64(tailDoc.TS.T-headDoc.TS.T)/3600.0)*100) / 100
	} else if err1 != nil {
		warn = i18n.T(ctx, "dba.mongo_oplog_unreadable")
	}
	if csCur, err := oplog.Aggregate(ctx, bson.A{bson.D{{Key: "$collStats", Value: bson.D{{Key: "storageStats", Value: bson.D{}}}}}}); err == nil {
		if csCur.Next(ctx) {
			var cs struct {
				StorageStats struct {
					Size    int64 `bson:"size"`
					MaxSize int64 `bson:"maxSize"`
				} `bson:"storageStats"`
			}
			if csCur.Decode(&cs) == nil {
				usedBytes = cs.StorageStats.Size
				maxBytes = cs.StorageStats.MaxSize
			}
		}
		_ = csCur.Close(ctx)
	}
	return hours, maxBytes, usedBytes, warn
}

// ---------- Replication, Settings, Privileges & Health ----------

type MongoReplMember struct {
	ID             int     `json:"id"`
	Name           string  `json:"name"`
	StateStr       string  `json:"stateStr"`
	Health         int     `json:"health"`
	OptimeDate     string  `json:"optimeDate,omitempty"`
	LagSec         float64 `json:"lagSec"`
	LastHeartbeat  string  `json:"lastHeartbeat,omitempty"`
	SyncSourceHost string  `json:"syncSourceHost,omitempty"`
}

type MongoReplInfo struct {
	SetName          string            `json:"setName"`
	OplogWindowHours float64           `json:"oplogWindowHours"`
	OplogMaxBytes    int64             `json:"oplogMaxBytes"`
	OplogUsedBytes   int64             `json:"oplogUsedBytes"`
	Members          []MongoReplMember `json:"members"`
}

func CollectMongoReplication(ctx context.Context, drv driver.DBDriver) (*ReplicationReport, error) {
	md, ok := drv.(*driver.MongoDriver)
	if !ok {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.mongo_not_driver"))
	}
	var rs struct {
		Set     string `bson:"set"`
		Members []struct {
			ID            int       `bson:"_id"`
			Name          string    `bson:"name"`
			StateStr      string    `bson:"stateStr"`
			Health        float64   `bson:"health"`
			OptimeDate    time.Time `bson:"optimeDate"`
			LastHeartbeat time.Time `bson:"lastHeartbeat"`
			SyncSource    string    `bson:"syncSourceHost"`
		} `bson:"members"`
	}
	err := md.Client().Database("admin").RunCommand(ctx, bson.D{{Key: "replSetGetStatus", Value: 1}}).Decode(&rs)
	if err != nil {
		return &ReplicationReport{
			ConnID:   drv.Profile().ID,
			Engine:   driver.DialectMongoDB,
			Role:     "standalone",
			Degraded: true,
			Warnings: []string{i18n.T(ctx, "dba.mongo_repl_unavail", err)},
		}, nil
	}

	var primaryOptime time.Time
	role := "replica"
	for _, m := range rs.Members {
		if m.StateStr == "PRIMARY" {
			primaryOptime = m.OptimeDate
			break
		}
	}

	members := make([]MongoReplMember, 0, len(rs.Members))
	for _, m := range rs.Members {
		lag := 0.0
		if !primaryOptime.IsZero() && !m.OptimeDate.IsZero() && m.StateStr != "PRIMARY" {
			lag = math.Max(0, math.Round(primaryOptime.Sub(m.OptimeDate).Seconds()*10)/10)
		}
		hb := ""
		if !m.LastHeartbeat.IsZero() {
			hb = m.LastHeartbeat.UTC().Format(time.RFC3339)
		}
		optS := ""
		if !m.OptimeDate.IsZero() {
			optS = m.OptimeDate.UTC().Format(time.RFC3339)
		}
		members = append(members, MongoReplMember{
			ID:             m.ID,
			Name:           m.Name,
			StateStr:       m.StateStr,
			Health:         int(m.Health),
			OptimeDate:     optS,
			LagSec:         lag,
			LastHeartbeat:  hb,
			SyncSourceHost: m.SyncSource,
		})
	}

	hours, maxB, usedB, oWarn := readMongoOplogWindow(ctx, md)
	var warns []string
	if oWarn != "" {
		warns = append(warns, oWarn)
	}
	if hours > 0 && hours < 4 {
		warns = append(warns, i18n.T(ctx, "dba.mongo_oplog_critical", hours))
	} else if hours > 0 && hours < 24 {
		warns = append(warns, i18n.T(ctx, "dba.mongo_oplog_warn", hours))
	}

	return &ReplicationReport{
		ConnID:   drv.Profile().ID,
		Engine:   driver.DialectMongoDB,
		Role:     role,
		Warnings: warns,
		Mongo: &MongoReplInfo{
			SetName:          rs.Set,
			OplogWindowHours: hours,
			OplogMaxBytes:    maxB,
			OplogUsedBytes:   usedB,
			Members:          members,
		},
	}, nil
}

func listMongoSettings(ctx context.Context, drv driver.DBDriver, filter string) ([]Setting, error) {
	md, ok := drv.(*driver.MongoDriver)
	if !ok {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.mongo_not_driver"))
	}
	var raw bson.Raw
	if err := md.Client().Database("admin").RunCommand(ctx, bson.D{{Key: "getParameter", Value: "*"}}).Decode(&raw); err != nil {
		return nil, err
	}
	needle := strings.ToLower(strings.TrimSpace(filter))
	elems, _ := raw.Elements()
	out := make([]Setting, 0, len(elems))
	for _, el := range elems {
		k := el.Key()
		if k == "ok" || k == "$clusterTime" || k == "operationTime" {
			continue
		}
		if needle != "" && !strings.Contains(strings.ToLower(k), needle) {
			continue
		}
		env := driver.BSONRawValueToEnvelope(el.Value())
		out = append(out, Setting{
			Name:    k,
			Value:   fmt.Sprintf("%v", env.V),
			Scope:   "serverParameter",
			Mutable: false,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func CollectMongoPrivileges(ctx context.Context, drv driver.DBDriver) (*PrivilegeMatrix, error) {
	md, ok := drv.(*driver.MongoDriver)
	if !ok {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.mongo_not_driver"))
	}
	mat := &PrivilegeMatrix{
		ConnID:   drv.Profile().ID,
		Engine:   driver.DialectMongoDB,
		Accounts: []PrivilegeAccount{},
		Risks:    []PrivilegeRiskItem{},
	}

	var res struct {
		Users []struct {
			User  string `bson:"user"`
			DB    string `bson:"db"`
			Roles []struct {
				Role string `bson:"role"`
				DB   string `bson:"db"`
			} `bson:"roles"`
		} `bson:"users"`
	}
	if err := md.Client().Database("admin").RunCommand(ctx, bson.D{{Key: "usersInfo", Value: bson.D{{Key: "forAllDBs", Value: true}}}}).Decode(&res); err != nil {
		mat.Degraded = true
		mat.Warnings = append(mat.Warnings, i18n.T(ctx, "dba.mongo_priv_users_err", err))
		return mat, nil
	}

	for _, u := range res.Users {
		var roleNames []string
		isAdmin := false
		canWrite := false
		for _, r := range u.Roles {
			rn := r.Role + "@" + r.DB
			roleNames = append(roleNames, rn)
			if r.Role == "root" || r.Role == "__system" || r.Role == "userAdminAnyDatabase" || r.Role == "dbOwner" {
				isAdmin = true
				canWrite = true
			}
			if strings.Contains(r.Role, "Write") || strings.Contains(r.Role, "Admin") {
				canWrite = true
			}
		}
		var rList []string
		if isAdmin {
			rList = append(rList, i18n.T(ctx, "dba.mongo_priv_high_tag"))
			mat.Risks = append(mat.Risks, PrivilegeRiskItem{
				Severity: "high",
				Subject:  u.User + "@" + u.DB,
				Title:    i18n.T(ctx, "dba.mongo_priv_high_title"),
				Detail:   i18n.T(ctx, "dba.mongo_priv_high_detail", strings.Join(roleNames, ", ")),
			})
		}
		mat.Accounts = append(mat.Accounts, PrivilegeAccount{
			Name:         u.User,
			Host:         u.DB,
			SuperOrAdmin: isAdmin,
			CanWrite:     canWrite,
			CanLogin:     true,
			MemberOf:     roleNames,
			Summary:      strings.Join(roleNames, ", "),
			Risks:        rList,
		})
	}
	return mat, nil
}

func runMongoHealthCheck(ctx context.Context, drv driver.DBDriver, dbName string, rep *jobs.Reporter) (*HealthReport, error) {
	start := time.Now()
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
	if rep != nil {
		rep.Log(i18n.T(ctx, "dba.mongo_hc_start"))
	}

	var items []HealthCheckItem
	stRep, _ := CollectMongoStorageReport(ctx, drv, dbName)
	if stRep != nil {
		if stRep.CacheMaxBytes > 0 {
			status := "ok"
			if stRep.DirtyPct >= 18 {
				status = "error"
			} else if stRep.DirtyPct >= 12 {
				status = "warn"
			}
			items = append(items, HealthCheckItem{
				ID:      "mongo.wt_dirty",
				Title:   i18n.T(ctx, "dba.mongo_hc_dirty_title"),
				Status:  status,
				Summary: i18n.T(ctx, "dba.mongo_hc_dirty_sum", stRep.DirtyPct),
			})
		}
		if stRep.OplogWindowHours > 0 {
			status := "ok"
			if stRep.OplogWindowHours < 4 {
				status = "error"
			} else if stRep.OplogWindowHours < 24 {
				status = "warn"
			}
			items = append(items, HealthCheckItem{
				ID:      "mongo.oplog",
				Title:   i18n.T(ctx, "dba.mongo_hc_oplog_title"),
				Status:  status,
				Summary: i18n.T(ctx, "dba.mongo_hc_oplog_sum", stRep.OplogWindowHours),
			})
		}
	}

	// Check missing validators & excessive index count per collection
	tables, _ := drv.ListTables(ctx, dbName)
	var noVal []string
	var manyIdx []string
	db := md.Client().Database(dbName)
	cur, err := db.ListCollections(ctx, bson.D{})
	if err == nil {
		for cur.Next(ctx) {
			var sp struct {
				Name    string   `bson:"name"`
				Type    string   `bson:"type"`
				Options bson.Raw `bson:"options"`
			}
			if cur.Decode(&sp) != nil || sp.Type == "view" || strings.HasPrefix(sp.Name, "system.") {
				continue
			}
			if _, err := sp.Options.LookupErr("validator"); err != nil {
				noVal = append(noVal, sp.Name)
			}
		}
		_ = cur.Close(ctx)
	}
	for i, tm := range tables {
		if i >= 50 {
			break
		}
		if ixCur, err := db.Collection(tm.Name).Indexes().List(ctx); err == nil {
			cnt := 0
			for ixCur.Next(ctx) {
				cnt++
			}
			_ = ixCur.Close(ctx)
			if cnt > 8 {
				manyIdx = append(manyIdx, i18n.T(ctx, "dba.mongo_hc_many_idx_item", tm.Name, cnt))
			}
		}
	}
	if len(noVal) > 0 {
		items = append(items, HealthCheckItem{
			ID:       "mongo.no_validator",
			Title:    i18n.T(ctx, "dba.mongo_hc_noval_title"),
			Status:   "warn",
			Summary:  i18n.T(ctx, "dba.mongo_hc_noval_sum", len(noVal)),
			Messages: noVal[:min(20, len(noVal))],
		})
	}
	if len(manyIdx) > 0 {
		items = append(items, HealthCheckItem{
			ID:       "mongo.excess_indexes",
			Title:    i18n.T(ctx, "dba.mongo_hc_manyidx_title"),
			Status:   "warn",
			Summary:  i18n.T(ctx, "dba.mongo_hc_manyidx_sum", len(manyIdx)),
			Messages: manyIdx,
		})
	}

	return &HealthReport{
		ConnID:     drv.Profile().ID,
		Schema:     dbName,
		Engine:     driver.DialectMongoDB,
		CheckedAt:  time.Now().UTC().Format(time.RFC3339),
		DurationMs: time.Since(start).Milliseconds(),
		Items:      items,
	}, nil
}

func applyMongoPlan(ctx context.Context, drv driver.DBDriver, plan *ChangePlan, rep *jobs.Reporter) (any, error) {
	md, ok := drv.(*driver.MongoDriver)
	if !ok {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "dba.mongo_not_driver"))
	}
	total := int64(len(plan.Steps))
	for idx, step := range plan.Steps {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if rep != nil {
			rep.Log(i18n.T(ctx, "dba.mongo_exec_step", idx+1, len(plan.Steps), step.Title))
			rep.SetProgress(float64(idx+1)/float64(max(1, int(total))), int64(idx+1), total)
		}
		execStmt := strings.TrimSpace(step.RawStatement)
		if execStmt == "" {
			execStmt = step.Statement
		}
		if err := mongoql.ExecutePlanStatement(ctx, md, plan.Schema, execStmt); err != nil {
			return nil, fmt.Errorf("%s: %w", i18n.T(ctx, "dba.mongo_exec_step_failed", step.Index, step.Title), err)
		}
	}
	return map[string]any{"appliedSteps": len(plan.Steps)}, nil
}
