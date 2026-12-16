package mongoql

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/haloka/TableFold/internal/i18n"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// CodegenOptions configures AST-to-driver source code generation.
type CodegenOptions struct {
	IncludeImports bool   `json:"includeImports"`
	Style          string `json:"style"` // "builder" | "raw"
}

// CodegenResult returns generated target-language driver code and type/fallback annotations.
type CodegenResult struct {
	Language     string   `json:"language"`
	Code         string   `json:"code"`
	FallbackRaw  bool     `json:"fallbackRaw"`
	Warnings     []string `json:"warnings,omitempty"`
	TypeMappings []string `json:"typeMappings,omitempty"`
}

// GenerateDriverCode parses MQL and emits idiomatic MongoDB driver code for java-spring, java-driver, go, nodejs, or python.
func GenerateDriverCode(defaultDB, script, lang string, opts CodegenOptions, loc i18n.Locale) (*CodegenResult, error) {
	normLang := normalizeCodegenLang(lang)
	if normLang == "" {
		return nil, fmt.Errorf("%s", i18n.TLocale(loc, "mongoql.codegen_unsupported_lang", lang))
	}
	if strings.TrimSpace(defaultDB) == "" {
		defaultDB = "test"
	}
	cmds, err := ParseScriptWithLocale(defaultDB, script, loc)
	if err != nil {
		return nil, err
	}
	if len(cmds) == 0 {
		return nil, fmt.Errorf("%s", i18n.TLocale(loc, "mongoql.no_statements"))
	}

	var target *DocCommand
	for i := range cmds {
		if cmds[i].Collection != "" && cmds[i].Collection != "$cmd" {
			target = &cmds[i]
			break
		}
	}
	if target == nil {
		target = &cmds[0]
	}

	style := strings.ToLower(strings.TrimSpace(opts.Style))
	if style == "" {
		style = "builder"
	}

	ctx := &codegenCtx{
		lang:      normLang,
		style:     style,
		defaultDB: defaultDB,
		imports:   map[string]bool{},
		mappings:  map[string]bool{},
	}
	if len(cmds) > 1 {
		ctx.addWarning(i18n.TLocale(loc, "mongoql.codegen_multi_stmt_warn", len(cmds)))
	}

	var body string
	switch normLang {
	case "java-spring":
		body = ctx.emitJavaSpring(*target, loc)
	case "java-driver":
		body = ctx.emitJavaDriver(*target, loc)
	case "go":
		body = ctx.emitGo(*target, loc)
	case "nodejs":
		body = ctx.emitNodeJS(*target, loc)
	case "python":
		body = ctx.emitPython(*target, loc)
	}
	if ctx.unsupportedOp != "" {
		return nil, fmt.Errorf("%s", i18n.TLocale(loc, "mongoql.codegen_unsupported_op", ctx.unsupportedOp))
	}

	var out strings.Builder
	if opts.IncludeImports {
		imps := sortedKeys(ctx.imports)
		if len(imps) > 0 {
			switch normLang {
			case "go":
				out.WriteString("import (\n")
				for _, im := range imps {
					out.WriteString("\t")
					out.WriteString(im)
					out.WriteString("\n")
				}
				out.WriteString(")\n\n")
			default:
				for _, im := range imps {
					out.WriteString(im)
					out.WriteString("\n")
				}
				out.WriteString("\n")
			}
		}
	}
	out.WriteString(strings.TrimRight(body, "\n"))
	out.WriteString("\n")

	return &CodegenResult{
		Language:     normLang,
		Code:         out.String(),
		FallbackRaw:  ctx.fallbackRaw,
		Warnings:     ctx.warnings,
		TypeMappings: sortedKeys(ctx.mappings),
	}, nil
}

func normalizeCodegenLang(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "java-spring", "spring", "spring-data":
		return "java-spring"
	case "java-driver", "java", "java-sync":
		return "java-driver"
	case "go", "golang":
		return "go"
	case "nodejs", "node", "js", "ts", "typescript", "javascript":
		return "nodejs"
	case "python", "py", "pymongo":
		return "python"
	default:
		return ""
	}
}

type codegenCtx struct {
	lang          string
	style         string
	defaultDB     string
	imports       map[string]bool
	mappings      map[string]bool
	warnings      []string
	fallbackRaw   bool
	unsupportedOp string
	goNeedMustOID bool
	goNeedMustDec bool
}

func (c *codegenCtx) addWarning(w string) {
	for _, existing := range c.warnings {
		if existing == w {
			return
		}
	}
	c.warnings = append(c.warnings, w)
}

// ---------- Java Spring Data MongoDB ----------

func (c *codegenCtx) emitJavaSpring(cmd DocCommand, loc i18n.Locale) string {
	c.imports["import org.springframework.data.mongodb.core.MongoTemplate;"] = true
	c.imports["import org.bson.Document;"] = true
	c.imports["import java.util.List;"] = true

	collLit := quoteJavaOrJSString(cmd.Collection)
	useRaw := c.style == "raw"
	var prefix string
	if cmd.DB != "" && cmd.DB != c.defaultDB {
		c.addWarning(i18n.TLocale(loc, "mongoql.codegen_spring_db_warn", cmd.DB))
		prefix = fmt.Sprintf("// Target database: %s\n", cmd.DB)
	}

	switch cmd.Op {
	case "find", "findOne":
		c.imports["import org.springframework.data.mongodb.core.query.Query;"] = true
		c.imports["import org.springframework.data.mongodb.core.query.Criteria;"] = true
		critExpr, ok := c.buildSpringCriteria(cmd.Filter)
		projSimple := len(cmd.Projection) == 0 || isSimpleProjectionDoc(cmd.Projection)
		sortSimple := len(cmd.Sort) == 0 || isSimpleSortDoc(cmd.Sort)
		if !ok || !projSimple || useRaw {
			if !ok || !projSimple {
				c.fallbackRaw = true
				c.addWarning(i18n.TLocale(loc, "mongoql.codegen_raw_fallback"))
			}
			c.imports["import org.springframework.data.mongodb.core.query.BasicQuery;"] = true
			ej := ejsonStringOrEmpty(cmd.Filter)
			var b strings.Builder
			b.WriteString(prefix)
			b.WriteString(fmt.Sprintf("BasicQuery query = new BasicQuery(%s", quoteJavaOrJSString(ej)))
			if len(cmd.Projection) > 0 {
				b.WriteString(fmt.Sprintf(", %s", quoteJavaOrJSString(ejsonStringOrEmpty(cmd.Projection))))
			}
			b.WriteString(");\n")
			c.appendSpringSortLimit(&b, cmd, sortSimple, loc)
			if cmd.Op == "findOne" {
				b.WriteString(fmt.Sprintf("Document doc = mongoTemplate.findOne(query, Document.class, %s);", collLit))
			} else {
				b.WriteString(fmt.Sprintf("List<Document> rows = mongoTemplate.find(query, Document.class, %s);", collLit))
			}
			return b.String()
		}
		var b strings.Builder
		b.WriteString(prefix)
		b.WriteString(fmt.Sprintf("Query query = new Query(%s);\n", critExpr))
		if len(cmd.Projection) > 0 {
			c.appendSpringProjection(&b, cmd.Projection)
		}
		c.appendSpringSortLimit(&b, cmd, sortSimple, loc)
		if cmd.Op == "findOne" {
			b.WriteString(fmt.Sprintf("Document doc = mongoTemplate.findOne(query, Document.class, %s);", collLit))
		} else {
			b.WriteString(fmt.Sprintf("List<Document> rows = mongoTemplate.find(query, Document.class, %s);", collLit))
		}
		return b.String()

	case "aggregate":
		c.imports["import org.springframework.data.mongodb.core.aggregation.Aggregation;"] = true
		c.imports["import org.springframework.data.mongodb.core.query.Criteria;"] = true
		if useRaw {
			return prefix + c.emitJavaSpringRawAgg(cmd)
		}
		stages, ok := c.buildSpringStages(cmd.Pipeline)
		if !ok {
			c.fallbackRaw = true
			c.addWarning(i18n.TLocale(loc, "mongoql.codegen_raw_fallback"))
			return prefix + c.emitJavaSpringRawAgg(cmd)
		}
		var b strings.Builder
		b.WriteString(prefix)
		b.WriteString("Aggregation agg = Aggregation.newAggregation(\n")
		for i, st := range stages {
			comma := ","
			if i == len(stages)-1 {
				comma = ""
			}
			b.WriteString("    " + st + comma + "\n")
		}
		b.WriteString(");\n")
		b.WriteString(fmt.Sprintf("List<Document> rows = mongoTemplate\n    .aggregate(agg, %s, Document.class)\n    .getMappedResults();", collLit))
		return b.String()

	case "countDocuments":
		c.imports["import org.springframework.data.mongodb.core.query.Query;"] = true
		c.imports["import org.springframework.data.mongodb.core.query.Criteria;"] = true
		critExpr, ok := c.buildSpringCriteria(cmd.Filter)
		if !ok || useRaw {
			if !ok {
				c.fallbackRaw = true
				c.addWarning(i18n.TLocale(loc, "mongoql.codegen_raw_fallback"))
			}
			c.imports["import org.springframework.data.mongodb.core.query.BasicQuery;"] = true
			return prefix + fmt.Sprintf("long count = mongoTemplate.count(new BasicQuery(%s), %s);", quoteJavaOrJSString(ejsonStringOrEmpty(cmd.Filter)), collLit)
		}
		return prefix + fmt.Sprintf("long count = mongoTemplate.count(new Query(%s), %s);", critExpr, collLit)

	case "estimatedDocumentCount":
		return prefix + fmt.Sprintf("long count = mongoTemplate.getCollection(%s).estimatedDocumentCount();", collLit)

	case "distinct":
		c.imports["import java.util.ArrayList;"] = true
		fExpr := c.javaDocLiteral(cmd.Filter, 0)
		return prefix + fmt.Sprintf("List<Object> values = mongoTemplate.getCollection(%s)\n    .distinct(%s, %s, Object.class)\n    .into(new ArrayList<>());",
			collLit, quoteJavaOrJSString(cmd.Field), fExpr)

	case "insertOne":
		docExpr := c.javaDocLiteral(cmd.Document, 0)
		return prefix + fmt.Sprintf("Document doc = %s;\nDocument saved = mongoTemplate.insert(doc, %s);", docExpr, collLit)

	case "insertMany":
		c.imports["import java.util.Arrays;"] = true
		c.imports["import java.util.Collection;"] = true
		docs := make([]string, 0, len(cmd.Documents))
		for _, d := range cmd.Documents {
			docs = append(docs, c.javaDocLiteral(d, 1))
		}
		return prefix + fmt.Sprintf("Collection<Document> inserted = mongoTemplate.insert(Arrays.asList(\n    %s\n), %s);", strings.Join(docs, ",\n    "), collLit)

	case "replaceOne":
		c.imports["import com.mongodb.client.result.UpdateResult;"] = true
		c.imports["import org.springframework.data.mongodb.core.query.Query;"] = true
		c.imports["import org.springframework.data.mongodb.core.query.Criteria;"] = true
		critExpr, ok := c.buildSpringCriteria(cmd.Filter)
		filterDocExpr := fmt.Sprintf("new Query(%s).getQueryObject()", critExpr)
		if !ok || useRaw {
			if !ok {
				c.fallbackRaw = true
				c.addWarning(i18n.TLocale(loc, "mongoql.codegen_raw_fallback"))
			}
			filterDocExpr = fmt.Sprintf("Document.parse(%s)", quoteJavaOrJSString(ejsonStringOrEmpty(cmd.Filter)))
		}
		return prefix + fmt.Sprintf("UpdateResult res = mongoTemplate.getCollection(%s).replaceOne(\n    %s,\n    %s\n);", collLit, filterDocExpr, c.javaDocLiteral(cmd.Document, 1))

	case "updateOne", "updateMany":
		c.imports["import org.springframework.data.mongodb.core.query.Query;"] = true
		c.imports["import org.springframework.data.mongodb.core.query.Criteria;"] = true
		c.imports["import org.springframework.data.mongodb.core.query.Update;"] = true
		c.imports["import com.mongodb.client.result.UpdateResult;"] = true
		if len(cmd.UpdatePipeline) > 0 {
			c.fallbackRaw = true
			c.addWarning(i18n.TLocale(loc, "mongoql.codegen_raw_fallback"))
			c.imports["import java.util.Arrays;"] = true
			stageParses := make([]string, 0, len(cmd.UpdatePipeline))
			for _, st := range cmd.UpdatePipeline {
				stageParses = append(stageParses, fmt.Sprintf("Document.parse(%s)", quoteJavaOrJSString(ejsonStringOrEmpty(st))))
			}
			return prefix + fmt.Sprintf("UpdateResult res = mongoTemplate.getCollection(%s).%s(\n    Document.parse(%s),\n    Arrays.asList(\n        %s\n    )\n);",
				collLit, cmd.Op, quoteJavaOrJSString(ejsonStringOrEmpty(cmd.Filter)), strings.Join(stageParses, ",\n        "))
		}
		critExpr, ok := c.buildSpringCriteria(cmd.Filter)
		updExpr, uok := c.buildSpringUpdate(cmd.Update)
		if !ok || !uok || useRaw {
			if !ok || !uok {
				c.fallbackRaw = true
				c.addWarning(i18n.TLocale(loc, "mongoql.codegen_raw_fallback"))
			}
			c.imports["import org.springframework.data.mongodb.core.query.BasicQuery;"] = true
			c.imports["import org.springframework.data.mongodb.core.query.BasicUpdate;"] = true
			method := "updateFirst"
			if cmd.Op == "updateMany" {
				method = "updateMulti"
			}
			return prefix + fmt.Sprintf("UpdateResult res = mongoTemplate.%s(\n    new BasicQuery(%s),\n    new BasicUpdate(%s),\n    %s);",
				method, quoteJavaOrJSString(ejsonStringOrEmpty(cmd.Filter)), quoteJavaOrJSString(ejsonStringOrEmpty(cmd.Update)), collLit)
		}
		method := "updateFirst"
		if cmd.Op == "updateMany" {
			method = "updateMulti"
		}
		return prefix + fmt.Sprintf("UpdateResult res = mongoTemplate.%s(\n    new Query(%s),\n    %s,\n    %s);", method, critExpr, updExpr, collLit)

	case "deleteOne", "deleteMany":
		c.imports["import org.springframework.data.mongodb.core.query.Query;"] = true
		c.imports["import org.springframework.data.mongodb.core.query.Criteria;"] = true
		c.imports["import com.mongodb.client.result.DeleteResult;"] = true
		critExpr, ok := c.buildSpringCriteria(cmd.Filter)
		if cmd.Op == "deleteOne" {
			if !ok || useRaw {
				if !ok {
					c.fallbackRaw = true
					c.addWarning(i18n.TLocale(loc, "mongoql.codegen_raw_fallback"))
				}
				return prefix + fmt.Sprintf("DeleteResult res = mongoTemplate.getCollection(%s).deleteOne(Document.parse(%s));", collLit, quoteJavaOrJSString(ejsonStringOrEmpty(cmd.Filter)))
			}
			return prefix + fmt.Sprintf("DeleteResult res = mongoTemplate.getCollection(%s).deleteOne(new Query(%s).getQueryObject());", collLit, critExpr)
		}
		if !ok || useRaw {
			if !ok {
				c.fallbackRaw = true
				c.addWarning(i18n.TLocale(loc, "mongoql.codegen_raw_fallback"))
			}
			c.imports["import org.springframework.data.mongodb.core.query.BasicQuery;"] = true
			return prefix + fmt.Sprintf("DeleteResult res = mongoTemplate.remove(new BasicQuery(%s), %s);", quoteJavaOrJSString(ejsonStringOrEmpty(cmd.Filter)), collLit)
		}
		return prefix + fmt.Sprintf("DeleteResult res = mongoTemplate.remove(new Query(%s), %s);", critExpr, collLit)

	case "createIndex":
		if len(cmd.IndexOptions) > 0 {
			c.imports["import com.mongodb.client.model.IndexOptions;"] = true
			return prefix + fmt.Sprintf("String idxName = mongoTemplate.getCollection(%s).createIndex(%s, new IndexOptions()); // options: %s",
				collLit, c.javaDocLiteral(cmd.IndexKeys, 0), ejsonStringOrEmpty(cmd.IndexOptions))
		}
		return prefix + fmt.Sprintf("String idxName = mongoTemplate.getCollection(%s).createIndex(%s);", collLit, c.javaDocLiteral(cmd.IndexKeys, 0))

	case "getIndexes":
		c.imports["import java.util.ArrayList;"] = true
		return prefix + fmt.Sprintf("List<Document> indexes = mongoTemplate.getCollection(%s).listIndexes().into(new ArrayList<>());", collLit)

	case "drop":
		return prefix + fmt.Sprintf("mongoTemplate.dropCollection(%s);", collLit)

	default:
		if len(cmd.Command) == 0 {
			c.unsupportedOp = cmd.Op
			return ""
		}
		c.fallbackRaw = true
		c.addWarning(i18n.TLocale(loc, "mongoql.codegen_raw_fallback"))
		return prefix + fmt.Sprintf("Document res = mongoTemplate.executeCommand(Document.parse(%s));", quoteJavaOrJSString(ejsonStringOrEmpty(cmd.Command)))
	}
}

