package mongoql

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/dop251/goja"
	"github.com/haloka/TableFold/internal/i18n"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const mqlParseTimeout = 200 * time.Millisecond

// DocCommand represents one parsed MQL operation ready for Go driver execution.
type DocCommand struct {
	DB               string    `json:"db"`
	Collection       string    `json:"collection"`
	Op               string    `json:"op"` // find, findOne, aggregate, countDocuments, estimatedDocumentCount, distinct, insertOne, insertMany, updateOne, updateMany, replaceOne, deleteOne, deleteMany, createIndex, createIndexes, dropIndex, hideIndex, unhideIndex, drop, dropDatabase, createCollection, getIndexes, stats, runCommand, adminCommand, explain
	Filter           bson.D    `json:"-"`
	Update           bson.D    `json:"-"`
	UpdatePipeline   []bson.D  `json:"-"`
	Document         bson.D    `json:"-"`
	Documents        []bson.D  `json:"-"`
	Pipeline         []bson.D  `json:"-"`
	Projection       bson.D    `json:"-"`
	Sort             bson.D    `json:"-"`
	Hint             any       `json:"-"`
	Limit            *int64    `json:"limit,omitempty"`
	Skip             *int64    `json:"skip,omitempty"`
	MaxTimeMS        int64     `json:"maxTimeMs,omitempty"`
	Explain          bool      `json:"explain,omitempty"`
	ExplainVerbosity string    `json:"explainVerbosity,omitempty"`
	ExplainInnerOp   string    `json:"explainInnerOp,omitempty"`
	Field            string    `json:"field,omitempty"`
	IndexName        string    `json:"indexName,omitempty"`
	IndexKeys        bson.D    `json:"-"`
	IndexOptions     bson.D    `json:"-"`
	Command          bson.D    `json:"-"`
	Line             int       `json:"line"`
	RawText          string    `json:"rawText"`

	// Raw EJSON strings preserved for serialization/inspection/tests.
	FilterEJSON     string   `json:"filterEjson,omitempty"`
	UpdateEJSON     string   `json:"updateEjson,omitempty"`
	PipelineEJSON   []string `json:"pipelineEjson,omitempty"`
	SortEJSON       string   `json:"sortEjson,omitempty"`
	ProjectionEJSON string   `json:"projectionEjson,omitempty"`
	CommandEJSON    string   `json:"commandEjson,omitempty"`
}

type rawCapturedCmd struct {
	DB               string            `json:"db"`
	Collection       string            `json:"collection"`
	Op               string            `json:"op"`
	Filter           json.RawMessage   `json:"filter"`
	Update           json.RawMessage   `json:"update"`
	Document         json.RawMessage   `json:"document"`
	Documents        []json.RawMessage `json:"documents"`
	Pipeline         []json.RawMessage `json:"pipeline"`
	Projection       json.RawMessage   `json:"projection"`
	Sort             json.RawMessage   `json:"sort"`
	Hint             json.RawMessage   `json:"hint"`
	Limit            *int64            `json:"limit"`
	Skip             *int64            `json:"skip"`
	MaxTimeMS        int64             `json:"maxTimeMS"`
	Explain          bool              `json:"explain"`
	ExplainVerbosity string            `json:"explainVerbosity"`
	ExplainInnerOp   string            `json:"explainInnerOp"`
	Field            string            `json:"field"`
	IndexName        string            `json:"indexName"`
	IndexKeys        json.RawMessage   `json:"indexKeys"`
	IndexOptions     json.RawMessage   `json:"indexOptions"`
	Command          json.RawMessage   `json:"command"`
	UnsupportedErr   string            `json:"unsupportedErr"`
}

// StatementSlice holds one split MQL statement with 1-based starting line.
type StatementSlice struct {
	Text string
	Line int
}

