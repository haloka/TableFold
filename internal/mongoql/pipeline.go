package mongoql

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/i18n"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
)

// PipelineStage mirrors docs/dba/13-mongodb.md §4 stage card model.
type PipelineStage struct {
	ID      string `json:"id"`
	Op      string `json:"op"`
	Body    string `json:"body"`
	Enabled bool   `json:"enabled"`
}

// PipelineParseResult returns collection and stage cards parsed from MQL aggregate code.
type PipelineParseResult struct {
	Collection string          `json:"collection"`
	Stages     []PipelineStage `json:"stages"`
}

// PipelinePreviewRequest previews stage 0..UpTo on a live MongoDB collection.
type PipelinePreviewRequest struct {
	ConnID      string          `json:"connId"`
	DB          string          `json:"db"`
	Collection  string          `json:"collection"`
	Stages      []PipelineStage `json:"stages"`
	UpTo        int             `json:"upTo"`
	InputSample bool            `json:"inputSample"`
	Limit       int             `json:"limit"`
}

// PipelinePreviewResult carries sampled preview documents, field schema evolution, and skipped write stages.
type PipelinePreviewResult struct {
	DocsEJSON     []string              `json:"docsEjson"`
	Columns       []driver.ResultColumn `json:"columns"`
	Rows          []map[string]any      `json:"rows"`
	InputFields   []string              `json:"inputFields"`
	OutputFields  []string              `json:"outputFields"`
	SkippedStages []string              `json:"skippedStages,omitempty"`
	DurationMs    int64                 `json:"durationMs"`
	SampledInput  bool                  `json:"sampledInput"`
}

var reDisabledStageComment = regexp.MustCompile(`/\*\s*@tf-disabled\s*([\s\S]*?)\*/`)

// ParsePipeline extracts collection name and stage cards from `db.<coll>.aggregate([...])` (English locale).
func ParsePipeline(defaultDB, code string) (PipelineParseResult, error) {
	return ParsePipelineWithLocale(defaultDB, code, i18n.LocaleEN)
}

// ParsePipelineWithLocale extracts collection name and stage cards from `db.<coll>.aggregate([...])`.
func ParsePipelineWithLocale(defaultDB, code string, loc i18n.Locale) (PipelineParseResult, error) {
	trimmed := strings.TrimSpace(code)
	if trimmed == "" {
		return PipelineParseResult{Stages: []PipelineStage{}}, nil
	}

	// Replace disabled marker comments with temporary stage placeholders to preserve order & toggle state.
	placeholderIdx := 0
	disabledBodies := map[string]string{}
	normalized := reDisabledStageComment.ReplaceAllStringFunc(trimmed, func(match string) string {
		sub := reDisabledStageComment.FindStringSubmatch(match)
		if len(sub) < 2 {
			return match
		}
		placeholderIdx++
		marker := fmt.Sprintf("__tf_disabled_%d", placeholderIdx)
		disabledBodies[marker] = strings.TrimSpace(sub[1])
		return fmt.Sprintf(`{ "$__tfDisabled": %q }`, marker)
	})

	cmds, err := ParseScriptWithLocale(defaultDB, normalized, loc)
	if err != nil {
		return PipelineParseResult{}, err
	}
	var aggCmd *DocCommand
	for i := range cmds {
		if cmds[i].Op == "aggregate" || (cmds[i].Op == "explain" && cmds[i].ExplainInnerOp == "aggregate") {
			aggCmd = &cmds[i]
			break
		}
	}
	if aggCmd == nil {
		return PipelineParseResult{}, fmt.Errorf("%s", i18n.TLocale(loc, "mongoql.pipeline_not_found"))
	}

	stages := make([]PipelineStage, 0, len(aggCmd.Pipeline))
	for idx, st := range aggCmd.Pipeline {
		if len(st) == 0 {
			continue
		}
		first := st[0]
		if first.Key == "$__tfDisabled" {
			marker, _ := first.Value.(string)
			rawBody := disabledBodies[marker]
			if rawBody == "" {
				continue
			}
			// Parse disabled stage individually to split op & body cleanly.
			subCmds, serr := ParseScript(defaultDB, fmt.Sprintf("%s.aggregate([%s])", formatShellCollRef(aggCmd.Collection), rawBody))
			if serr == nil && len(subCmds) > 0 && len(subCmds[0].Pipeline) > 0 && len(subCmds[0].Pipeline[0]) > 0 {
				subDoc := subCmds[0].Pipeline[0]
				opName := subDoc[0].Key
				bodyLit := rawBody
				if rv, rerr := driver.AnyToBSONRawValue(subDoc[0].Value); rerr == nil {
					if lit, _, lerr := driver.BSONRawValueToShellLiteral(rv); lerr == nil {
						bodyLit = lit
					}
				}
				stages = append(stages, PipelineStage{
					ID:      fmt.Sprintf("st-%d", idx+1),
					Op:      opName,
					Body:    bodyLit,
					Enabled: false,
				})
			}
			continue
		}

		opName := first.Key
		bodyLit := "{}"
		if rv, rerr := driver.AnyToBSONRawValue(first.Value); rerr == nil {
			if lit, _, lerr := driver.BSONRawValueToShellLiteral(rv); lerr == nil {
				bodyLit = lit
			} else if ej, eerr := driver.BSONValueToCanonicalEJSON(rv); eerr == nil {
				bodyLit = ej
			}
		}
		stages = append(stages, PipelineStage{
			ID:      fmt.Sprintf("st-%d", idx+1),
			Op:      opName,
			Body:    bodyLit,
			Enabled: true,
		})
	}

	return PipelineParseResult{
		Collection: aggCmd.Collection,
		Stages:     stages,
	}, nil
}

