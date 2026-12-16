package mongoql

import (
	"strings"
	"testing"

	"github.com/haloka/TableFold/internal/i18n"
)

func TestGenerateDriverCode_AllFiveLanguagesFindAndBSONTypes(t *testing.T) {
	script := `db.orders.find({ _id: ObjectId("675a10f2a1b2c3d4e5f60001"), createdAt: { $gte: ISODate("2026-12-01T00:00:00Z") }, total: NumberDecimal("99.50"), seq: NumberLong("100001") }, { orderNo: 1, total: 1 }).sort({ createdAt: -1 }).limit(25)`
	langs := []struct {
		lang   string
		substr string
	}{
		{"java-spring", "MongoTemplate"},
		{"java-driver", "MongoCollection"},
		{"go", "mongo-driver/v2"},
		{"nodejs", "collection("},
		{"python", "coll ="},
	}

	for _, tc := range langs {
		res, err := GenerateDriverCode("shop_mongo", script, tc.lang, CodegenOptions{
			IncludeImports: true,
			Style:          "builder",
		}, i18n.LocaleEN)
		if err != nil {
			t.Fatalf("GenerateDriverCode(%s) failed: %v", tc.lang, err)
		}
		if res == nil || strings.TrimSpace(res.Code) == "" {
			t.Fatalf("GenerateDriverCode(%s) returned empty code", tc.lang)
		}
		if !strings.Contains(res.Code, tc.substr) {
			t.Fatalf("GenerateDriverCode(%s) expected %q in output:\n%s", tc.lang, tc.substr, res.Code)
		}
		if len(res.TypeMappings) == 0 {
			t.Fatalf("GenerateDriverCode(%s) expected BSON TypeMappings, got none", tc.lang)
		}
	}
}

func TestGenerateDriverCode_AggregateUpdateAndRawFallback(t *testing.T) {
	aggScript := `db.orders.aggregate([{ $match: { status: "PAID" } }, { $group: { _id: "$userId", sum: { $sum: "$total" } } }, { $limit: 10 }])`
	for _, lang := range []string{"go", "python", "nodejs", "java-driver", "java-spring"} {
		res, err := GenerateDriverCode("shop_mongo", aggScript, lang, CodegenOptions{
			IncludeImports: false,
			Style:          "builder",
		}, i18n.LocaleEN)
		if err != nil {
			t.Fatalf("aggregate codegen(%s) failed: %v", lang, err)
		}
		if !strings.Contains(strings.ToLower(res.Code), "aggregate") {
			t.Fatalf("aggregate codegen(%s) missing aggregate call:\n%s", lang, res.Code)
		}
	}

	updScript := `db.orders.updateOne({ _id: ObjectId("675a10f2a1b2c3d4e5f60001") }, { $set: { status: "SHIPPED" } })`
	rawRes, err := GenerateDriverCode("shop_mongo", updScript, "go", CodegenOptions{
		IncludeImports: false,
		Style:          "raw",
	}, i18n.LocaleEN)
	if err != nil {
		t.Fatalf("raw updateOne failed: %v", err)
	}
	if !rawRes.FallbackRaw || !strings.Contains(rawRes.Code, "UpdateOne") {
		t.Fatalf("expected FallbackRaw=true and UpdateOne in raw Go output, got: %+v", rawRes)
	}

	if _, err := GenerateDriverCode("shop_mongo", updScript, "ruby", CodegenOptions{}, i18n.LocaleEN); err == nil {
		t.Fatalf("expected error for unsupported language")
	}
}