// SplitMQLStatements splits an MQL script into executable statements, keeping multi-line chained
// `.find().sort().limit()` calls together while splitting on top-level `;` or top-level `db.`/`use `.
func SplitMQLStatements(script string) []StatementSlice {
	var out []StatementSlice
	n := len(script)
	start := 0
	line := 1
	stmtLine := 1

	depthParen := 0
	depthBrace := 0
	depthBrack := 0
	inSingle := false
	inDouble := false
	inBacktick := false
	inLineComment := false
	inBlockComment := false
	inRegex := false
	escaped := false

	// Track whether a token before '/' could precede a regex literal.
	canStartRegex := true

	flush := func(end int) {
		seg := strings.TrimSpace(script[start:end])
		if seg != "" && !isOnlyComments(seg) {
			out = append(out, StatementSlice{Text: seg, Line: stmtLine})
		}
		start = end
	}

	atTop := func() bool {
		return depthParen == 0 && depthBrace == 0 && depthBrack == 0 &&
			!inSingle && !inDouble && !inBacktick && !inLineComment && !inBlockComment && !inRegex
	}

	for i := 0; i < n; i++ {
		ch := script[i]
		if ch == '\n' {
			line++
		}

		if inLineComment {
			if ch == '\n' {
				inLineComment = false
				canStartRegex = true
			}
			continue
		}
		if inBlockComment {
			if ch == '*' && i+1 < n && script[i+1] == '/' {
				inBlockComment = false
				i++
			}
			continue
		}
		if inSingle || inDouble || inBacktick {
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if (inSingle && ch == '\'') || (inDouble && ch == '"') || (inBacktick && ch == '`') {
				inSingle, inDouble, inBacktick = false, false, false
				canStartRegex = false
			}
			continue
		}
		if inRegex {
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == '/' {
				inRegex = false
				canStartRegex = false
			}
			continue
		}

		// Comments
		if ch == '/' && i+1 < n {
			if script[i+1] == '/' {
				inLineComment = true
				i++
				continue
			}
			if script[i+1] == '*' {
				inBlockComment = true
				i++
				continue
			}
		}

		// Strings
		if ch == '\'' {
			if strings.TrimSpace(script[start:i]) == "" {
				stmtLine = line
			}
			inSingle = true
			continue
		}
		if ch == '"' {
			if strings.TrimSpace(script[start:i]) == "" {
				stmtLine = line
			}
			inDouble = true
			continue
		}
		if ch == '`' {
			if strings.TrimSpace(script[start:i]) == "" {
				stmtLine = line
			}
			inBacktick = true
			continue
		}
		if ch == '/' && canStartRegex {
			inRegex = true
			continue
		}

		// Check newline-based statement split at top level when next non-space token starts `db.` or `use `
		if ch == '\n' && atTop() {
			if startsNewMQLStatement(script, i+1) && strings.TrimSpace(script[start:i]) != "" && !isOnlyComments(script[start:i]) {
				flush(i)
				stmtLine = line
				canStartRegex = true
				continue
			}
		}

		if strings.TrimSpace(script[start:i]) == "" && !unicode.IsSpace(rune(ch)) {
			stmtLine = line
		}

		switch ch {
		case '(':
			depthParen++
			canStartRegex = true
		case ')':
			if depthParen > 0 {
				depthParen--
			}
			canStartRegex = false
		case '{':
			depthBrace++
			canStartRegex = true
		case '}':
			if depthBrace > 0 {
				depthBrace--
			}
			canStartRegex = false
		case '[':
			depthBrack++
			canStartRegex = true
		case ']':
			if depthBrack > 0 {
				depthBrack--
			}
			canStartRegex = false
		case ';':
			if atTop() {
				flush(i)
				start = i + 1
				stmtLine = line
				canStartRegex = true
			}
		case ',', ':', '=', '!', '?', '&', '|', '+', '-', '*':
			canStartRegex = true
		default:
			if !unicode.IsSpace(rune(ch)) {
				canStartRegex = false
			}
		}
	}

	if start < n {
		flush(n)
	}
	return out
}

func startsNewMQLStatement(script string, pos int) bool {
	j := pos
	for j < len(script) && (script[j] == ' ' || script[j] == '\t' || script[j] == '\r') {
		j++
	}
	if j >= len(script) {
		return false
	}
	rest := script[j:]
	if strings.HasPrefix(rest, "db.") || strings.HasPrefix(rest, "db[") {
		return true
	}
	if strings.HasPrefix(rest, "use ") || strings.HasPrefix(rest, "use\t") {
		return true
	}
	return false
}