func (c *codegenCtx) emitJavaSpringRawAgg(cmd DocCommand) string {
	c.imports["import org.springframework.data.mongodb.core.aggregation.Aggregation;"] = true
	c.imports["import org.springframework.data.mongodb.core.aggregation.AggregationOperation;"] = true
	var b strings.Builder
	b.WriteString("Aggregation agg = Aggregation.newAggregation(\n")
	for i, st := range cmd.Pipeline {
		comma := ","
		if i == len(cmd.Pipeline)-1 {
			comma = ""
		}
		b.WriteString(fmt.Sprintf("    (AggregationOperation) ctx -> Document.parse(%s)%s\n", quoteJavaOrJSString(ejsonStringOrEmpty(st)), comma))
	}
	b.WriteString(");\n")
	b.WriteString(fmt.Sprintf("List<Document> rows = mongoTemplate.aggregate(agg, %s, Document.class).getMappedResults();", quoteJavaOrJSString(cmd.Collection)))
	return b.String()
}

func (c *codegenCtx) buildSpringCriteria(filter bson.D) (string, bool) {
	if len(filter) == 0 {
		return "new Criteria()", true
	}
	var parts []string
	for _, el := range filter {
		if el.Key == "$expr" || el.Key == "$jsonSchema" || el.Key == "$where" || el.Key == "$text" {
			return "", false
		}
		if el.Key == "$and" || el.Key == "$or" || el.Key == "$nor" {
			arr, ok := el.Value.(bson.A)
			if !ok {
				return "", false
			}
			subParts := make([]string, 0, len(arr))
			for _, item := range arr {
				d, ok := item.(bson.D)
				if !ok {
					return "", false
				}
				sc, sok := c.buildSpringCriteria(d)
				if !sok {
					return "", false
				}
				subParts = append(subParts, sc)
			}
			opMethod := map[string]string{"$and": "andOperator", "$or": "orOperator", "$nor": "norOperator"}[el.Key]
			parts = append(parts, fmt.Sprintf("new Criteria().%s(\n        %s\n    )", opMethod, strings.Join(subParts, ",\n        ")))
			continue
		}
		if strings.HasPrefix(el.Key, "$") {
			return "", false
		}
		if subDoc, ok := el.Value.(bson.D); ok && hasDollarKeys(subDoc) {
			chain := fmt.Sprintf("Criteria.where(%q)", el.Key)
			for _, opEl := range subDoc {
				method, ok := springOpMethod(opEl.Key)
				if !ok {
					return "", false
				}
				if opEl.Key == "$in" || opEl.Key == "$nin" || opEl.Key == "$all" {
					arr, aok := opEl.Value.(bson.A)
					if !aok {
						return "", false
					}
					c.imports["import java.util.Arrays;"] = true
					chain += fmt.Sprintf(".%s(Arrays.asList(%s))", method, strings.Join(c.javaArrayElems(arr), ", "))
				} else if opEl.Key == "$exists" {
					bVal, ok := bsonTruthy(opEl.Value)
					if !ok {
						return "", false
					}
					chain += fmt.Sprintf(".exists(%t)", bVal)
				} else if opEl.Key == "$regex" {
					if rx, ok := opEl.Value.(bson.Regex); ok {
						chain += fmt.Sprintf(".regex(%s, %s)", quoteJavaOrJSString(rx.Pattern), quoteJavaOrJSString(rx.Options))
					} else {
						chain += fmt.Sprintf(".regex(%s)", c.javaValue(opEl.Value))
					}
				} else {
					chain += fmt.Sprintf(".%s(%s)", method, c.javaValue(opEl.Value))
				}
			}
			parts = append(parts, chain)
			continue
		}
		if rx, ok := el.Value.(bson.Regex); ok {
			parts = append(parts, fmt.Sprintf("Criteria.where(%s).regex(%s, %s)", quoteJavaOrJSString(el.Key), quoteJavaOrJSString(rx.Pattern), quoteJavaOrJSString(rx.Options)))
			continue
		}
		parts = append(parts, fmt.Sprintf("Criteria.where(%s).is(%s)", quoteJavaOrJSString(el.Key), c.javaValue(el.Value)))
	}
	if len(parts) == 1 {
		return parts[0], true
	}
	return fmt.Sprintf("new Criteria().andOperator(\n    %s\n)", strings.Join(parts, ",\n    ")), true
}

func springOpMethod(op string) (string, bool) {
	switch op {
	case "$eq":
		return "is", true
	case "$ne":
		return "ne", true
	case "$gt":
		return "gt", true
	case "$gte":
		return "gte", true
	case "$lt":
		return "lt", true
	case "$lte":
		return "lte", true
	case "$in":
		return "in", true
	case "$nin":
		return "nin", true
	case "$all":
		return "all", true
	case "$exists", "$regex":
		return strings.TrimPrefix(op, "$"), true
	default:
		return "", false
	}
}

func (c *codegenCtx) appendSpringProjection(b *strings.Builder, proj bson.D) {
	var inc, exc []string
	for _, el := range proj {
		include, ok := isSimpleProjectionFlag(el.Value)
		if !ok {
			continue
		}
		if el.Key == "_id" && !include {
			b.WriteString("query.fields().exclude(\"_id\");\n")
			continue
		}
		if !include {
			exc = append(exc, quoteJavaOrJSString(el.Key))
		} else {
			inc = append(inc, quoteJavaOrJSString(el.Key))
		}
	}
	if len(inc) > 0 {
		b.WriteString(fmt.Sprintf("query.fields().include(%s);\n", strings.Join(inc, ", ")))
	}
	if len(exc) > 0 {
		b.WriteString(fmt.Sprintf("query.fields().exclude(%s);\n", strings.Join(exc, ", ")))
	}
}