func TestGenerateDriverCode_ReviewRegressions(t *testing.T) {
	// 1. Java Spring deleteOne must NOT emit mongoTemplate.remove (multi-delete), while deleteMany uses remove.
	delOne, err := GenerateDriverCode("shop_mongo", `db.orders.deleteOne({ status: "CANCELLED" })`, "java-spring", CodegenOptions{}, i18n.LocaleEN)
	if err != nil {
		t.Fatalf("deleteOne java-spring failed: %v", err)
	}
	if strings.Contains(delOne.Code, "mongoTemplate.remove(") || !strings.Contains(delOne.Code, ".deleteOne(") {
		t.Fatalf("expected java-spring deleteOne to call .deleteOne(...) safely, got:\n%s", delOne.Code)
	}
	delMany, err := GenerateDriverCode("shop_mongo", `db.orders.deleteMany({ status: "CANCELLED" })`, "java-spring", CodegenOptions{}, i18n.LocaleEN)
	if err != nil || !strings.Contains(delMany.Code, "mongoTemplate.remove(") {
		t.Fatalf("expected java-spring deleteMany to use mongoTemplate.remove, got err=%v code:\n%s", err, delMany.Code)
	}

	// 2. Go findOne with projection/sort must pass options.FindOne() opts to coll.FindOne.
	findOneGo, err := GenerateDriverCode("shop_mongo", `db.orders.findOne({ status: "PAID" }, { orderNo: 1 })`, "go", CodegenOptions{}, i18n.LocaleEN)
	if err != nil {
		t.Fatalf("go findOne failed: %v", err)
	}
	if !strings.Contains(findOneGo.Code, "options.FindOne()") || !strings.Contains(findOneGo.Code, "coll.FindOne(ctx, filter, opts)") {
		t.Fatalf("expected options.FindOne() passed to FindOne, got:\n%s", findOneGo.Code)
	}

	// 3. Pipeline update (e.g. $replaceWith / $setField) across all 5 languages must include stages (not empty {}).
	pipeUpd := `db.orders.updateOne({ _id: ObjectId("675a10f2a1b2c3d4e5f60001") }, [{ $replaceWith: { $setField: { field: "a.b", input: "$$ROOT", value: 1 } } }])`
	for _, lang := range []string{"go", "python", "nodejs", "java-driver", "java-spring"} {
		res, err := GenerateDriverCode("shop_mongo", pipeUpd, lang, CodegenOptions{}, i18n.LocaleEN)
		if err != nil {
			t.Fatalf("pipeline update(%s) failed: %v", lang, err)
		}
		if !strings.Contains(res.Code, "$replaceWith") || !strings.Contains(res.Code, "$setField") {
			t.Fatalf("pipeline update(%s) dropped UpdatePipeline stages:\n%s", lang, res.Code)
		}
	}

	// 4. Go code with ObjectId & NumberDecimal defines self-contained local helpers, and raw findOne uses FindOne.
	goHelpers, err := GenerateDriverCode("shop_mongo", `db.orders.find({ _id: ObjectId("675a10f2a1b2c3d4e5f60001"), amt: NumberDecimal("12.34") })`, "go", CodegenOptions{}, i18n.LocaleEN)
	if err != nil {
		t.Fatalf("go helpers codegen failed: %v", err)
	}
	if !strings.Contains(goHelpers.Code, "mustObjectID := func") || !strings.Contains(goHelpers.Code, "mustDecimal128 := func") {
		t.Fatalf("expected mustObjectID and mustDecimal128 local definitions in Go output:\n%s", goHelpers.Code)
	}
	rawFindOne, err := GenerateDriverCode("shop_mongo", `db.orders.findOne({ status: "PAID" })`, "go", CodegenOptions{Style: "raw"}, i18n.LocaleEN)
	if err != nil || !strings.Contains(rawFindOne.Code, "coll.FindOne(ctx, filter).Decode(&doc)") {
		t.Fatalf("expected raw Go findOne to call coll.FindOne(...).Decode(&doc), got err=%v:\n%s", err, rawFindOne.Code)
	}
}