func isOnlyComments(s string) bool {
	i := 0
	n := len(s)
	for i < n {
		if unicode.IsSpace(rune(s[i])) {
			i++
			continue
		}
		if i+1 < n && s[i] == '/' && s[i+1] == '/' {
			nl := strings.IndexByte(s[i:], '\n')
			if nl < 0 {
				return true
			}
			i += nl + 1
			continue
		}
		if i+1 < n && s[i] == '/' && s[i+1] == '*' {
			end := strings.Index(s[i+2:], "*/")
			if end < 0 {
				return true
			}
			i += end + 4
			continue
		}
		return false
	}
	return true
}

// ParseScript parses one or more MQL statements using an isolated 200ms goja sandbox (English locale).
func ParseScript(defaultDB, script string) ([]DocCommand, error) {
	return ParseScriptWithLocale(defaultDB, script, i18n.LocaleEN)
}

// ParseScriptWithLocale parses one or more MQL statements using an isolated 200ms goja sandbox.
func ParseScriptWithLocale(defaultDB, script string, loc i18n.Locale) ([]DocCommand, error) {
	if strings.TrimSpace(defaultDB) == "" {
		defaultDB = "test"
	}
	slices := SplitMQLStatements(script)
	if len(slices) == 0 {
		return nil, nil
	}

	currentDB := defaultDB
	var cmds []DocCommand
	for _, sl := range slices {
		trimmed := strings.TrimSpace(sl.Text)
		if trimmed == "" {
			continue
		}
		// Handle `use <dbname>`
		if strings.HasPrefix(trimmed, "use ") || strings.HasPrefix(trimmed, "use\t") {
			target := strings.TrimSpace(strings.TrimPrefix(trimmed, "use"))
			target = strings.Trim(target, `"'`+"`")
			if target == "" {
				return nil, fmt.Errorf("%s", i18n.TLocale(loc, "mongoql.parser_use_missing_db", sl.Line))
			}
			currentDB = target
			continue
		}

		parsed, err := parseSingleStatement(currentDB, sl.Text, sl.Line, loc)
		if err != nil {
			return nil, err
		}
		cmds = append(cmds, parsed...)
	}
	return cmds, nil
}

func parseSingleStatement(defaultDB, stmt string, line int, loc i18n.Locale) ([]DocCommand, error) {
	vm := goja.New()
	timer := time.AfterFunc(mqlParseTimeout, func() {
		vm.Interrupt(i18n.TLocale(loc, "mongoql.parser_timeout", line))
	})
	defer timer.Stop()

	_ = vm.Set("__tfDefaultDB", defaultDB)
	_ = vm.Set("__tfNewObjectId", func() string {
		return bson.NewObjectID().Hex()
	})
	_ = vm.Set("__tfUUIDToB64", func(raw string) (string, error) {
		cleaned := strings.ReplaceAll(strings.TrimSpace(raw), "-", "")
		b, err := hex.DecodeString(cleaned)
		if err != nil || len(b) != 16 {
			return "", fmt.Errorf("%s", i18n.TLocale(loc, "mongoql.parser_invalid_uuid", line, raw))
		}
		return base64.StdEncoding.EncodeToString(b), nil
	})
	_ = vm.Set("__tfNormalizeDate", func(raw string) (string, error) {
		s := strings.TrimSpace(raw)
		if s == "" {
			return strconv.FormatInt(time.Now().UTC().UnixMilli(), 10), nil
		}
		if ms, err := strconv.ParseInt(s, 10, 64); err == nil {
			return strconv.FormatInt(ms, 10), nil
		}
		layouts := []string{
			time.RFC3339Nano,
			time.RFC3339,
			"2006-01-02T15:04:05",
			"2006-01-02 15:04:05",
			"2006-01-02",
		}
		for _, lay := range layouts {
			if tm, err := time.Parse(lay, s); err == nil {
				return strconv.FormatInt(tm.UTC().UnixMilli(), 10), nil
			}
		}
		return "", fmt.Errorf("%s", i18n.TLocale(loc, "mongoql.parser_invalid_date", line, raw))
	})

	if _, err := vm.RunString(mqlSandboxPrelude); err != nil {
		return nil, fmt.Errorf("%s: %w", i18n.TLocale(loc, "mongoql.parser_init_sandbox_failed"), err)
	}

	if _, err := vm.RunString(stmt); err != nil {
		return nil, fmt.Errorf("%s", i18n.TLocale(loc, "mongoql.parser_syntax_err", line, err))
	}

	rawJSONVal, err := vm.RunString("JSON.stringify(__tfCommands)")
	if err != nil {
		return nil, fmt.Errorf("%s", i18n.TLocale(loc, "mongoql.parser_extract_failed", line, err))
	}
	var captured []rawCapturedCmd
	if err := json.Unmarshal([]byte(rawJSONVal.String()), &captured); err != nil {
		return nil, fmt.Errorf("%s: %w", i18n.TLocale(loc, "mongoql.parser_payload_failed", line), err)
	}

	out := make([]DocCommand, 0, len(captured))
	for _, rc := range captured {
		if rc.UnsupportedErr != "" {
			msg := rc.UnsupportedErr
			switch msg {
			case "UNSUPPORTED_FOREACH":
				msg = i18n.TLocale(loc, "mongoql.parser_foreach_unsupported")
			case "UNSUPPORTED_MAP":
				msg = i18n.TLocale(loc, "mongoql.parser_map_unsupported")
			}
			return nil, fmt.Errorf("%s", i18n.TLocale(loc, "mongoql.parser_line_err", line, msg))
		}
		cmd, err := convertCapturedCommand(rc, line, stmt, loc)
		if err != nil {
			return nil, err
		}
		out = append(out, cmd)
	}
	return out, nil
}