func (c *codegenCtx) appendSpringSortLimit(b *strings.Builder, cmd DocCommand, sortSimple bool, loc i18n.Locale) {
	if len(cmd.Sort) > 0 {
		if !sortSimple {
			c.fallbackRaw = true
			c.addWarning(i18n.TLocale(loc, "mongoql.codegen_raw_fallback"))
			b.WriteString(fmt.Sprintf("query.getSortObject().putAll(Document.parse(%s));\n", quoteJavaOrJSString(ejsonStringOrEmpty(cmd.Sort))))
		} else {
			c.imports["import org.springframework.data.domain.Sort;"] = true
			var orders []string
			for _, el := range cmd.Sort {
				dir := "ASC"
				if isNegativeBson(el.Value) {
					dir = "DESC"
				}
				orders = append(orders, fmt.Sprintf("Sort.Order.%s(%s)", strings.ToLower(dir), quoteJavaOrJSString(el.Key)))
			}
			if len(orders) == 1 && !isNegativeBson(cmd.Sort[0].Value) {
				b.WriteString(fmt.Sprintf("query.with(Sort.by(Sort.Direction.ASC, %s));\n", quoteJavaOrJSString(cmd.Sort[0].Key)))
			} else if len(orders) == 1 && isNegativeBson(cmd.Sort[0].Value) {
				b.WriteString(fmt.Sprintf("query.with(Sort.by(Sort.Direction.DESC, %s));\n", quoteJavaOrJSString(cmd.Sort[0].Key)))
			} else {
				b.WriteString(fmt.Sprintf("query.with(Sort.by(%s));\n", strings.Join(orders, ", ")))
			}
		}
	}
	if cmd.Skip != nil && *cmd.Skip > 0 {
		b.WriteString(fmt.Sprintf("query.skip(%d);\n", *cmd.Skip))
	}
	if cmd.Limit != nil && *cmd.Limit > 0 && cmd.Op != "findOne" {
		b.WriteString(fmt.Sprintf("query.limit(%d);\n", *cmd.Limit))
	}
	if cmd.MaxTimeMS > 0 {
		c.imports["import java.time.Duration;"] = true
		b.WriteString(fmt.Sprintf("query.maxTime(Duration.ofMillis(%d));\n", cmd.MaxTimeMS))
	}
}

func (c *codegenCtx) buildSpringStages(pipeline []bson.D) ([]string, bool) {
	if len(pipeline) == 0 {
		return nil, false
	}
	out := make([]string, 0, len(pipeline))
	for _, st := range pipeline {
		if len(st) != 1 {
			return nil, false
		}
		k := st[0].Key
		v := st[0].Value
		switch k {
		case "$match":
			d, ok := v.(bson.D)
			if !ok {
				return nil, false
			}
			crit, cok := c.buildSpringCriteria(d)
			if !cok {
				return nil, false
			}
			out = append(out, fmt.Sprintf("Aggregation.match(%s)", crit))
		case "$sort":
			c.imports["import org.springframework.data.domain.Sort;"] = true
			d, ok := v.(bson.D)
			if !ok || len(d) == 0 || !isSimpleSortDoc(d) {
				return nil, false
			}
			if len(d) == 1 {
				dir := "ASC"
				if isNegativeBson(d[0].Value) {
					dir = "DESC"
				}
				out = append(out, fmt.Sprintf("Aggregation.sort(Sort.Direction.%s, %s)", dir, quoteJavaOrJSString(d[0].Key)))
			} else {
				var orders []string
				for _, el := range d {
					dir := "asc"
					if isNegativeBson(el.Value) {
						dir = "desc"
					}
					orders = append(orders, fmt.Sprintf("Sort.Order.%s(%s)", dir, quoteJavaOrJSString(el.Key)))
				}
				out = append(out, fmt.Sprintf("Aggregation.sort(Sort.by(%s))", strings.Join(orders, ", ")))
			}
		case "$limit":
			n, ok := asInt64Bson(v)
			if !ok {
				return nil, false
			}
			out = append(out, fmt.Sprintf("Aggregation.limit(%d)", n))
		case "$skip":
			n, ok := asInt64Bson(v)
			if !ok {
				return nil, false
			}
			out = append(out, fmt.Sprintf("Aggregation.skip(%d)", n))
		case "$unwind":
			if s, ok := v.(string); ok {
				out = append(out, fmt.Sprintf("Aggregation.unwind(%q)", strings.TrimPrefix(s, "$")))
			} else {
				return nil, false
			}
		case "$count":
			if s, ok := v.(string); ok {
				out = append(out, fmt.Sprintf("Aggregation.count().as(%q)", s))
			} else {
				return nil, false
			}
		case "$group":
			gDoc, ok := v.(bson.D)
			if !ok {
				return nil, false
			}
			gStr, gok := buildSpringGroupStage(gDoc)
			if !gok {
				return nil, false
			}
			out = append(out, gStr)
		case "$project":
			pDoc, ok := v.(bson.D)
			if !ok {
				return nil, false
			}
			var fields []string
			excludeID := false
			for _, el := range pDoc {
				inc, simple := isSimpleProjectionFlag(el.Value)
				if !simple {
					return nil, false
				}
				if !inc {
					if el.Key == "_id" {
						excludeID = true
						continue
					}
					return nil, false
				}
				fields = append(fields, quoteJavaOrJSString(el.Key))
			}
			if len(fields) == 0 {
				return nil, false
			}
			projStage := fmt.Sprintf("Aggregation.project(%s)", strings.Join(fields, ", "))
			if excludeID {
				projStage += ".andExclude(\"_id\")"
			}
			out = append(out, projStage)
		default:
			return nil, false
		}
	}
	return out, true
}

func buildSpringGroupStage(gDoc bson.D) (string, bool) {
	var idExpr string
	var accs []string
	for _, el := range gDoc {
		if el.Key == "_id" {
			switch val := el.Value.(type) {
			case string:
				idExpr = fmt.Sprintf("%q", strings.TrimPrefix(val, "$"))
			case nil:
				idExpr = ""
			case bson.D:
				var gFields []string
				for _, ge := range val {
					if s, ok := ge.Value.(string); ok && strings.TrimPrefix(s, "$") == ge.Key {
						gFields = append(gFields, fmt.Sprintf("%q", ge.Key))
					} else {
						return "", false
					}
				}
				idExpr = strings.Join(gFields, ", ")
			default:
				return "", false
			}
			continue
		}
		accDoc, ok := el.Value.(bson.D)
		if !ok || len(accDoc) != 1 {
			return "", false
		}
		op := accDoc[0].Key
		arg := accDoc[0].Value
		switch op {
		case "$sum":
			if n, ok := asInt64Bson(arg); ok && n == 1 {
				accs = append(accs, fmt.Sprintf("count().as(%q)", el.Key))
			} else if s, ok := arg.(string); ok && strings.HasPrefix(s, "$") {
				accs = append(accs, fmt.Sprintf("sum(%q).as(%q)", strings.TrimPrefix(s, "$"), el.Key))
			} else {
				return "", false
			}
		case "$avg", "$min", "$max":
			s, ok := arg.(string)
			if !ok || !strings.HasPrefix(s, "$") {
				return "", false
			}
			accs = append(accs, fmt.Sprintf("%s(%q).as(%q)", strings.TrimPrefix(op, "$"), strings.TrimPrefix(s, "$"), el.Key))
		default:
			return "", false
		}
	}
	base := fmt.Sprintf("Aggregation.group(%s)", idExpr)
	if len(accs) > 0 {
		base += "." + strings.Join(accs, ".")
	}
	return base, true
}

func (c *codegenCtx) buildSpringUpdate(upd bson.D) (string, bool) {
	if len(upd) == 0 {
		return "", false
	}
	chain := "new Update()"
	for _, el := range upd {
		sub, ok := el.Value.(bson.D)
		if !ok {
			return "", false
		}
		switch el.Key {
		case "$set":
			for _, f := range sub {
				chain += fmt.Sprintf(".set(%q, %s)", f.Key, c.javaValue(f.Value))
			}
		case "$unset":
			for _, f := range sub {
				chain += fmt.Sprintf(".unset(%q)", f.Key)
			}
		case "$inc":
			for _, f := range sub {
				chain += fmt.Sprintf(".inc(%q, %s)", f.Key, c.javaValue(f.Value))
			}
		case "$push":
			for _, f := range sub {
				chain += fmt.Sprintf(".push(%q, %s)", f.Key, c.javaValue(f.Value))
			}
		default:
			return "", false
		}
	}
	return chain, true
}

// ---------- Java Sync Driver 5.x ----------