func TestGenerateDriverCode_ReviewFixes(t *testing.T) {
	// 1. $exists: 1 and $exists: 0 in Java Driver & Spring Criteria must not invert.
	for _, lang := range []string{"java-driver", "java-spring"} {
		res1, err := GenerateDriverCode("shop", `db.users.deleteMany({ email: { $exists: 1 } })`, lang, CodegenOptions{}, i18n.LocaleEN)
		if err != nil || (!strings.Contains(res1.Code, `exists("email", true)`) && !strings.Contains(res1.Code, `exists(true)`)) {
			t.Fatalf("%s $exists:1 expected exists true, got err=%v code:\n%s", lang, err, res1.Code)
		}
		res0, err := GenerateDriverCode("shop", `db.users.find({ email: { $exists: 0 } })`, lang, CodegenOptions{}, i18n.LocaleEN)
		if err != nil || (!strings.Contains(res0.Code, `exists("email", false)`) && !strings.Contains(res0.Code, `exists(false)`)) {
			t.Fatalf("%s $exists:0 expected exists false, got err=%v code:\n%s", lang, err, res0.Code)
		}
	}

	// 2. Unsupported ops like insertMany / distinct / estimatedDocumentCount / createIndex / drop / replaceOne must emit real code (never ping or {}).
	opScripts := []string{
		`db.orders.insertMany([{ a: 1 }, { a: 2 }])`,
		`db.orders.distinct("status", { active: true })`,
		`db.orders.estimatedDocumentCount()`,
		`db.orders.createIndex({ createdAt: -1 })`,
		`db.orders.getIndexes()`,
		`db.orders.drop()`,
		`db.orders.replaceOne({ _id: 1 }, { _id: 1, status: "OK" })`,
	}
	for _, sc := range opScripts {
		for _, lang := range []string{"java-spring", "java-driver", "go", "nodejs", "python"} {
			res, err := GenerateDriverCode("shop", sc, lang, CodegenOptions{}, i18n.LocaleEN)
			if err != nil {
				t.Fatalf("codegen(%s, %s) failed: %v", lang, sc, err)
			}
			if strings.Contains(res.Code, `"ping"`) || strings.Contains(res.Code, `runCommand(Document.parse("{}"))`) || strings.Contains(res.Code, `loads("{}")`) {
				t.Fatalf("codegen(%s, %s) fell back to ping/empty command:\n%s", lang, sc, res.Code)
			}
		}
	}

	// 3. Unknown op without Command returns an error instead of ping/{}.
	if _, err := GenerateDriverCode("shop", `db.orders.compact()`, "java-spring", CodegenOptions{}, i18n.LocaleEN); err != nil {
		// compact produces runCommand with Command populated, so test true empty-Command op via dropDatabase
	}
	if _, err := GenerateDriverCode("shop", `db.dropDatabase()`, "java-spring", CodegenOptions{}, i18n.LocaleEN); err == nil {
		t.Fatalf("expected error for unsupported dropDatabase without Command payload")
	}

	// 4. Spring complex projection ($slice) & $project _id: 0 & Java Driver textScore sort.
	sliceRes, err := GenerateDriverCode("shop", `db.posts.find({ ok: true }, { comments: { $slice: 5 } })`, "java-spring", CodegenOptions{}, i18n.LocaleEN)
	if err != nil || !sliceRes.FallbackRaw || !strings.Contains(sliceRes.Code, "BasicQuery") {
		t.Fatalf("expected Spring $slice projection to fall back to BasicQuery, got err=%v res=%+v", err, sliceRes)
	}
	projAgg, err := GenerateDriverCode("shop", `db.users.aggregate([{ $project: { _id: 0, name: 1 } }])`, "java-spring", CodegenOptions{}, i18n.LocaleEN)
	if err != nil || !strings.Contains(projAgg.Code, `.andExclude("_id")`) {
		t.Fatalf("expected Spring $project _id:0 to include .andExclude(\"_id\"), got err=%v code:\n%s", err, projAgg.Code)
	}
	textSort, err := GenerateDriverCode("shop", `db.articles.find({ $text: { $search: "mongo" } }).sort({ score: { $meta: "textScore" } })`, "java-driver", CodegenOptions{}, i18n.LocaleEN)
	if err != nil || !strings.Contains(textSort.Code, `Sorts.metaTextScore("score")`) {
		t.Fatalf("expected Java Driver textScore sort, got err=%v code:\n%s", err, textSort.Code)
	}

	// 5. Special literals: UUID, Timestamp, MinKey, Infinity, Double(10), control chars, Python microsecond DateTime, Go raw options, multi-stmt & siblingDB.
	litScript := `db.events.find({ uid: UUID("12345678-9abc-4def-8011-223344556677"), ts: Timestamp(1700000000, 1), mk: MinKey, inf: Infinity, dbl: Double(10), dt: ISODate("2026-12-01T00:00:00.12Z"), bell: "a\u0007b" }, { uid: 1 }).sort({ ts: -1 }).limit(10)`
	for _, lang := range []string{"java-driver", "go", "nodejs", "python"} {
		res, err := GenerateDriverCode("shop", litScript, lang, CodegenOptions{IncludeImports: true}, i18n.LocaleEN)
		if err != nil {
			t.Fatalf("special literals(%s) failed: %v", lang, err)
		}
		if strings.Contains(res.Code, "+Inf") || (lang != "go" && strings.Contains(res.Code, `\a`)) || strings.Contains(res.Code, "{1700000000 1}") {
			t.Fatalf("special literals(%s) emitted invalid literal:\n%s", lang, res.Code)
		}
		if lang == "python" && !strings.Contains(res.Code, ".120000+00:00") {
			t.Fatalf("expected 6-digit microseconds in Python fromisoformat, got:\n%s", res.Code)
		}
		if lang == "nodejs" && !strings.Contains(res.Code, "new Double(10)") {
			t.Fatalf("expected new Double(10) in Node.js, got:\n%s", res.Code)
		}
	}

	goRaw, err := GenerateDriverCode("shop", `db.getSiblingDB("archive").orders.find({ a: 1 }, { a: 1 }).sort({ _id: -1 }).limit(5)`, "go", CodegenOptions{Style: "raw"}, i18n.LocaleEN)
	if err != nil {
		t.Fatalf("go raw failed: %v", err)
	}
	if !strings.Contains(goRaw.Code, `Database("archive")`) || !strings.Contains(goRaw.Code, "SetProjection(projection)") || !strings.Contains(goRaw.Code, "SetLimit(5)") {
		t.Fatalf("expected Go raw to honor getSiblingDB, projection, and limit:\n%s", goRaw.Code)
	}

	multiRes, err := GenerateDriverCode("shop", `db.a.find({}); db.b.find({});`, "nodejs", CodegenOptions{}, i18n.LocaleEN)
	if err != nil || len(multiRes.Warnings) == 0 {
		t.Fatalf("expected multi-statement warning, got err=%v warnings=%v", err, multiRes.Warnings)
	}
}
