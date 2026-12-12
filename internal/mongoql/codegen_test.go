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