func convertCapturedCommand(rc rawCapturedCmd, line int, rawText string, loc i18n.Locale) (DocCommand, error) {
	cmd := DocCommand{
		DB:               rc.DB,
		Collection:       rc.Collection,
		Op:               rc.Op,
		Limit:            rc.Limit,
		Skip:             rc.Skip,
		MaxTimeMS:        rc.MaxTimeMS,
		Explain:          rc.Explain,
		ExplainVerbosity: rc.ExplainVerbosity,
		ExplainInnerOp:   rc.ExplainInnerOp,
		Field:            rc.Field,
		IndexName:        rc.IndexName,
		Line:             line,
		RawText:          rawText,
	}

	var err error
	if len(rc.Filter) > 0 && string(rc.Filter) != "null" {
		cmd.FilterEJSON = string(rc.Filter)
		if cmd.Filter, err = unmarshalEJSONDoc(rc.Filter); err != nil {
			return DocCommand{}, fmt.Errorf("%s: %w", i18n.TLocale(loc, "mongoql.parser_bson_err", line, "filter"), err)
		}
	}
	if len(rc.Update) > 0 && string(rc.Update) != "null" {
		cmd.UpdateEJSON = string(rc.Update)
		trimmed := strings.TrimSpace(string(rc.Update))
		if strings.HasPrefix(trimmed, "[") {
			if cmd.UpdatePipeline, err = unmarshalEJSONPipeline(rc.Update); err != nil {
				return DocCommand{}, fmt.Errorf("%s: %w", i18n.TLocale(loc, "mongoql.parser_update_pipeline_err", line), err)
			}
		} else {
			if cmd.Update, err = unmarshalEJSONDoc(rc.Update); err != nil {
				return DocCommand{}, fmt.Errorf("%s: %w", i18n.TLocale(loc, "mongoql.parser_bson_err", line, "update"), err)
			}
		}
	}
	if len(rc.Document) > 0 && string(rc.Document) != "null" {
		if cmd.Document, err = unmarshalEJSONDoc(rc.Document); err != nil {
			return DocCommand{}, fmt.Errorf("%s: %w", i18n.TLocale(loc, "mongoql.parser_bson_err", line, "document"), err)
		}
	}
	if len(rc.Documents) > 0 {
		cmd.Documents = make([]bson.D, 0, len(rc.Documents))
		for idx, rawDoc := range rc.Documents {
			d, derr := unmarshalEJSONDoc(rawDoc)
			if derr != nil {
				return DocCommand{}, fmt.Errorf("%s: %w", i18n.TLocale(loc, "mongoql.parser_bson_err", line, fmt.Sprintf("documents[%d]", idx)), derr)
			}
			cmd.Documents = append(cmd.Documents, d)
		}
	}
	if len(rc.Pipeline) > 0 {
		cmd.Pipeline = make([]bson.D, 0, len(rc.Pipeline))
		cmd.PipelineEJSON = make([]string, 0, len(rc.Pipeline))
		for idx, rawStage := range rc.Pipeline {
			cmd.PipelineEJSON = append(cmd.PipelineEJSON, string(rawStage))
			d, derr := unmarshalEJSONDoc(rawStage)
			if derr != nil {
				return DocCommand{}, fmt.Errorf("%s: %w", i18n.TLocale(loc, "mongoql.parser_bson_err", line, fmt.Sprintf("pipeline[%d]", idx)), derr)
			}
			cmd.Pipeline = append(cmd.Pipeline, d)
		}
	}
	if len(rc.Projection) > 0 && string(rc.Projection) != "null" {
		cmd.ProjectionEJSON = string(rc.Projection)
		if cmd.Projection, err = unmarshalEJSONDoc(rc.Projection); err != nil {
			return DocCommand{}, fmt.Errorf("%s: %w", i18n.TLocale(loc, "mongoql.parser_bson_err", line, "projection"), err)
		}
	}
	if len(rc.Sort) > 0 && string(rc.Sort) != "null" {
		cmd.SortEJSON = string(rc.Sort)
		if cmd.Sort, err = unmarshalEJSONDoc(rc.Sort); err != nil {
			return DocCommand{}, fmt.Errorf("%s: %w", i18n.TLocale(loc, "mongoql.parser_bson_err", line, "sort"), err)
		}
	}
	if len(rc.Hint) > 0 && string(rc.Hint) != "null" {
		var s string
		if json.Unmarshal(rc.Hint, &s) == nil {
			cmd.Hint = s
		} else if d, derr := unmarshalEJSONDoc(rc.Hint); derr == nil {
			cmd.Hint = d
		}
	}
	if len(rc.IndexKeys) > 0 && string(rc.IndexKeys) != "null" {
		if cmd.IndexKeys, err = unmarshalEJSONDoc(rc.IndexKeys); err != nil {
			return DocCommand{}, fmt.Errorf("%s: %w", i18n.TLocale(loc, "mongoql.parser_bson_err", line, "index keys"), err)
		}
	}
	if len(rc.IndexOptions) > 0 && string(rc.IndexOptions) != "null" {
		if cmd.IndexOptions, err = unmarshalEJSONDoc(rc.IndexOptions); err != nil {
			return DocCommand{}, fmt.Errorf("%s: %w", i18n.TLocale(loc, "mongoql.parser_bson_err", line, "index options"), err)
		}
	}
	if len(rc.Command) > 0 && string(rc.Command) != "null" {
		cmd.CommandEJSON = string(rc.Command)
		if cmd.Command, err = unmarshalEJSONDoc(rc.Command); err != nil {
			return DocCommand{}, fmt.Errorf("%s: %w", i18n.TLocale(loc, "mongoql.parser_bson_err", line, "command"), err)
		}
	}
	return cmd, nil
}