// FormatPipeline renders stage cards back into readable MQL `db.<coll>.aggregate([...])` shell code.
func FormatPipeline(collection string, stages []PipelineStage) string {
	coll := strings.TrimSpace(collection)
	if coll == "" {
		coll = "collection"
	}
	collRef := formatShellCollRef(coll)
	if len(stages) == 0 {
		return fmt.Sprintf("%s.aggregate([])\n", collRef)
	}
	lines := make([]string, 0, len(stages)+2)
	lines = append(lines, fmt.Sprintf("%s.aggregate([", collRef))
	for i, st := range stages {
		op := strings.TrimSpace(st.Op)
		if op == "" {
			op = "$match"
		}
		if !strings.HasPrefix(op, "$") {
			op = "$" + op
		}
		body := strings.TrimSpace(st.Body)
		if body == "" {
			body = "{}"
		}
		stageText := fmt.Sprintf("  { %s: %s }", op, body)
		comma := ","
		if i == len(stages)-1 {
			comma = ""
		}
		if !st.Enabled {
			lines = append(lines, fmt.Sprintf("  /* @tf-disabled { %s: %s } */", op, body))
		} else {
			lines = append(lines, stageText+comma)
		}
	}
	lines = append(lines, "])")
	return strings.Join(lines, "\n") + "\n"
}