func (c *codegenCtx) emitJavaDriver(cmd DocCommand, loc i18n.Locale) string {
	c.imports["import com.mongodb.client.MongoCollection;"] = true
	c.imports["import com.mongodb.client.MongoDatabase;"] = true
	c.imports["import org.bson.Document;"] = true

	var b strings.Builder
	dbVar := "database"
	if cmd.DB != "" && cmd.DB != c.defaultDB {
		b.WriteString(fmt.Sprintf("MongoDatabase targetDb = mongoClient.getDatabase(%s);\n", quoteJavaOrJSString(cmd.DB)))
		dbVar = "targetDb"
	}
	b.WriteString(fmt.Sprintf("MongoCollection<Document> coll = %s.getCollection(%s);\n", dbVar, quoteJavaOrJSString(cmd.Collection)))
	useRaw := c.style == "raw"

	switch cmd.Op {
	case "find", "findOne":
		c.imports["import org.bson.conversions.Bson;"] = true
		c.imports["import java.util.ArrayList;"] = true
		c.imports["import java.util.List;"] = true
		fExpr, ok := c.buildJavaDriverFilter(cmd.Filter)
		if !ok || useRaw {
			if !ok {
				c.fallbackRaw = true
				c.addWarning(i18n.TLocale(loc, "mongoql.codegen_raw_fallback"))
			}
			fExpr = fmt.Sprintf("Document.parse(%s)", quoteJavaOrJSString(ejsonStringOrEmpty(cmd.Filter)))
		} else if len(cmd.Filter) == 0 {
			fExpr = "new Document()"
		}
		b.WriteString(fmt.Sprintf("Bson filter = %s;\n", fExpr))
		if cmd.Op == "findOne" {
			b.WriteString("Document doc = coll.find(filter)")
		} else {
			b.WriteString("List<Document> rows = coll.find(filter)")
		}
		if len(cmd.Projection) > 0 {
			b.WriteString(fmt.Sprintf("\n    .projection(%s)", c.javaDocLiteral(cmd.Projection, 1)))
		}
		if len(cmd.Sort) > 0 {
			if sortExpr, sok := buildJavaDriverSort(cmd.Sort); sok {
				c.imports["import com.mongodb.client.model.Sorts;"] = true
				b.WriteString(fmt.Sprintf("\n    .sort(%s)", sortExpr))
			} else {
				c.fallbackRaw = true
				c.addWarning(i18n.TLocale(loc, "mongoql.codegen_raw_fallback"))
				b.WriteString(fmt.Sprintf("\n    .sort(%s)", c.javaDocLiteral(cmd.Sort, 1)))
			}
		}
		if cmd.Skip != nil && *cmd.Skip > 0 {
			b.WriteString(fmt.Sprintf("\n    .skip(%d)", *cmd.Skip))
		}
		if cmd.Limit != nil && *cmd.Limit > 0 && cmd.Op != "findOne" {
			b.WriteString(fmt.Sprintf("\n    .limit(%d)", *cmd.Limit))
		}
		if cmd.MaxTimeMS > 0 {
			c.imports["import java.util.concurrent.TimeUnit;"] = true
			b.WriteString(fmt.Sprintf("\n    .maxTime(%d, TimeUnit.MILLISECONDS)", cmd.MaxTimeMS))
		}
		if cmd.Op == "findOne" {
			b.WriteString("\n    .first();")
		} else {
			b.WriteString("\n    .into(new ArrayList<>());")
		}
		return b.String()

	case "aggregate":
		c.imports["import org.bson.conversions.Bson;"] = true
		c.imports["import java.util.Arrays;"] = true
		c.imports["import java.util.ArrayList;"] = true
		c.imports["import java.util.List;"] = true
		c.imports["import com.mongodb.client.model.Aggregates;"] = true
		stageExprs := make([]string, 0, len(cmd.Pipeline))
		for _, st := range cmd.Pipeline {
			if !useRaw && len(st) == 1 {
				switch st[0].Key {
				case "$match":
					if d, ok := st[0].Value.(bson.D); ok {
						if fx, fok := c.buildJavaDriverFilter(d); fok {
							stageExprs = append(stageExprs, fmt.Sprintf("Aggregates.match(%s)", fx))
							continue
						}
					}
				case "$sort":
					if d, ok := st[0].Value.(bson.D); ok && len(d) > 0 {
						if sx, sok := buildJavaDriverSort(d); sok {
							c.imports["import com.mongodb.client.model.Sorts;"] = true
							stageExprs = append(stageExprs, fmt.Sprintf("Aggregates.sort(%s)", sx))
							continue
						}
					}
				case "$limit":
					if n, ok := asInt64Bson(st[0].Value); ok {
						stageExprs = append(stageExprs, fmt.Sprintf("Aggregates.limit(%d)", n))
						continue
					}
				case "$skip":
					if n, ok := asInt64Bson(st[0].Value); ok {
						stageExprs = append(stageExprs, fmt.Sprintf("Aggregates.skip(%d)", n))
						continue
					}
				}
			}
			stageExprs = append(stageExprs, c.javaDocLiteral(st, 1))
		}
		b.WriteString("List<Bson> pipeline = Arrays.asList(\n    " + strings.Join(stageExprs, ",\n    ") + "\n);\n")
		b.WriteString("List<Document> rows = coll.aggregate(pipeline).into(new ArrayList<>());")
		return b.String()

	case "countDocuments":
		fExpr, ok := c.buildJavaDriverFilter(cmd.Filter)
		if !ok || useRaw {
			if !ok {
				c.fallbackRaw = true
				c.addWarning(i18n.TLocale(loc, "mongoql.codegen_raw_fallback"))
			}
			fExpr = fmt.Sprintf("Document.parse(%s)", quoteJavaOrJSString(ejsonStringOrEmpty(cmd.Filter)))
		}
		b.WriteString(fmt.Sprintf("long count = coll.countDocuments(%s);", fExpr))
		return b.String()

	case "estimatedDocumentCount":
		b.WriteString("long count = coll.estimatedDocumentCount();")
		return b.String()

	case "distinct":
		c.imports["import java.util.ArrayList;"] = true
		c.imports["import java.util.List;"] = true
		fExpr, ok := c.buildJavaDriverFilter(cmd.Filter)
		if !ok || useRaw {
			if !ok {
				c.fallbackRaw = true
				c.addWarning(i18n.TLocale(loc, "mongoql.codegen_raw_fallback"))
			}
			fExpr = fmt.Sprintf("Document.parse(%s)", quoteJavaOrJSString(ejsonStringOrEmpty(cmd.Filter)))
		}
		b.WriteString(fmt.Sprintf("List<Object> values = coll.distinct(%s, %s, Object.class).into(new ArrayList<>());", quoteJavaOrJSString(cmd.Field), fExpr))
		return b.String()

	case "insertOne":
		b.WriteString(fmt.Sprintf("coll.insertOne(%s);", c.javaDocLiteral(cmd.Document, 0)))
		return b.String()

	case "insertMany":
		c.imports["import java.util.Arrays;"] = true
		docs := make([]string, 0, len(cmd.Documents))
		for _, d := range cmd.Documents {
			docs = append(docs, c.javaDocLiteral(d, 1))
		}
		b.WriteString(fmt.Sprintf("coll.insertMany(Arrays.asList(\n    %s\n));", strings.Join(docs, ",\n    ")))
		return b.String()

	case "updateOne", "updateMany":
		c.imports["import com.mongodb.client.model.Filters;"] = true
		fExpr, ok := c.buildJavaDriverFilter(cmd.Filter)
		if !ok || useRaw {
			if !ok {
				c.fallbackRaw = true
				c.addWarning(i18n.TLocale(loc, "mongoql.codegen_raw_fallback"))
			}
			fExpr = fmt.Sprintf("Document.parse(%s)", quoteJavaOrJSString(ejsonStringOrEmpty(cmd.Filter)))
		}
		if len(cmd.UpdatePipeline) > 0 {
			c.imports["import java.util.Arrays;"] = true
			stages := make([]string, 0, len(cmd.UpdatePipeline))
			for _, st := range cmd.UpdatePipeline {
				stages = append(stages, c.javaDocLiteral(st, 2))
			}
			b.WriteString(fmt.Sprintf("coll.%s(\n    %s,\n    Arrays.asList(\n        %s\n    )\n);", cmd.Op, fExpr, strings.Join(stages, ",\n        ")))
			return b.String()
		}
		b.WriteString(fmt.Sprintf("coll.%s(\n    %s,\n    %s\n);", cmd.Op, fExpr, c.javaDocLiteral(cmd.Update, 1)))
		return b.String()

	case "replaceOne":
		fExpr, ok := c.buildJavaDriverFilter(cmd.Filter)
		if !ok || useRaw {
			if !ok {
				c.fallbackRaw = true
				c.addWarning(i18n.TLocale(loc, "mongoql.codegen_raw_fallback"))
			}
			fExpr = fmt.Sprintf("Document.parse(%s)", quoteJavaOrJSString(ejsonStringOrEmpty(cmd.Filter)))
		}
		b.WriteString(fmt.Sprintf("coll.replaceOne(\n    %s,\n    %s\n);", fExpr, c.javaDocLiteral(cmd.Document, 1)))
		return b.String()

	case "deleteOne", "deleteMany":
		fExpr, ok := c.buildJavaDriverFilter(cmd.Filter)
		if !ok || useRaw {
			if !ok {
				c.fallbackRaw = true
				c.addWarning(i18n.TLocale(loc, "mongoql.codegen_raw_fallback"))
			}
			fExpr = fmt.Sprintf("Document.parse(%s)", quoteJavaOrJSString(ejsonStringOrEmpty(cmd.Filter)))
		}
		b.WriteString(fmt.Sprintf("coll.%s(%s);", cmd.Op, fExpr))
		return b.String()

	case "createIndex":
		if len(cmd.IndexOptions) > 0 {
			c.imports["import com.mongodb.client.model.IndexOptions;"] = true
			b.WriteString(fmt.Sprintf("String idxName = coll.createIndex(%s, new IndexOptions()); // options: %s",
				c.javaDocLiteral(cmd.IndexKeys, 0), ejsonStringOrEmpty(cmd.IndexOptions)))
		} else {
			b.WriteString(fmt.Sprintf("String idxName = coll.createIndex(%s);", c.javaDocLiteral(cmd.IndexKeys, 0)))
		}
		return b.String()

	case "getIndexes":
		c.imports["import java.util.ArrayList;"] = true
		c.imports["import java.util.List;"] = true
		b.WriteString("List<Document> indexes = coll.listIndexes().into(new ArrayList<>());")
		return b.String()

	case "drop":
		b.WriteString("coll.drop();")
		return b.String()

	default:
		if len(cmd.Command) == 0 {
			c.unsupportedOp = cmd.Op
			return ""
		}
		c.fallbackRaw = true
		c.addWarning(i18n.TLocale(loc, "mongoql.codegen_raw_fallback"))
		return fmt.Sprintf("Document res = %s.runCommand(Document.parse(%s));", dbVar, quoteJavaOrJSString(ejsonStringOrEmpty(cmd.Command)))
	}
}

func (c *codegenCtx) buildJavaDriverFilter(filter bson.D) (string, bool) {
	if len(filter) == 0 {
		return "new Document()", true
	}
	c.imports["import com.mongodb.client.model.Filters;"] = true
	var parts []string
	for _, el := range filter {
		if el.Key == "$and" || el.Key == "$or" || el.Key == "$nor" {
			arr, ok := el.Value.(bson.A)
			if !ok {
				return "", false
			}
			var subs []string
			for _, item := range arr {
				d, ok := item.(bson.D)
				if !ok {
					return "", false
				}
				fx, fok := c.buildJavaDriverFilter(d)
				if !fok {
					return "", false
				}
				subs = append(subs, fx)
			}
			parts = append(parts, fmt.Sprintf("Filters.%s(%s)", strings.TrimPrefix(el.Key, "$"), strings.Join(subs, ", ")))
			continue
		}
		if strings.HasPrefix(el.Key, "$") {
			return "", false
		}
		if subDoc, ok := el.Value.(bson.D); ok && hasDollarKeys(subDoc) {
			for _, opEl := range subDoc {
				switch opEl.Key {
				case "$eq", "$ne", "$gt", "$gte", "$lt", "$lte":
					parts = append(parts, fmt.Sprintf("Filters.%s(%s, %s)", strings.TrimPrefix(opEl.Key, "$"), quoteJavaOrJSString(el.Key), c.javaValue(opEl.Value)))
				case "$in", "$nin", "$all":
					arr, aok := opEl.Value.(bson.A)
					if !aok {
						return "", false
					}
					parts = append(parts, fmt.Sprintf("Filters.%s(%s, %s)", strings.TrimPrefix(opEl.Key, "$"), quoteJavaOrJSString(el.Key), strings.Join(c.javaArrayElems(arr), ", ")))
				case "$exists":
					bVal, ok := bsonTruthy(opEl.Value)
					if !ok {
						return "", false
					}
					parts = append(parts, fmt.Sprintf("Filters.exists(%s, %t)", quoteJavaOrJSString(el.Key), bVal))
				case "$regex":
					if rx, ok := opEl.Value.(bson.Regex); ok {
						parts = append(parts, fmt.Sprintf("Filters.regex(%s, %s, %s)", quoteJavaOrJSString(el.Key), quoteJavaOrJSString(rx.Pattern), quoteJavaOrJSString(rx.Options)))
					} else {
						parts = append(parts, fmt.Sprintf("Filters.regex(%s, %s)", quoteJavaOrJSString(el.Key), c.javaValue(opEl.Value)))
					}
				default:
					return "", false
				}
			}
			continue
		}
		parts = append(parts, fmt.Sprintf("Filters.eq(%s, %s)", quoteJavaOrJSString(el.Key), c.javaValue(el.Value)))
	}
	if len(parts) == 1 {
		return parts[0], true
	}
	return fmt.Sprintf("Filters.and(\n    %s\n)", strings.Join(parts, ",\n    ")), true
}

func buildJavaDriverSort(sortDoc bson.D) (string, bool) {
	var parts []string
	for _, el := range sortDoc {
		if asc, simple := isSimpleSortDir(el.Value); simple {
			if asc {
				parts = append(parts, fmt.Sprintf("Sorts.ascending(%s)", quoteJavaOrJSString(el.Key)))
			} else {
				parts = append(parts, fmt.Sprintf("Sorts.descending(%s)", quoteJavaOrJSString(el.Key)))
			}
			continue
		}
		if d, ok := el.Value.(bson.D); ok && len(d) == 1 && d[0].Key == "$meta" && d[0].Value == "textScore" {
			parts = append(parts, fmt.Sprintf("Sorts.metaTextScore(%s)", quoteJavaOrJSString(el.Key)))
			continue
		}
		return "", false
	}
	if len(parts) == 1 {
		return parts[0], true
	}
	return fmt.Sprintf("Sorts.orderBy(%s)", strings.Join(parts, ", ")), true
}

func (c *codegenCtx) javaDocLiteral(d bson.D, indent int) string {
	if len(d) == 0 {
		return "new Document()"
	}
	pad := strings.Repeat("    ", indent+1)
	var b strings.Builder
	for i, el := range d {
		if i == 0 {
			b.WriteString(fmt.Sprintf("new Document(%s, %s)", quoteJavaOrJSString(el.Key), c.javaValue(el.Value)))
		} else {
			b.WriteString(fmt.Sprintf("\n%s.append(%s, %s)", pad, quoteJavaOrJSString(el.Key), c.javaValue(el.Value)))
		}
	}
	return b.String()
}

func (c *codegenCtx) javaArrayElems(arr bson.A) []string {
	out := make([]string, 0, len(arr))
	for _, v := range arr {
		out = append(out, c.javaValue(v))
	}
	return out
}