func unmarshalEJSONDoc(data []byte) (bson.D, error) {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		return nil, nil
	}
	var doc bson.D
	if err := bson.UnmarshalExtJSON([]byte(trimmed), false, &doc); err != nil {
		return nil, err
	}
	return doc, nil
}

func unmarshalEJSONPipeline(data []byte) ([]bson.D, error) {
	var rawStages []json.RawMessage
	if err := json.Unmarshal(data, &rawStages); err != nil {
		return nil, err
	}
	out := make([]bson.D, 0, len(rawStages))
	for _, rs := range rawStages {
		d, err := unmarshalEJSONDoc(rs)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, nil
}

const mqlSandboxPrelude = `
var __tfCommands = [];

function ObjectId(hex) {
  if (hex === undefined || hex === null || hex === '') {
    hex = __tfNewObjectId();
  }
  return { "$oid": String(hex) };
}
var ObjectID = ObjectId;

function ISODate(s) {
  return { "$date": { "$numberLong": __tfNormalizeDate(s === undefined ? "" : String(s)) } };
}
function NumberLong(v) {
  return { "$numberLong": String(v) };
}
var Int64 = NumberLong;
function NumberInt(v) {
  return { "$numberInt": String(parseInt(v, 10)) };
}
var Int32 = NumberInt;
function NumberDecimal(v) {
  return { "$numberDecimal": String(v) };
}
var Decimal128 = NumberDecimal;
function NumberDouble(v) {
  return { "$numberDouble": String(v) };
}
var Double = NumberDouble;
function UUID(s) {
  return { "$binary": { "base64": __tfUUIDToB64(String(s)), "subType": "04" } };
}
function Timestamp(t, i) {
  if (typeof t === 'object' && t !== null) {
    return { "$timestamp": { "t": Number(t.t || 0), "i": Number(t.i || 0) } };
  }
  return { "$timestamp": { "t": Number(t || 0), "i": Number(i || 0) } };
}
function BinData(subType, b64) {
  var hexSub = Number(subType || 0).toString(16);
  if (hexSub.length < 2) hexSub = "0" + hexSub;
  return { "$binary": { "base64": String(b64 || ""), "subType": hexSub } };
}
var MinKey = { "$minKey": 1 };
var MaxKey = { "$maxKey": 1 };

var __tfEjsonTagKeys = {
  "$oid": true, "$date": true, "$numberLong": true, "$numberInt": true,
  "$numberDecimal": true, "$numberDouble": true, "$timestamp": true,
  "$binary": true, "$regularExpression": true, "$minKey": true, "$maxKey": true,
  "$undefined": true, "$dbPointer": true, "$symbol": true, "$code": true
};

function __tfIsEjsonTagged(obj) {
  if (!obj || typeof obj !== 'object') return false;
  var keys = Object.keys(obj);
  if (keys.length === 1 && __tfEjsonTagKeys[keys[0]]) return true;
  if (keys.length === 2 && obj.$ref !== undefined && obj.$id !== undefined) return true;
  return false;
}

function __tfToEjson(val) {
  if (val === undefined) return undefined;
  if (val === null) return null;
  if (typeof val === 'boolean' || typeof val === 'string') return val;
  if (typeof val === 'number') {
    if (!isFinite(val)) return { "$numberDouble": String(val) };
    return val;
  }
  if (val instanceof Date || Object.prototype.toString.call(val) === '[object Date]') {
    return { "$date": { "$numberLong": String(val.getTime()) } };
  }
  if (val instanceof RegExp || Object.prototype.toString.call(val) === '[object RegExp]') {
    var rxFlags = val.flags;
    if (rxFlags === undefined) {
      rxFlags = (val.ignoreCase ? "i" : "") + (val.multiline ? "m" : "") + (val.global ? "g" : "");
    }
    return { "$regularExpression": { "pattern": String(val.source || ""), "options": String(rxFlags || "") } };
  }
  if (Array.isArray(val)) {
    return val.map(function(item) { return __tfToEjson(item); });
  }
  if (typeof val === 'object') {
    if (__tfIsEjsonTagged(val)) return val;
    var out = {};
    var keys = Object.keys(val);
    for (var i = 0; i < keys.length; i++) {
      var k = keys[i];
      var converted = __tfToEjson(val[k]);
      if (converted !== undefined) out[k] = converted;
    }
    return out;
  }
  return String(val);
}

function __tfCursorChain(cmd) {
  var c = {
    sort: function(s) { cmd.sort = __tfToEjson(s); return c; },
    limit: function(n) { cmd.limit = Number(n); return c; },
    skip: function(n) { cmd.skip = Number(n); return c; },
    project: function(p) { cmd.projection = __tfToEjson(p); return c; },
    projection: function(p) { cmd.projection = __tfToEjson(p); return c; },
    hint: function(h) { cmd.hint = __tfToEjson(h); return c; },
    maxTimeMS: function(ms) { cmd.maxTimeMS = Number(ms); return c; },
    count: function() {
      cmd.op = "countDocuments";
      return c;
    },
    explain: function(verbosity) {
      cmd.explainInnerOp = cmd.op;
      cmd.op = "explain";
      cmd.explain = true;
      cmd.explainVerbosity = verbosity ? String(verbosity) : "executionStats";
      return c;
    },
    forEach: function() {
      cmd.unsupportedErr = "UNSUPPORTED_FOREACH";
      return c;
    },
    map: function() {
      cmd.unsupportedErr = "UNSUPPORTED_MAP";
      return c;
    },
    toArray: function() { return c; },
    pretty: function() { return c; }
  };
  return c;
}

function __tfMakeColl(dbName, collName) {
  function pushCmd(op, patch) {
    var cmd = { db: dbName, collection: collName, op: op };
    if (patch) {
      for (var k in patch) cmd[k] = patch[k];
    }
    __tfCommands.push(cmd);
    return cmd;
  }
  return {
    find: function(filter, projection) {
      var cmd = pushCmd("find", {
        filter: filter ? __tfToEjson(filter) : {},
        projection: projection ? __tfToEjson(projection) : null
      });
      return __tfCursorChain(cmd);
    },
    findOne: function(filter, projection) {
      var cmd = pushCmd("findOne", {
        filter: filter ? __tfToEjson(filter) : {},
        projection: projection ? __tfToEjson(projection) : null,
        limit: 1
      });
      return __tfCursorChain(cmd);
    },
    aggregate: function(pipeline, opts) {
      var stages = Array.isArray(pipeline) ? pipeline.map(__tfToEjson) : [];
      var patch = { pipeline: stages };
      if (opts && opts.maxTimeMS) patch.maxTimeMS = Number(opts.maxTimeMS);
      if (opts && opts.hint) patch.hint = __tfToEjson(opts.hint);
      var cmd = pushCmd("aggregate", patch);
      return __tfCursorChain(cmd);
    },
    countDocuments: function(filter, opts) {
      var patch = { filter: filter ? __tfToEjson(filter) : {} };
      if (opts && opts.maxTimeMS) patch.maxTimeMS = Number(opts.maxTimeMS);
      var cmd = pushCmd("countDocuments", patch);
      return __tfCursorChain(cmd);
    },
    estimatedDocumentCount: function() {
      return __tfCursorChain(pushCmd("estimatedDocumentCount", {}));
    },
    distinct: function(field, filter) {
      var cmd = pushCmd("distinct", {
        field: String(field || ""),
        filter: filter ? __tfToEjson(filter) : {}
      });
      return __tfCursorChain(cmd);
    },
    insertOne: function(doc) {
      return pushCmd("insertOne", { document: __tfToEjson(doc || {}) });
    },
    insertMany: function(docs) {
      var arr = Array.isArray(docs) ? docs.map(__tfToEjson) : [];
      return pushCmd("insertMany", { documents: arr });
    },
    updateOne: function(filter, update) {
      return pushCmd("updateOne", {
        filter: __tfToEjson(filter || {}),
        update: __tfToEjson(update || {})
      });
    },
    updateMany: function(filter, update) {
      return pushCmd("updateMany", {
        filter: __tfToEjson(filter || {}),
        update: __tfToEjson(update || {})
      });
    },
    replaceOne: function(filter, doc) {
      return pushCmd("replaceOne", {
        filter: __tfToEjson(filter || {}),
        document: __tfToEjson(doc || {})
      });
    },
    deleteOne: function(filter) {
      return pushCmd("deleteOne", { filter: __tfToEjson(filter || {}) });
    },
    deleteMany: function(filter) {
      return pushCmd("deleteMany", { filter: __tfToEjson(filter || {}) });
    },
    createIndex: function(keys, opts) {
      return pushCmd("createIndex", {
        indexKeys: __tfToEjson(keys || {}),
        indexOptions: opts ? __tfToEjson(opts) : {}
      });
    },
    createIndexes: function(keys, opts) {
      return pushCmd("createIndex", {
        indexKeys: Array.isArray(keys) ? __tfToEjson(keys[0] || {}) : __tfToEjson(keys || {}),
        indexOptions: opts ? __tfToEjson(opts) : {}
      });
    },
    dropIndex: function(nameOrSpec) {
      if (typeof nameOrSpec === 'string') {
        return pushCmd("dropIndex", { indexName: nameOrSpec });
      }
      return pushCmd("dropIndex", { indexKeys: __tfToEjson(nameOrSpec || {}) });
    },
    hideIndex: function(name) {
      return pushCmd("hideIndex", { indexName: String(name || "") });
    },
    unhideIndex: function(name) {
      return pushCmd("unhideIndex", { indexName: String(name || "") });
    },
    getIndexes: function() {
      return pushCmd("getIndexes", {});
    },
    stats: function() {
      return pushCmd("stats", {});
    },
    drop: function() {
      return pushCmd("drop", {});
    },
    renameCollection: function(target, dropTarget) {
      var targetStr = String(target || "");
      var toNs = targetStr.indexOf(".") >= 0 ? targetStr : (dbName + "." + targetStr);
      return pushCmd("renameCollection", {
        command: __tfToEjson({
          renameCollection: dbName + "." + collName,
          to: toNs,
          dropTarget: Boolean(dropTarget)
        })
      });
    },
    validate: function(opts) {
      var cmd = { validate: collName };
      if (opts && typeof opts === 'object') {
        for (var k in opts) cmd[k] = opts[k];
      }
      return pushCmd("runCommand", { command: __tfToEjson(cmd) });
    },
    compact: function(opts) {
      var cmd = { compact: collName };
      if (opts && typeof opts === 'object') {
        for (var k in opts) cmd[k] = opts[k];
      }
      return pushCmd("runCommand", { command: __tfToEjson(cmd) });
    },
    explain: function(verbosity) {
      var expVerb = verbosity ? String(verbosity) : "executionStats";
      return {
        find: function(filter, projection) {
          var cmd = pushCmd("explain", {
            explain: true,
            explainVerbosity: expVerb,
            explainInnerOp: "find",
            filter: filter ? __tfToEjson(filter) : {},
            projection: projection ? __tfToEjson(projection) : null
          });
          return __tfCursorChain(cmd);
        },
        aggregate: function(pipeline) {
          var stages = Array.isArray(pipeline) ? pipeline.map(__tfToEjson) : [];
          var cmd = pushCmd("explain", {
            explain: true,
            explainVerbosity: expVerb,
            explainInnerOp: "aggregate",
            pipeline: stages
          });
          return __tfCursorChain(cmd);
        }
      };
    }
  };
}

function __tfMakeDB(dbName) {
  var base = {
    getCollection: function(name) { return __tfMakeColl(dbName, String(name)); },
    getSiblingDB: function(other) { return __tfMakeDB(String(other)); },
    runCommand: function(doc) {
      __tfCommands.push({ db: dbName, collection: "$cmd", op: "runCommand", command: __tfToEjson(doc || {}) });
      return {};
    },
    adminCommand: function(doc) {
      __tfCommands.push({ db: "admin", collection: "$cmd", op: "adminCommand", command: __tfToEjson(doc || {}) });
      return {};
    },
    createCollection: function(name, opts) {
      var cmd = { create: String(name) };
      if (opts && typeof opts === 'object') {
        for (var k in opts) cmd[k] = opts[k];
      }
      __tfCommands.push({ db: dbName, collection: String(name), op: "createCollection", command: __tfToEjson(cmd) });
      return {};
    },
    createView: function(viewName, source, pipeline, opts) {
      var stages = Array.isArray(pipeline) ? pipeline.map(__tfToEjson) : [];
      var cmd = { create: String(viewName), viewOn: String(source), pipeline: stages };
      if (opts && typeof opts === 'object') {
        for (var k in opts) cmd[k] = __tfToEjson(opts[k]);
      }
      __tfCommands.push({ db: dbName, collection: String(viewName), op: "createView", command: __tfToEjson(cmd) });
      return {};
    },
    dropDatabase: function() {
      __tfCommands.push({ db: dbName, collection: "$cmd", op: "dropDatabase" });
      return {};
    },
    getCollectionNames: function() {
      __tfCommands.push({ db: dbName, collection: "$cmd", op: "runCommand", command: { listCollections: 1, nameOnly: true } });
      return [];
    },
    setProfilingLevel: function(level, opts) {
      var cmd = { profile: Number(level) };
      if (opts && typeof opts === 'object') {
        for (var k in opts) cmd[k] = opts[k];
      }
      __tfCommands.push({ db: dbName, collection: "$cmd", op: "runCommand", command: __tfToEjson(cmd) });
      return {};
    }
  };
  return new Proxy(base, {
    get: function(target, prop) {
      if (prop in target) return target[prop];
      if (typeof prop === 'symbol') return undefined;
      return __tfMakeColl(dbName, String(prop));
    }
  });
}

var db = __tfMakeDB(__tfDefaultDB);
`