// PreviewPipeline executes enabled stages 0..UpTo with optional 1,000-doc sampling,
// skips $out/$merge safely, enforces allowDiskUse=false & maxTimeMS=10000, and routes to secondaryPreferred.
func PreviewPipeline(ctx context.Context, drv *driver.MongoDriver, req PipelinePreviewRequest) (PipelinePreviewResult, error) {
	start := time.Now()
	if strings.TrimSpace(req.Collection) == "" {
		return PipelinePreviewResult{}, fmt.Errorf("%s", i18n.T(ctx, "mongoql.pipeline_missing_coll"))
	}
	dbName := strings.TrimSpace(req.DB)
	if dbName == "" {
		dbName = drv.Profile().Database
	}
	if dbName == "" {
		dbName = "test"
	}
	limit := req.Limit
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	upTo := req.UpTo
	if upTo < 0 || upTo >= len(req.Stages) {
		upTo = len(req.Stages) - 1
	}

	var activeStages []bson.D
	var prevStages []bson.D
	var skipped []string

	for i := 0; i <= upTo && i < len(req.Stages); i++ {
		st := req.Stages[i]
		if !st.Enabled {
			continue
		}
		op := strings.TrimSpace(st.Op)
		if !strings.HasPrefix(op, "$") {
			op = "$" + op
		}
		if op == "$out" || op == "$merge" {
			skipped = append(skipped, fmt.Sprintf("#%d %s", i+1, op))
			continue
		}
		body := strings.TrimSpace(st.Body)
		if body == "" {
			body = "{}"
		}
		// Parse single stage through goja sandbox so JS constructors like ISODate()/ObjectId() work seamlessly.
		stageScript := fmt.Sprintf("%s.aggregate([{ %s: %s }])", formatShellCollRef(req.Collection), op, body)
		parsed, err := ParseScriptWithLocale(dbName, stageScript, i18n.FromContext(ctx))
		if err != nil || len(parsed) == 0 || len(parsed[0].Pipeline) == 0 {
			if err != nil {
				return PipelinePreviewResult{}, fmt.Errorf("%s: %w", i18n.T(ctx, "mongoql.pipeline_stage_err", i+1, op), err)
			}
			return PipelinePreviewResult{}, fmt.Errorf("%s", i18n.T(ctx, "mongoql.pipeline_stage_empty", i+1, op))
		}
		stageDoc := parsed[0].Pipeline[0]
		if i < upTo {
			prevStages = append(prevStages, stageDoc)
		}
		activeStages = append(activeStages, stageDoc)
	}

	buildPipeline := func(stages []bson.D) bson.A {
		p := bson.A{}
		if req.InputSample {
			p = append(p, bson.D{{Key: "$limit", Value: int64(1000)}})
		}
		for _, s := range stages {
			p = append(p, s)
		}
		p = append(p, bson.D{{Key: "$limit", Value: int64(limit)}})
		return p
	}

	// Run preview on secondaryPreferred with 10s cap & allowDiskUse=false.
	rp := readpref.SecondaryPreferred()
	if drv.Config().MaxStalenessSeconds >= 90 {
		if r, rerr := driver.ReadPrefFromString("secondaryPreferred", drv.Config().MaxStalenessSeconds); rerr == nil {
			rp = r
		}
	}
	db := drv.Client().Database(dbName, options.Database().SetReadPreference(rp))
	coll := db.Collection(req.Collection)

	runCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	aggOpts := options.Aggregate().
		SetAllowDiskUse(false).
		SetComment("tf:pipeline-preview")

	cur, err := coll.Aggregate(runCtx, buildPipeline(activeStages), aggOpts)
	if err != nil {
		return PipelinePreviewResult{}, err
	}
	defer cur.Close(runCtx)

	var docs []bson.Raw
	for cur.Next(runCtx) {
		cp := make(bson.Raw, len(cur.Current))
		copy(cp, cur.Current)
		docs = append(docs, cp)
	}
	if err := cur.Err(); err != nil {
		return PipelinePreviewResult{}, err
	}

	cols, rows, docsEJSON, err := driver.FlattenMongoDocuments(docs)
	if err != nil {
		return PipelinePreviewResult{}, err
	}
	outFields := make([]string, 0, len(cols))
	for _, c := range cols {
		outFields = append(outFields, c.Name)
	}

	// Best-effort input field detection from previous stage output (1-doc peek)
	var inFields []string
	if len(prevStages) == 0 && !req.InputSample {
		var sampleDoc bson.Raw
		if ferr := coll.FindOne(runCtx, bson.D{}).Decode(&sampleDoc); ferr == nil {
			inFields = topKeysOf(sampleDoc)
		}
	} else {
		pPrev := bson.A{}
		if req.InputSample {
			pPrev = append(pPrev, bson.D{{Key: "$limit", Value: int64(100)}})
		}
		for _, s := range prevStages {
			pPrev = append(pPrev, s)
		}
		pPrev = append(pPrev, bson.D{{Key: "$limit", Value: int64(5)}})
		if pCur, perr := coll.Aggregate(runCtx, pPrev, aggOpts); perr == nil {
			seen := map[string]bool{}
			for pCur.Next(runCtx) {
				for _, k := range topKeysOf(pCur.Current) {
					if !seen[k] {
						seen[k] = true
						inFields = append(inFields, k)
					}
				}
			}
			_ = pCur.Close(runCtx)
		}
	}

	return PipelinePreviewResult{
		DocsEJSON:     docsEJSON,
		Columns:       cols,
		Rows:          rows,
		InputFields:   inFields,
		OutputFields:  outFields,
		SkippedStages: skipped,
		DurationMs:    time.Since(start).Milliseconds(),
		SampledInput:  req.InputSample,
	}, nil
}

func topKeysOf(raw bson.Raw) []string {
	elems, err := raw.Elements()
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(elems))
	for _, el := range elems {
		out = append(out, el.Key())
	}
	return out
}