func (c *codegenCtx) javaValue(val any) string {
	switch v := val.(type) {
	case nil:
		return "null"
	case bool:
		return strconv.FormatBool(v)
	case string:
		return quoteJavaOrJSString(v)
	case int32:
		return strconv.FormatInt(int64(v), 10)
	case int64:
		c.mappings["NumberLong → long (L)"] = true
		return fmt.Sprintf("%dL", v)
	case float64:
		return formatJavaFloat(v)
	case bson.ObjectID:
		c.imports["import org.bson.types.ObjectId;"] = true
		c.mappings["ObjectId → ObjectId"] = true
		return fmt.Sprintf("new ObjectId(%q)", v.Hex())
	case bson.DateTime:
		c.imports["import java.time.Instant;"] = true
		if c.lang == "java-spring" {
			c.mappings["ISODate → Instant"] = true
			return fmt.Sprintf("Instant.parse(%q)", v.Time().UTC().Format(time.RFC3339Nano))
		}
		c.imports["import java.util.Date;"] = true
		c.mappings["ISODate → Date.from(Instant)"] = true
		return fmt.Sprintf("Date.from(Instant.parse(%q))", v.Time().UTC().Format(time.RFC3339Nano))
	case bson.Decimal128:
		c.imports["import org.bson.types.Decimal128;"] = true
		c.mappings["NumberDecimal → Decimal128"] = true
		return fmt.Sprintf("Decimal128.parse(%q)", v.String())
	case bson.Regex:
		c.imports["import org.bson.BsonRegularExpression;"] = true
		c.mappings["Regex → BsonRegularExpression"] = true
		return fmt.Sprintf("new BsonRegularExpression(%s, %s)", quoteJavaOrJSString(v.Pattern), quoteJavaOrJSString(v.Options))
	case bson.Timestamp:
		c.imports["import org.bson.BsonTimestamp;"] = true
		return fmt.Sprintf("new BsonTimestamp(%d, %d)", v.T, v.I)
	case bson.Binary:
		if v.Subtype == 0x04 && len(v.Data) == 16 {
			c.imports["import java.util.UUID;"] = true
			return fmt.Sprintf("UUID.fromString(%q)", formatCodegenUUIDBytes(v.Data))
		}
		c.imports["import org.bson.types.Binary;"] = true
		c.imports["import java.util.Base64;"] = true
		return fmt.Sprintf("new Binary((byte)%d, Base64.getDecoder().decode(%q))", v.Subtype, encodeBase64(v.Data))
	case bson.MinKey:
		c.imports["import org.bson.types.MinKey;"] = true
		return "new MinKey()"
	case bson.MaxKey:
		c.imports["import org.bson.types.MaxKey;"] = true
		return "new MaxKey()"
	case bson.Undefined:
		c.imports["import org.bson.BsonUndefined;"] = true
		return "new BsonUndefined()"
	case bson.JavaScript:
		c.imports["import org.bson.types.Code;"] = true
		return fmt.Sprintf("new Code(%s)", quoteJavaOrJSString(string(v)))
	case bson.Symbol:
		c.imports["import org.bson.types.Symbol;"] = true
		return fmt.Sprintf("new Symbol(%s)", quoteJavaOrJSString(string(v)))
	case bson.DBPointer:
		c.imports["import org.bson.BsonDbPointer;"] = true
		c.imports["import org.bson.types.ObjectId;"] = true
		return fmt.Sprintf("new BsonDbPointer(%s, new ObjectId(%q))", quoteJavaOrJSString(v.DB), v.Pointer.Hex())
	case bson.D:
		return c.javaDocLiteral(v, 1)
	case bson.A:
		c.imports["import java.util.Arrays;"] = true
		return fmt.Sprintf("Arrays.asList(%s)", strings.Join(c.javaArrayElems(v), ", "))
	default:
		return quoteJavaOrJSString(fmt.Sprintf("%v", v))
	}
}

// ---------- Go (mongo-driver/v2) ----------

func (c *codegenCtx) emitGo(cmd DocCommand, loc i18n.Locale) string {
	body := c.emitGoBody(cmd, loc)
	var pre strings.Builder
	if c.goNeedMustOID {
		pre.WriteString("mustObjectID := func(hex string) bson.ObjectID {\n    id, _ := bson.ObjectIDFromHex(hex)\n    return id\n}\n")
	}
	if c.goNeedMustDec {
		pre.WriteString("mustDecimal128 := func(s string) bson.Decimal128 {\n    d, _ := bson.ParseDecimal128(s)\n    return d\n}\n")
	}
	return pre.String() + body
}

func (c *codegenCtx) emitGoBody(cmd DocCommand, loc i18n.Locale) string {
	c.imports[`"context"`] = true
	c.imports[`"go.mongodb.org/mongo-driver/v2/bson"`] = true
	useRaw := c.style == "raw"

	var b strings.Builder
	dbVar := "db"
	if cmd.DB != "" && cmd.DB != c.defaultDB {
		b.WriteString(fmt.Sprintf("targetDB := db.Client().Database(%q)\n", cmd.DB))
		dbVar = "targetDB"
	}
	b.WriteString(fmt.Sprintf("coll := %s.Collection(%q)\n", dbVar, cmd.Collection))

	if useRaw {
		c.fallbackRaw = true
		switch cmd.Op {
		case "find", "findOne":
			b.WriteString(fmt.Sprintf("var filter bson.D\n_ = bson.UnmarshalExtJSON([]byte(%q), false, &filter)\n", ejsonStringOrEmpty(cmd.Filter)))
			hasOpts := len(cmd.Projection) > 0 || len(cmd.Sort) > 0 || (cmd.Skip != nil && *cmd.Skip > 0) || (cmd.Limit != nil && *cmd.Limit > 0 && cmd.Op != "findOne") || cmd.MaxTimeMS > 0
			if len(cmd.Projection) > 0 {
				b.WriteString(fmt.Sprintf("var projection bson.D\n_ = bson.UnmarshalExtJSON([]byte(%q), false, &projection)\n", ejsonStringOrEmpty(cmd.Projection)))
			}
			if len(cmd.Sort) > 0 {
				b.WriteString(fmt.Sprintf("var sortDoc bson.D\n_ = bson.UnmarshalExtJSON([]byte(%q), false, &sortDoc)\n", ejsonStringOrEmpty(cmd.Sort)))
			}
			if cmd.Op == "findOne" {
				if hasOpts {
					c.imports[`"go.mongodb.org/mongo-driver/v2/mongo/options"`] = true
					b.WriteString("opts := options.FindOne()")
					if len(cmd.Projection) > 0 {
						b.WriteString(".\n    SetProjection(projection)")
					}
					if len(cmd.Sort) > 0 {
						b.WriteString(".\n    SetSort(sortDoc)")
					}
					if cmd.Skip != nil && *cmd.Skip > 0 {
						b.WriteString(fmt.Sprintf(".\n    SetSkip(%d)", *cmd.Skip))
					}
					b.WriteString("\nvar doc bson.M\nerr := coll.FindOne(ctx, filter, opts).Decode(&doc)")
					return b.String()
				}
				b.WriteString("var doc bson.M\nerr := coll.FindOne(ctx, filter).Decode(&doc)")
				return b.String()
			}
			if hasOpts {
				c.imports[`"go.mongodb.org/mongo-driver/v2/mongo/options"`] = true
				b.WriteString("opts := options.Find()")
				if len(cmd.Projection) > 0 {
					b.WriteString(".\n    SetProjection(projection)")
				}
				if len(cmd.Sort) > 0 {
					b.WriteString(".\n    SetSort(sortDoc)")
				}
				if cmd.Skip != nil && *cmd.Skip > 0 {
					b.WriteString(fmt.Sprintf(".\n    SetSkip(%d)", *cmd.Skip))
				}
				if cmd.Limit != nil && *cmd.Limit > 0 {
					b.WriteString(fmt.Sprintf(".\n    SetLimit(%d)", *cmd.Limit))
				}
				if cmd.MaxTimeMS > 0 {
					c.imports[`"time"`] = true
					b.WriteString(fmt.Sprintf(".\n    SetMaxTime(%d * time.Millisecond)", cmd.MaxTimeMS))
				}
				b.WriteString("\ncur, err := coll.Find(ctx, filter, opts)\nif err != nil {\n    return err\n}\nvar rows []bson.M\nerr = cur.All(ctx, &rows)")
				return b.String()
			}
			b.WriteString("cur, err := coll.Find(ctx, filter)\nif err != nil {\n    return err\n}\nvar rows []bson.M\nerr = cur.All(ctx, &rows)")
			return b.String()
		}
	}

	switch cmd.Op {
	case "find", "findOne":
		b.WriteString(fmt.Sprintf("filter := %s\n", c.goBsonD(cmd.Filter, 0)))
		needOpts := len(cmd.Projection) > 0 || len(cmd.Sort) > 0 || (cmd.Limit != nil && *cmd.Limit > 0) || (cmd.Skip != nil && *cmd.Skip > 0) || cmd.MaxTimeMS > 0
		if cmd.Op == "findOne" {
			needFindOneOpts := len(cmd.Projection) > 0 || len(cmd.Sort) > 0 || (cmd.Skip != nil && *cmd.Skip > 0)
			if needFindOneOpts {
				c.imports[`"go.mongodb.org/mongo-driver/v2/mongo/options"`] = true
				b.WriteString("opts := options.FindOne()")
				if len(cmd.Projection) > 0 {
					b.WriteString(fmt.Sprintf(".\n    SetProjection(%s)", c.goBsonDInline(cmd.Projection)))
				}
				if len(cmd.Sort) > 0 {
					b.WriteString(fmt.Sprintf(".\n    SetSort(%s)", c.goBsonDInline(cmd.Sort)))
				}
				if cmd.Skip != nil && *cmd.Skip > 0 {
					b.WriteString(fmt.Sprintf(".\n    SetSkip(%d)", *cmd.Skip))
				}
				b.WriteString("\nvar doc bson.M\nerr := coll.FindOne(ctx, filter, opts).Decode(&doc)")
				return b.String()
			}
			b.WriteString("var doc bson.M\nerr := coll.FindOne(ctx, filter).Decode(&doc)")
			return b.String()
		}
		if needOpts {
			c.imports[`"go.mongodb.org/mongo-driver/v2/mongo/options"`] = true
			b.WriteString("opts := options.Find()")
			if len(cmd.Projection) > 0 {
				b.WriteString(fmt.Sprintf(".\n    SetProjection(%s)", c.goBsonDInline(cmd.Projection)))
			}
			if len(cmd.Sort) > 0 {
				b.WriteString(fmt.Sprintf(".\n    SetSort(%s)", c.goBsonDInline(cmd.Sort)))
			}
			if cmd.Skip != nil && *cmd.Skip > 0 {
				b.WriteString(fmt.Sprintf(".\n    SetSkip(%d)", *cmd.Skip))
			}
			if cmd.Limit != nil && *cmd.Limit > 0 {
				b.WriteString(fmt.Sprintf(".\n    SetLimit(%d)", *cmd.Limit))
			}
			if cmd.MaxTimeMS > 0 {
				c.imports[`"time"`] = true
				b.WriteString(fmt.Sprintf(".\n    SetMaxTime(%d * time.Millisecond)", cmd.MaxTimeMS))
			}
			b.WriteString("\n")
			b.WriteString("cur, err := coll.Find(ctx, filter, opts)\nif err != nil {\n    return err\n}\nvar rows []bson.M\nerr = cur.All(ctx, &rows)")
			return b.String()
		}
		b.WriteString("cur, err := coll.Find(ctx, filter)\nif err != nil {\n    return err\n}\nvar rows []bson.M\nerr = cur.All(ctx, &rows)")
		return b.String()

	case "aggregate":
		c.imports[`"go.mongodb.org/mongo-driver/v2/mongo"`] = true
		b.WriteString("pipeline := mongo.Pipeline{\n")
		for _, st := range cmd.Pipeline {
			b.WriteString(fmt.Sprintf("    %s,\n", c.goBsonD(st, 1)))
		}
		b.WriteString("}\n")
		b.WriteString("cur, err := coll.Aggregate(ctx, pipeline)\nif err != nil {\n    return err\n}\nvar rows []bson.M\nerr = cur.All(ctx, &rows)")
		return b.String()

	case "countDocuments":
		b.WriteString(fmt.Sprintf("filter := %s\ncount, err := coll.CountDocuments(ctx, filter)", c.goBsonD(cmd.Filter, 0)))
		return b.String()

	case "estimatedDocumentCount":
		b.WriteString("count, err := coll.EstimatedDocumentCount(ctx)")
		return b.String()

	case "distinct":
		b.WriteString(fmt.Sprintf("filter := %s\nvar values []any\nerr := coll.Distinct(ctx, %q, filter).Decode(&values)", c.goBsonD(cmd.Filter, 0), cmd.Field))
		return b.String()

	case "insertOne":
		b.WriteString(fmt.Sprintf("doc := %s\nres, err := coll.InsertOne(ctx, doc)", c.goBsonD(cmd.Document, 0)))
		return b.String()

	case "insertMany":
		docs := make([]string, 0, len(cmd.Documents))
		for _, d := range cmd.Documents {
			docs = append(docs, c.goBsonD(d, 1))
		}
		b.WriteString(fmt.Sprintf("docs := []any{\n    %s,\n}\nres, err := coll.InsertMany(ctx, docs)", strings.Join(docs, ",\n    ")))
		return b.String()

	case "updateOne", "updateMany":
		fn := "UpdateOne"
		if cmd.Op == "updateMany" {
			fn = "UpdateMany"
		}
		if len(cmd.UpdatePipeline) > 0 {
			c.imports[`"go.mongodb.org/mongo-driver/v2/mongo"`] = true
			b.WriteString(fmt.Sprintf("filter := %s\nupdate := mongo.Pipeline{\n", c.goBsonD(cmd.Filter, 0)))
			for _, st := range cmd.UpdatePipeline {
				b.WriteString(fmt.Sprintf("    %s,\n", c.goBsonD(st, 1)))
			}
			b.WriteString(fmt.Sprintf("}\nres, err := coll.%s(ctx, filter, update)", fn))
			return b.String()
		}
		b.WriteString(fmt.Sprintf("filter := %s\nupdate := %s\nres, err := coll.%s(ctx, filter, update)",
			c.goBsonD(cmd.Filter, 0), c.goBsonD(cmd.Update, 0), fn))
		return b.String()

	case "replaceOne":
		b.WriteString(fmt.Sprintf("filter := %s\ndoc := %s\nres, err := coll.ReplaceOne(ctx, filter, doc)",
			c.goBsonD(cmd.Filter, 0), c.goBsonD(cmd.Document, 0)))
		return b.String()

	case "deleteOne", "deleteMany":
		fn := "DeleteOne"
		if cmd.Op == "deleteMany" {
			fn = "DeleteMany"
		}
		b.WriteString(fmt.Sprintf("filter := %s\nres, err := coll.%s(ctx, filter)", c.goBsonD(cmd.Filter, 0), fn))
		return b.String()

	case "createIndex":
		c.imports[`"go.mongodb.org/mongo-driver/v2/mongo"`] = true
		b.WriteString(fmt.Sprintf("idxModel := mongo.IndexModel{Keys: %s}\nidxName, err := coll.Indexes().CreateOne(ctx, idxModel)", c.goBsonD(cmd.IndexKeys, 0)))
		return b.String()

	case "getIndexes":
		b.WriteString("cur, err := coll.Indexes().List(ctx)\nif err != nil {\n    return err\n}\nvar indexes []bson.M\nerr = cur.All(ctx, &indexes)")
		return b.String()

	case "drop":
		b.WriteString("err := coll.Drop(ctx)")
		return b.String()

	default:
		if len(cmd.Command) == 0 {
			c.unsupportedOp = cmd.Op
			return ""
		}
		c.fallbackRaw = true
		c.addWarning(i18n.TLocale(loc, "mongoql.codegen_raw_fallback"))
		return fmt.Sprintf("var cmd bson.D\n_ = bson.UnmarshalExtJSON([]byte(%q), false, &cmd)\nvar res bson.M\nerr := %s.RunCommand(ctx, cmd).Decode(&res)", ejsonStringOrEmpty(cmd.Command), dbVar)
	}
}

func (c *codegenCtx) goBsonD(d bson.D, indent int) string {
	if len(d) == 0 {
		return "bson.D{}"
	}
	if len(d) <= 2 && !hasNestedBson(d) {
		return c.goBsonDInline(d)
	}
	pad := strings.Repeat("    ", indent+1)
	closePad := strings.Repeat("    ", indent)
	var b strings.Builder
	b.WriteString("bson.D{\n")
	for _, el := range d {
		b.WriteString(fmt.Sprintf("%s{Key: %q, Value: %s},\n", pad, el.Key, c.goValue(el.Value, indent+1)))
	}
	b.WriteString(closePad + "}")
	return b.String()
}

func (c *codegenCtx) goBsonDInline(d bson.D) string {
	if len(d) == 0 {
		return "bson.D{}"
	}
	var parts []string
	for _, el := range d {
		parts = append(parts, fmt.Sprintf("{Key: %q, Value: %s}", el.Key, c.goValue(el.Value, 1)))
	}
	return "bson.D{" + strings.Join(parts, ", ") + "}"
}

func (c *codegenCtx) goValue(val any, indent int) string {
	switch v := val.(type) {
	case nil:
		return "nil"
	case bool:
		return strconv.FormatBool(v)
	case string:
		return fmt.Sprintf("%q", v)
	case int32:
		return fmt.Sprintf("int32(%d)", v)
	case int64:
		c.mappings["NumberLong → int64"] = true
		return fmt.Sprintf("int64(%d)", v)
	case float64:
		return c.formatGoFloat(v)
	case bson.ObjectID:
		c.goNeedMustOID = true
		c.mappings["ObjectId → bson.ObjectIDFromHex"] = true
		return fmt.Sprintf("mustObjectID(%q)", v.Hex())
	case bson.DateTime:
		c.imports[`"time"`] = true
		c.mappings["ISODate → bson.NewDateTimeFromTime"] = true
		return fmt.Sprintf("bson.NewDateTimeFromTime(time.UnixMilli(%d).UTC())", int64(v))
	case bson.Decimal128:
		c.goNeedMustDec = true
		c.mappings["NumberDecimal → bson.ParseDecimal128"] = true
		return fmt.Sprintf("mustDecimal128(%q)", v.String())
	case bson.Regex:
		c.mappings["Regex → bson.Regex"] = true
		return fmt.Sprintf("bson.Regex{Pattern: %q, Options: %q}", v.Pattern, v.Options)
	case bson.Timestamp:
		return fmt.Sprintf("bson.Timestamp{T: %d, I: %d}", v.T, v.I)
	case bson.Binary:
		return fmt.Sprintf("bson.Binary{Subtype: 0x%02x, Data: []byte(%q)}", v.Subtype, string(v.Data))
	case bson.MinKey:
		return "bson.MinKey{}"
	case bson.MaxKey:
		return "bson.MaxKey{}"
	case bson.Undefined:
		return "bson.Undefined{}"
	case bson.JavaScript:
		return fmt.Sprintf("bson.JavaScript(%q)", string(v))
	case bson.Symbol:
		return fmt.Sprintf("bson.Symbol(%q)", string(v))
	case bson.DBPointer:
		c.goNeedMustOID = true
		return fmt.Sprintf("bson.DBPointer{DB: %q, Pointer: mustObjectID(%q)}", v.DB, v.Pointer.Hex())
	case bson.D:
		return c.goBsonD(v, indent)
	case bson.A:
		parts := make([]string, 0, len(v))
		for _, item := range v {
			parts = append(parts, c.goValue(item, indent))
		}
		return "bson.A{" + strings.Join(parts, ", ") + "}"
	default:
		return fmt.Sprintf("%q", fmt.Sprintf("%v", v))
	}
}

// ---------- Node.js (mongodb 6.x) ----------

func (c *codegenCtx) emitNodeJS(cmd DocCommand, loc i18n.Locale) string {
	c.imports["const { ObjectId, Decimal128, Long, Int32, Double } = require('mongodb');"] = true
	if c.style == "raw" {
		c.fallbackRaw = true
		c.imports["const { EJSON } = require('bson');"] = true
	}
	var b strings.Builder
	dbVar := "db"
	if cmd.DB != "" && cmd.DB != c.defaultDB {
		b.WriteString(fmt.Sprintf("const targetDb = client.db(%s);\n", quoteJavaOrJSString(cmd.DB)))
		dbVar = "targetDb"
	}
	b.WriteString(fmt.Sprintf("const coll = %s.collection(%s);\n", dbVar, quoteJavaOrJSString(cmd.Collection)))

	switch cmd.Op {
	case "find", "findOne":
		fStr := c.jsDoc(cmd.Filter, 0)
		if c.style == "raw" {
			fStr = fmt.Sprintf("EJSON.parse(%s)", quoteJavaOrJSString(ejsonStringOrEmpty(cmd.Filter)))
		}
		if cmd.Op == "findOne" {
			b.WriteString(fmt.Sprintf("const doc = await coll.findOne(%s", fStr))
			if len(cmd.Projection) > 0 {
				b.WriteString(fmt.Sprintf(", { projection: %s }", c.jsDocInline(cmd.Projection)))
			}
			b.WriteString(");")
			return b.String()
		}
		b.WriteString(fmt.Sprintf("const rows = await coll\n  .find(%s)", fStr))
		if len(cmd.Projection) > 0 {
			b.WriteString(fmt.Sprintf("\n  .project(%s)", c.jsDocInline(cmd.Projection)))
		}
		if len(cmd.Sort) > 0 {
			b.WriteString(fmt.Sprintf("\n  .sort(%s)", c.jsDocInline(cmd.Sort)))
		}
		if cmd.Skip != nil && *cmd.Skip > 0 {
			b.WriteString(fmt.Sprintf("\n  .skip(%d)", *cmd.Skip))
		}
		if cmd.Limit != nil && *cmd.Limit > 0 {
			b.WriteString(fmt.Sprintf("\n  .limit(%d)", *cmd.Limit))
		}
		if cmd.MaxTimeMS > 0 {
			b.WriteString(fmt.Sprintf("\n  .maxTimeMS(%d)", cmd.MaxTimeMS))
		}
		b.WriteString("\n  .toArray();")
		return b.String()

	case "aggregate":
		b.WriteString("const rows = await coll.aggregate([\n")
		for i, st := range cmd.Pipeline {
			comma := ","
			if i == len(cmd.Pipeline)-1 {
				comma = ""
			}
			b.WriteString(fmt.Sprintf("  %s%s\n", c.jsDoc(st, 1), comma))
		}
		b.WriteString("]).toArray();")
		return b.String()

	case "countDocuments":
		b.WriteString(fmt.Sprintf("const count = await coll.countDocuments(%s);", c.jsDoc(cmd.Filter, 0)))
		return b.String()

	case "estimatedDocumentCount":
		b.WriteString("const count = await coll.estimatedDocumentCount();")
		return b.String()

	case "distinct":
		b.WriteString(fmt.Sprintf("const values = await coll.distinct(%s, %s);", quoteJavaOrJSString(cmd.Field), c.jsDoc(cmd.Filter, 0)))
		return b.String()

	case "insertOne":
		b.WriteString(fmt.Sprintf("const res = await coll.insertOne(%s);", c.jsDoc(cmd.Document, 0)))
		return b.String()

	case "insertMany":
		docs := make([]string, 0, len(cmd.Documents))
		for _, d := range cmd.Documents {
			docs = append(docs, c.jsDoc(d, 1))
		}
		b.WriteString(fmt.Sprintf("const res = await coll.insertMany([\n  %s\n]);", strings.Join(docs, ",\n  ")))
		return b.String()

	case "updateOne", "updateMany":
		if len(cmd.UpdatePipeline) > 0 {
			stages := make([]string, 0, len(cmd.UpdatePipeline))
			for _, st := range cmd.UpdatePipeline {
				stages = append(stages, c.jsDoc(st, 2))
			}
			b.WriteString(fmt.Sprintf("const res = await coll.%s(\n  %s,\n  [\n    %s\n  ]\n);", cmd.Op, c.jsDoc(cmd.Filter, 1), strings.Join(stages, ",\n    ")))
			return b.String()
		}
		b.WriteString(fmt.Sprintf("const res = await coll.%s(\n  %s,\n  %s\n);", cmd.Op, c.jsDoc(cmd.Filter, 1), c.jsDoc(cmd.Update, 1)))
		return b.String()

	case "replaceOne":
		b.WriteString(fmt.Sprintf("const res = await coll.replaceOne(\n  %s,\n  %s\n);", c.jsDoc(cmd.Filter, 1), c.jsDoc(cmd.Document, 1)))
		return b.String()

	case "deleteOne", "deleteMany":
		b.WriteString(fmt.Sprintf("const res = await coll.%s(%s);", cmd.Op, c.jsDoc(cmd.Filter, 0)))
		return b.String()

	case "createIndex":
		if len(cmd.IndexOptions) > 0 {
			b.WriteString(fmt.Sprintf("const idxName = await coll.createIndex(%s, %s);", c.jsDoc(cmd.IndexKeys, 0), c.jsDoc(cmd.IndexOptions, 0)))
		} else {
			b.WriteString(fmt.Sprintf("const idxName = await coll.createIndex(%s);", c.jsDoc(cmd.IndexKeys, 0)))
		}
		return b.String()

	case "getIndexes":
		b.WriteString("const indexes = await coll.listIndexes().toArray();")
		return b.String()

	case "drop":
		b.WriteString("const dropped = await coll.drop();")
		return b.String()

	default:
		if len(cmd.Command) == 0 {
			c.unsupportedOp = cmd.Op
			return ""
		}
		c.fallbackRaw = true
		c.addWarning(i18n.TLocale(loc, "mongoql.codegen_raw_fallback"))
		c.imports["const { EJSON } = require('bson');"] = true
		return fmt.Sprintf("const res = await %s.command(EJSON.parse(%s));", dbVar, quoteJavaOrJSString(ejsonStringOrEmpty(cmd.Command)))
	}
}

func (c *codegenCtx) jsDoc(d bson.D, indent int) string {
	if len(d) == 0 {
		return "{}"
	}
	if len(d) <= 2 && !hasNestedBson(d) {
		return c.jsDocInline(d)
	}
	pad := strings.Repeat("  ", indent+1)
	closePad := strings.Repeat("  ", indent)
	var parts []string
	for _, el := range d {
		parts = append(parts, fmt.Sprintf("%s%s: %s", pad, quoteMongoShellKey(el.Key), c.jsValue(el.Value, indent+1)))
	}
	return "{\n" + strings.Join(parts, ",\n") + "\n" + closePad + "}"
}

func (c *codegenCtx) jsDocInline(d bson.D) string {
	if len(d) == 0 {
		return "{}"
	}
	var parts []string
	for _, el := range d {
		parts = append(parts, fmt.Sprintf("%s: %s", quoteMongoShellKey(el.Key), c.jsValue(el.Value, 1)))
	}
	return "{ " + strings.Join(parts, ", ") + " }"
}

func (c *codegenCtx) jsValue(val any, indent int) string {
	switch v := val.(type) {
	case nil:
		return "null"
	case bool:
		return strconv.FormatBool(v)
	case string:
		return quoteJavaOrJSString(v)
	case int32:
		return strconv.FormatInt(int64(v), 10)
	case int64:
		c.mappings["NumberLong → Long.fromString"] = true
		return fmt.Sprintf("Long.fromString(%q)", strconv.FormatInt(v, 10))
	case float64:
		return formatJSFloat(v)
	case bson.ObjectID:
		c.mappings["ObjectId → new ObjectId(...)"] = true
		return fmt.Sprintf("new ObjectId(%q)", v.Hex())
	case bson.DateTime:
		c.mappings["ISODate → new Date(...)"] = true
		return fmt.Sprintf("new Date(%q)", v.Time().UTC().Format(time.RFC3339Nano))
	case bson.Decimal128:
		c.mappings["NumberDecimal → Decimal128.fromString"] = true
		return fmt.Sprintf("Decimal128.fromString(%q)", v.String())
	case bson.Regex:
		c.mappings["Regex → RegExp"] = true
		return fmt.Sprintf("new RegExp(%s, %s)", quoteJavaOrJSString(v.Pattern), quoteJavaOrJSString(v.Options))
	case bson.Timestamp:
		c.imports["const { Timestamp } = require('bson');"] = true
		return fmt.Sprintf("new Timestamp({ t: %d, i: %d })", v.T, v.I)
	case bson.Binary:
		if v.Subtype == 0x04 && len(v.Data) == 16 {
			c.imports["const { UUID } = require('bson');"] = true
			return fmt.Sprintf("new UUID(%q)", formatCodegenUUIDBytes(v.Data))
		}
		c.imports["const { Binary } = require('bson');"] = true
		return fmt.Sprintf("new Binary(Buffer.from(%q, 'base64'), %d)", encodeBase64(v.Data), v.Subtype)
	case bson.MinKey:
		c.imports["const { MinKey } = require('bson');"] = true
		return "new MinKey()"
	case bson.MaxKey:
		c.imports["const { MaxKey } = require('bson');"] = true
		return "new MaxKey()"
	case bson.Undefined:
		return "undefined"
	case bson.JavaScript:
		c.imports["const { Code } = require('bson');"] = true
		return fmt.Sprintf("new Code(%s)", quoteJavaOrJSString(string(v)))
	case bson.Symbol:
		c.imports["const { BSONSymbol } = require('bson');"] = true
		return fmt.Sprintf("new BSONSymbol(%s)", quoteJavaOrJSString(string(v)))
	case bson.DBPointer:
		c.imports["const { DBRef, ObjectId } = require('bson');"] = true
		return fmt.Sprintf("new DBRef(%s, new ObjectId(%q))", quoteJavaOrJSString(v.DB), v.Pointer.Hex())
	case bson.D:
		return c.jsDoc(v, indent)
	case bson.A:
		parts := make([]string, 0, len(v))
		for _, item := range v {
			parts = append(parts, c.jsValue(item, indent))
		}
		return "[" + strings.Join(parts, ", ") + "]"
	default:
		return quoteJavaOrJSString(fmt.Sprintf("%v", v))
	}
}

// ---------- Python (PyMongo 4.x) ----------

func (c *codegenCtx) emitPython(cmd DocCommand, loc i18n.Locale) string {
	c.imports["from datetime import datetime, timezone"] = true
	c.imports["from bson import ObjectId, Decimal128, Int64"] = true
	var b strings.Builder
	dbVar := "db"
	if cmd.DB != "" && cmd.DB != c.defaultDB {
		b.WriteString(fmt.Sprintf("target_db = db.client[%s]\n", quotePythonString(cmd.DB)))
		dbVar = "target_db"
	}
	b.WriteString(fmt.Sprintf("coll = %s[%s]\n", dbVar, quotePythonString(cmd.Collection)))

	if c.style == "raw" {
		c.fallbackRaw = true
		c.imports["from bson.json_util import loads"] = true
	}

	switch cmd.Op {
	case "find", "findOne":
		fStr := c.pyDoc(cmd.Filter, 0)
		if c.style == "raw" {
			fStr = fmt.Sprintf("loads(%s)", quotePythonString(ejsonStringOrEmpty(cmd.Filter)))
		}
		if cmd.Op == "findOne" {
			if len(cmd.Projection) > 0 {
				b.WriteString(fmt.Sprintf("doc = coll.find_one(%s, %s)", fStr, c.pyDocInline(cmd.Projection)))
			} else {
				b.WriteString(fmt.Sprintf("doc = coll.find_one(%s)", fStr))
			}
			return b.String()
		}
		if len(cmd.Projection) > 0 {
			b.WriteString(fmt.Sprintf("cursor = coll.find(%s, %s)", fStr, c.pyDocInline(cmd.Projection)))
		} else {
			b.WriteString(fmt.Sprintf("cursor = coll.find(%s)", fStr))
		}
		if len(cmd.Sort) > 0 {
			var sp []string
			for _, el := range cmd.Sort {
				dir := "1"
				if isNegativeBson(el.Value) {
					dir = "-1"
				}
				sp = append(sp, fmt.Sprintf("(%s, %s)", quotePythonString(el.Key), dir))
			}
			b.WriteString(fmt.Sprintf(".sort([%s])", strings.Join(sp, ", ")))
		}
		if cmd.Skip != nil && *cmd.Skip > 0 {
			b.WriteString(fmt.Sprintf(".skip(%d)", *cmd.Skip))
		}
		if cmd.Limit != nil && *cmd.Limit > 0 {
			b.WriteString(fmt.Sprintf(".limit(%d)", *cmd.Limit))
		}
		if cmd.MaxTimeMS > 0 {
			b.WriteString(fmt.Sprintf(".max_time_ms(%d)", cmd.MaxTimeMS))
		}
		b.WriteString("\nrows = list(cursor)")
		return b.String()

	case "aggregate":
		b.WriteString("pipeline = [\n")
		for _, st := range cmd.Pipeline {
			b.WriteString(fmt.Sprintf("    %s,\n", c.pyDoc(st, 1)))
		}
		b.WriteString("]\nrows = list(coll.aggregate(pipeline))")
		return b.String()

	case "countDocuments":
		b.WriteString(fmt.Sprintf("count = coll.count_documents(%s)", c.pyDoc(cmd.Filter, 0)))
		return b.String()

	case "estimatedDocumentCount":
		b.WriteString("count = coll.estimated_document_count()")
		return b.String()

	case "distinct":
		b.WriteString(fmt.Sprintf("values = coll.distinct(%s, %s)", quotePythonString(cmd.Field), c.pyDoc(cmd.Filter, 0)))
		return b.String()

	case "insertOne":
		b.WriteString(fmt.Sprintf("res = coll.insert_one(%s)", c.pyDoc(cmd.Document, 0)))
		return b.String()

	case "insertMany":
		docs := make([]string, 0, len(cmd.Documents))
		for _, d := range cmd.Documents {
			docs = append(docs, c.pyDoc(d, 1))
		}
		b.WriteString(fmt.Sprintf("res = coll.insert_many([\n    %s,\n])", strings.Join(docs, ",\n    ")))
		return b.String()

	case "updateOne", "updateMany":
		fn := "update_one"
		if cmd.Op == "updateMany" {
			fn = "update_many"
		}
		if len(cmd.UpdatePipeline) > 0 {
			stages := make([]string, 0, len(cmd.UpdatePipeline))
			for _, st := range cmd.UpdatePipeline {
				stages = append(stages, c.pyDoc(st, 2))
			}
			b.WriteString(fmt.Sprintf("res = coll.%s(\n    %s,\n    [\n        %s,\n    ],\n)", fn, c.pyDoc(cmd.Filter, 1), strings.Join(stages, ",\n        ")))
			return b.String()
		}
		b.WriteString(fmt.Sprintf("res = coll.%s(\n    %s,\n    %s,\n)", fn, c.pyDoc(cmd.Filter, 1), c.pyDoc(cmd.Update, 1)))
		return b.String()

	case "replaceOne":
		b.WriteString(fmt.Sprintf("res = coll.replace_one(\n    %s,\n    %s,\n)", c.pyDoc(cmd.Filter, 1), c.pyDoc(cmd.Document, 1)))
		return b.String()

	case "deleteOne", "deleteMany":
		fn := "delete_one"
		if cmd.Op == "deleteMany" {
			fn = "delete_many"
		}
		b.WriteString(fmt.Sprintf("res = coll.%s(%s)", fn, c.pyDoc(cmd.Filter, 0)))
		return b.String()

	case "createIndex":
		keys := make([]string, 0, len(cmd.IndexKeys))
		for _, el := range cmd.IndexKeys {
			keys = append(keys, fmt.Sprintf("(%s, %s)", quotePythonString(el.Key), c.pyValue(el.Value, 0)))
		}
		b.WriteString(fmt.Sprintf("idx_name = coll.create_index([%s])", strings.Join(keys, ", ")))
		return b.String()

	case "getIndexes":
		b.WriteString("indexes = list(coll.list_indexes())")
		return b.String()

	case "drop":
		b.WriteString("coll.drop()")
		return b.String()

	default:
		if len(cmd.Command) == 0 {
			c.unsupportedOp = cmd.Op
			return ""
		}
		c.fallbackRaw = true
		c.addWarning(i18n.TLocale(loc, "mongoql.codegen_raw_fallback"))
		c.imports["from bson.json_util import loads"] = true
		return fmt.Sprintf("res = %s.command(loads(%s))", dbVar, quotePythonString(ejsonStringOrEmpty(cmd.Command)))
	}
}

func (c *codegenCtx) pyDoc(d bson.D, indent int) string {
	if len(d) == 0 {
		return "{}"
	}
	if len(d) <= 2 && !hasNestedBson(d) {
		return c.pyDocInline(d)
	}
	pad := strings.Repeat("    ", indent+1)
	closePad := strings.Repeat("    ", indent)
	var parts []string
	for _, el := range d {
		parts = append(parts, fmt.Sprintf("%s%q: %s", pad, el.Key, c.pyValue(el.Value, indent+1)))
	}
	return "{\n" + strings.Join(parts, ",\n") + ",\n" + closePad + "}"
}

func (c *codegenCtx) pyDocInline(d bson.D) string {
	if len(d) == 0 {
		return "{}"
	}
	var parts []string
	for _, el := range d {
		parts = append(parts, fmt.Sprintf("%q: %s", el.Key, c.pyValue(el.Value, 1)))
	}
	return "{" + strings.Join(parts, ", ") + "}"
}

func (c *codegenCtx) pyValue(val any, indent int) string {
	switch v := val.(type) {
	case nil:
		return "None"
	case bool:
		if v {
			return "True"
		}
		return "False"
	case string:
		return quotePythonString(v)
	case int32:
		return strconv.FormatInt(int64(v), 10)
	case int64:
		c.mappings["NumberLong → Int64"] = true
		return fmt.Sprintf("Int64(%d)", v)
	case float64:
		return formatPyFloat(v)
	case bson.ObjectID:
		c.mappings["ObjectId → ObjectId"] = true
		return fmt.Sprintf("ObjectId(%q)", v.Hex())
	case bson.DateTime:
		c.mappings["ISODate → datetime(..., tzinfo=timezone.utc)"] = true
		tm := v.Time().UTC()
		if tm.Nanosecond() == 0 {
			return fmt.Sprintf("datetime.fromisoformat(%q)", tm.Format("2006-01-02T15:04:05+00:00"))
		}
		return fmt.Sprintf("datetime.fromisoformat(%q)", tm.Format("2006-01-02T15:04:05.000000+00:00"))
	case bson.Decimal128:
		c.mappings["NumberDecimal → Decimal128"] = true
		return fmt.Sprintf("Decimal128(%q)", v.String())
	case bson.Regex:
		c.imports["import re"] = true
		c.imports["from bson.regex import Regex"] = true
		c.mappings["Regex → bson.regex.Regex"] = true
		return fmt.Sprintf("Regex(%s, %s)", quotePythonString(v.Pattern), quotePythonString(v.Options))
	case bson.Timestamp:
		c.imports["from bson.timestamp import Timestamp"] = true
		return fmt.Sprintf("Timestamp(%d, %d)", v.T, v.I)
	case bson.Binary:
		if v.Subtype == 0x04 && len(v.Data) == 16 {
			c.imports["import uuid"] = true
			return fmt.Sprintf("uuid.UUID(%q)", formatCodegenUUIDBytes(v.Data))
		}
		c.imports["import base64"] = true
		c.imports["from bson.binary import Binary"] = true
		return fmt.Sprintf("Binary(base64.b64decode(%q), %d)", encodeBase64(v.Data), v.Subtype)
	case bson.MinKey:
		c.imports["from bson.min_key import MinKey"] = true
		return "MinKey()"
	case bson.MaxKey:
		c.imports["from bson.max_key import MaxKey"] = true
		return "MaxKey()"
	case bson.Undefined:
		return "None"
	case bson.JavaScript:
		c.imports["from bson.code import Code"] = true
		return fmt.Sprintf("Code(%s)", quotePythonString(string(v)))
	case bson.Symbol:
		return quotePythonString(string(v))
	case bson.DBPointer:
		c.imports["from bson.dbref import DBRef"] = true
		return fmt.Sprintf("DBRef(%s, ObjectId(%q))", quotePythonString(v.DB), v.Pointer.Hex())
	case bson.D:
		return c.pyDoc(v, indent)
	case bson.A:
		parts := make([]string, 0, len(v))
		for _, item := range v {
			parts = append(parts, c.pyValue(item, indent))
		}
		return "[" + strings.Join(parts, ", ") + "]"
	default:
		return quotePythonString(fmt.Sprintf("%v", v))
	}
}

// ---------- Helpers ----------

func hasDollarKeys(d bson.D) bool {
	for _, el := range d {
		if strings.HasPrefix(el.Key, "$") {
			return true
		}
	}
	return false
}

func hasNestedBson(d bson.D) bool {
	for _, el := range d {
		switch el.Value.(type) {
		case bson.D, bson.A:
			return true
		}
	}
	return false
}

func bsonTruthy(v any) (bool, bool) {
	switch x := v.(type) {
	case bool:
		return x, true
	case int:
		return x != 0, true
	case int32:
		return x != 0, true
	case int64:
		return x != 0, true
	case float64:
		if math.IsNaN(x) {
			return true, true
		}
		return x != 0, true
	case nil:
		return false, true
	case bson.Decimal128:
		s := strings.TrimSpace(x.String())
		return s != "" && s != "0" && s != "0.0", true
	default:
		return false, false
	}
}

func isSimpleProjectionFlag(v any) (include bool, ok bool) {
	switch x := v.(type) {
	case bool:
		return x, true
	case int:
		if x == 0 {
			return false, true
		}
		if x == 1 {
			return true, true
		}
	case int32:
		if x == 0 {
			return false, true
		}
		if x == 1 {
			return true, true
		}
	case int64:
		if x == 0 {
			return false, true
		}
		if x == 1 {
			return true, true
		}
	case float64:
		if !math.IsNaN(x) && !math.IsInf(x, 0) {
			if x == 0 {
				return false, true
			}
			if x == 1 {
				return true, true
			}
		}
	}
	return false, false
}

func isSimpleProjectionDoc(proj bson.D) bool {
	for _, el := range proj {
		if _, ok := isSimpleProjectionFlag(el.Value); !ok {
			return false
		}
	}
	return true
}

func isSimpleSortDir(v any) (asc bool, ok bool) {
	n, nok := asInt64Bson(v)
	if !nok {
		return false, false
	}
	if n == 1 {
		return true, true
	}
	if n == -1 {
		return false, true
	}
	return false, false
}

func isSimpleSortDoc(sortDoc bson.D) bool {
	for _, el := range sortDoc {
		if _, ok := isSimpleSortDir(el.Value); !ok {
			return false
		}
	}
	return true
}

func formatJavaFloat(v float64) string {
	if math.IsNaN(v) {
		return "Double.NaN"
	}
	if math.IsInf(v, 1) {
		return "Double.POSITIVE_INFINITY"
	}
	if math.IsInf(v, -1) {
		return "Double.NEGATIVE_INFINITY"
	}
	s := strconv.FormatFloat(v, 'g', -1, 64)
	if !strings.ContainsAny(s, ".eE") {
		s += ".0"
	}
	return s
}

func (c *codegenCtx) formatGoFloat(v float64) string {
	if math.IsNaN(v) {
		c.imports[`"math"`] = true
		return "math.NaN()"
	}
	if math.IsInf(v, 1) {
		c.imports[`"math"`] = true
		return "math.Inf(1)"
	}
	if math.IsInf(v, -1) {
		c.imports[`"math"`] = true
		return "math.Inf(-1)"
	}
	s := strconv.FormatFloat(v, 'g', -1, 64)
	if !strings.ContainsAny(s, ".eE") {
		return "float64(" + s + ")"
	}
	return s
}

func formatJSFloat(v float64) string {
	if math.IsNaN(v) {
		return "NaN"
	}
	if math.IsInf(v, 1) {
		return "Infinity"
	}
	if math.IsInf(v, -1) {
		return "-Infinity"
	}
	s := strconv.FormatFloat(v, 'g', -1, 64)
	if !strings.ContainsAny(s, ".eE") {
		return fmt.Sprintf("new Double(%s)", s)
	}
	return s
}

func formatPyFloat(v float64) string {
	if math.IsNaN(v) {
		return `float("nan")`
	}
	if math.IsInf(v, 1) {
		return `float("inf")`
	}
	if math.IsInf(v, -1) {
		return `float("-inf")`
	}
	s := strconv.FormatFloat(v, 'g', -1, 64)
	if !strings.ContainsAny(s, ".eE") {
		s += ".0"
	}
	return s
}

func quoteJavaOrJSString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				b.WriteString(fmt.Sprintf(`\u%04x`, r))
			} else if r > 0xFFFF {
				r1, r2 := utf16.EncodeRune(r)
				b.WriteString(fmt.Sprintf(`\u%04x\u%04x`, r1, r2))
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

func quotePythonString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		default:
			if r < 0x20 || r == 0x7f {
				b.WriteString(fmt.Sprintf(`\x%02x`, r))
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

func formatCodegenUUIDBytes(b []byte) string {
	if len(b) != 16 {
		return encodeBase64(b)
	}
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func isZeroBson(v any) bool {
	if b, ok := v.(bool); ok {
		return !b
	}
	n, ok := asInt64Bson(v)
	return ok && n == 0
}

func isNegativeBson(v any) bool {
	if n, ok := asInt64Bson(v); ok {
		return n < 0
	}
	if f, ok := v.(float64); ok {
		return f < 0
	}
	return false
}

func asInt64Bson(v any) (int64, bool) {
	switch x := v.(type) {
	case int32:
		return int64(x), true
	case int64:
		return x, true
	case int:
		return int64(x), true
	case float64:
		if !math.IsNaN(x) && math.Trunc(x) == x {
			return int64(x), true
		}
	}
	return 0, false
}

func ejsonStringOrEmpty(d bson.D) string {
	if len(d) == 0 {
		return "{}"
	}
	b, err := bson.MarshalExtJSON(d, true, false)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func quoteMongoShellKey(k string) string {
	if k == "" {
		return `""`
	}
	for i, r := range k {
		isAlpha := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '_' || r == '$'
		isDigit := r >= '0' && r <= '9'
		if !(isAlpha || (i > 0 && isDigit)) {
			b, _ := json.Marshal(k)
			return string(b)
		}
	}
	return k
}

func sortedKeys(m map[string]bool) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func encodeBase64(b []byte) string {
	const table = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	if len(b) == 0 {
		return ""
	}
	var out strings.Builder
	for i := 0; i < len(b); i += 3 {
		var n uint32
		rem := len(b) - i
		n |= uint32(b[i]) << 16
		if rem > 1 {
			n |= uint32(b[i+1]) << 8
		}
		if rem > 2 {
			n |= uint32(b[i+2])
		}
		out.WriteByte(table[(n>>18)&0x3f])
		out.WriteByte(table[(n>>12)&0x3f])
		if rem > 1 {
			out.WriteByte(table[(n>>6)&0x3f])
		} else {
			out.WriteByte('=')
		}
		if rem > 2 {
			out.WriteByte(table[n&0x3f])
		} else {
			out.WriteByte('=')
		}
	}
	return out.String()
}
