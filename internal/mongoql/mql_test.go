package mongoql

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/executor"
	"github.com/haloka/TableFold/internal/i18n"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestSplitMQLStatementsAndMultilineChain(t *testing.T) {
	script := `
// multi-line chained find without semicolon
db.orders
  .find({ status: "PAID", note: /ord;123/i })
  .sort({ _id: -1 })
  .limit(50)

use app_analytics
db.events.aggregate([
  { $match: { ok: true } },
  { $limit: 10 }
]);
`
	slices := SplitMQLStatements(script)
	if len(slices) != 3 {
		t.Fatalf("expected 3 statements (find, use, aggregate), got %d: %+v", len(slices), slices)
	}
	if !strings.Contains(slices[0].Text, ".limit(50)") {
		t.Fatalf("expected chained find to stay intact, got %q", slices[0].Text)
	}

	cmds, err := ParseScript("app", script)
	if err != nil {
		t.Fatalf("ParseScript failed: %v", err)
	}
	if len(cmds) != 2 {
		t.Fatalf("expected 2 commands, got %d", len(cmds))
	}
	if cmds[0].DB != "app" || cmds[0].Collection != "orders" || cmds[0].Op != "find" {
		t.Fatalf("unexpected cmd[0]: %+v", cmds[0])
	}
	if cmds[0].Limit == nil || *cmds[0].Limit != 50 {
		t.Fatalf("expected limit 50, got %v", cmds[0].Limit)
	}
	if cmds[1].DB != "app_analytics" || cmds[1].Collection != "events" || cmds[1].Op != "aggregate" {
		t.Fatalf("unexpected cmd[1]: %+v", cmds[1])
	}
}

func TestParseScriptRejectsCursorCallbacksAndTimeout(t *testing.T) {
	_, err := ParseScript("app", "db.orders.find({}).forEach(function(d) { print(d); })")
	if err == nil || !strings.Contains(err.Error(), "forEach") {
		t.Fatalf("expected forEach rejection with line info, got: %v", err)
	}

	_, err = ParseScript("app", "while (true) {}")
	if err == nil {
		t.Fatal("expected infinite loop to hit 200ms goja sandbox interrupt")
	}
}

func TestAcceptance_AllBSONTypesLosslessRoundTripViaSetGenerator(t *testing.T) {
	oid, _ := bson.ObjectIDFromHex("6754f1a98c12e40019b82a10")
	dec, _ := bson.ParseDecimal128("499.00")
	uuidBytes := []byte{0x12, 0x34, 0x56, 0x78, 0x9a, 0xbc, 0x4d, 0xef, 0x80, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77}
	ts := bson.Timestamp{T: 1733700000, I: 3}
	dt := bson.NewDateTimeFromTime(time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC))

	srcDoc := bson.D{
		{Key: "_id", Value: oid},
		{Key: "i32", Value: int32(7)},
		{Key: "i64", Value: int64(9007199254740993)},
		{Key: "dblWhole", Value: float64(12.0)},
		{Key: "dec", Value: dec},
		{Key: "bool", Value: true},
		{Key: "str", Value: "vip"},
		{Key: "dt", Value: dt},
		{Key: "ts", Value: ts},
		{Key: "uuid", Value: bson.Binary{Subtype: 0x04, Data: uuidBytes}},
		{Key: "bin", Value: bson.Binary{Subtype: 0x00, Data: []byte{0x0a, 0x0b}}},
		{Key: "rx", Value: bson.Regex{Pattern: "^abc", Options: "i"}},
		{Key: "mink", Value: bson.MinKey{}},
		{Key: "maxk", Value: bson.MaxKey{}},
		{Key: "arr", Value: bson.A{int32(10), "ok"}},
		{Key: "nested", Value: bson.D{{Key: "tier", Value: "GOLD"}}},
	}

	rawBytes, err := bson.Marshal(srcDoc)
	if err != nil {
		t.Fatalf("bson.Marshal: %v", err)
	}
	raw := bson.Raw(rawBytes)
	idEJSON, err := driver.BSONValueToCanonicalEJSON(raw.Lookup("_id"))
	if err != nil {
		t.Fatalf("id EJSON: %v", err)
	}

	fields := []string{"i32", "i64", "dblWhole", "dec", "bool", "str", "dt", "ts", "uuid", "bin", "rx", "mink", "maxk", "arr", "nested"}
	for _, field := range fields {
		rv := raw.Lookup(field)
		valEJSON, err := driver.BSONValueToCanonicalEJSON(rv)
		if err != nil {
			t.Fatalf("%s to EJSON: %v", field, err)
		}

		res, err := GenerateSet(GenerateSetRequest{
			Collection:    "orders",
			DocIDEJSON:    idEJSON,
			Path:          field,
			OldValueEJSON: valEJSON,
			NewValueEJSON: valEJSON,
			GuardOld:      true,
		})
		if err != nil {
			t.Fatalf("%s GenerateSet: %v", field, err)
		}
		cmds, err := ParseScript("app", res.Statement)
		if err != nil || len(cmds) != 1 {
			t.Fatalf("%s ParseScript(%s) failed: %v", field, res.Statement, err)
		}
		if cmds[0].Op != "updateOne" {
			t.Fatalf("%s expected updateOne, got %s", field, cmds[0].Op)
		}

		// Re-marshal parsed $set value and assert exact BSON type & bytes match original value.
		setDoc, ok := cmds[0].Update[0].Value.(bson.D)
		if !ok {
			t.Fatalf("%s expected $set bson.D, got %T", field, cmds[0].Update[0].Value)
		}
		marshaledSet, merr := bson.Marshal(setDoc)
		if merr != nil {
			t.Fatalf("%s bson.Marshal($set): %v", field, merr)
		}
		gotRV := bson.Raw(marshaledSet).Lookup(field)
		if gotRV.Type != rv.Type {
			t.Fatalf("%s type drift! got %v want %v (ejson=%s, stmt=%s)", field, gotRV.Type, rv.Type, cmds[0].UpdateEJSON, res.Statement)
		}
		if !reflect.DeepEqual(gotRV.Value, rv.Value) {
			t.Fatalf("%s value drift! got %x want %x (stmt=%s)", field, gotRV.Value, rv.Value, res.Statement)
		}
	}

	// Dotted / $-prefixed field names must generate Mongo 5.0+ $setField pipeline update
	specialRes, err := GenerateSet(GenerateSetRequest{
		Collection:    "orders",
		DocIDEJSON:    idEJSON,
		PathSegments:  []string{"meta.v1", "$price"},
		OldValueEJSON: `{"$numberDecimal":"10.00"}`,
		NewValueEJSON: `{"$numberDecimal":"20.00"}`,
		GuardOld:      true,
	})
	if err != nil {
		t.Fatalf("special GenerateSet failed: %v", err)
	}
	if !specialRes.UsedSetField || !strings.Contains(specialRes.Statement, "$setField") {
		t.Fatalf("expected $setField pipeline for dotted/$ key, got: %s", specialRes.Statement)
	}
	specialCmds, err := ParseScript("app", specialRes.Statement)
	if err != nil || len(specialCmds) != 1 || len(specialCmds[0].UpdatePipeline) == 0 {
		t.Fatalf("failed to parse $setField update pipeline: %v (stmt=%s)", err, specialRes.Statement)
	}
}

func TestAcceptance_ProdEmptyFilterAndReadOnlyGuards(t *testing.T) {
	prodRW := driver.ConnectionProfile{ID: "p1", Dialect: driver.DialectMongoDB, Env: driver.EnvProd, ReadOnly: false}
	prodRO := driver.ConnectionProfile{ID: "p2", Dialect: driver.DialectMongoDB, Env: driver.EnvProd, ReadOnly: true}
	devRW := driver.ConnectionProfile{ID: "d1", Dialect: driver.DialectMongoDB, Env: driver.EnvDev, ReadOnly: false}

	for _, script := range []string{
		`db.orders.updateMany({}, { $set: { archived: true } })`,
		`db.orders.deleteMany({})`,
	} {
		cmds, err := ParseScript("app", script)
		if err != nil {
			t.Fatalf("ParseScript(%s): %v", script, err)
		}
		err = ValidateCommand(cmds[0], prodRW)
		if !errors.Is(err, ErrProdEmptyFilter) {
			t.Fatalf("expected ErrProdEmptyFilter on PROD for %s, got %v", script, err)
		}
		if err := ValidateCommand(cmds[0], devRW); err != nil {
			t.Fatalf("DEV should allow empty-filter with confirmation tier, got %v", err)
		}
	}

	// ReadOnly whitelist enforcement
	roBlocked := []string{
		`db.orders.insertOne({ a: 1 })`,
		`db.orders.updateOne({ _id: 1 }, { $set: { a: 2 } })`,
		`db.orders.aggregate([{ $match: { a: 1 } }, { $out: "tmp" }])`,
		`db.orders.drop()`,
	}
	for _, s := range roBlocked {
		cmds, err := ParseScript("app", s)
		if err != nil {
			t.Fatalf("ParseScript(%s): %v", s, err)
		}
		if err := ValidateCommand(cmds[0], prodRO); !errors.Is(err, ErrReadOnlyViolation) {
			t.Fatalf("expected ErrReadOnlyViolation for %s, got %v", s, err)
		}
	}

	roAllowed := []string{
		`db.orders.find({ status: "PAID" }).limit(10)`,
		`db.orders.aggregate([{ $match: { status: "PAID" } }, { $count: "n" }])`,
		`db.orders.countDocuments({ status: "PAID" })`,
		`db.adminCommand({ serverStatus: 1 })`,
	}
	for _, s := range roAllowed {
		cmds, err := ParseScript("app", s)
		if err != nil {
			t.Fatalf("ParseScript(%s): %v", s, err)
		}
		if err := ValidateCommand(cmds[0], prodRO); err != nil {
			t.Fatalf("expected read-only command %s to pass, got %v", s, err)
		}
	}
}

func TestAcceptance_ActiveQueryRegistryCancelHookForCommentKillOp(t *testing.T) {
	reg := executor.NewActiveQueryRegistry()
	ctx, cancel := context.WithCancel(context.Background())
	runID := "run-mongo-42"
	reg.Register(runID, cancel)
	defer reg.Unregister(runID)

	var seenComment string
	reg.AddCancelHook(runID, func(_ context.Context) {
		seenComment = "tf:" + runID
	})

	reg.Cancel(runID)
	if ctx.Err() == nil {
		t.Fatal("expected context to be cancelled")
	}
	if seenComment != "tf:run-mongo-42" {
		t.Fatalf("expected killOp cancel hook with comment tf:run-mongo-42, got %q", seenComment)
	}
}

func TestPipelineParseAndFormatRoundTrip(t *testing.T) {
	stages := []PipelineStage{
		{ID: "s1", Op: "$match", Body: `{ status: "PAID", createdAt: { $gte: ISODate("2026-12-01T00:00:00Z") } }`, Enabled: true},
		{ID: "s2", Op: "$unwind", Body: `"$items"`, Enabled: true},
		{ID: "s3", Op: "$sort", Body: `{ total: -1 }`, Enabled: false},
	}
	code := FormatPipeline("orders", stages)
	parsed, err := ParsePipeline("app", code)
	if err != nil {
		t.Fatalf("ParsePipeline failed: %v\ncode:\n%s", err, code)
	}
	if parsed.Collection != "orders" || len(parsed.Stages) != 3 {
		t.Fatalf("unexpected parsed pipeline: %+v", parsed)
	}
	if !parsed.Stages[0].Enabled || !parsed.Stages[1].Enabled || parsed.Stages[2].Enabled {
		t.Fatalf("expected disabled state preserved on stage 3: %+v", parsed.Stages)
	}
}

func TestStreamMongoDocSource_EJSONAndPolymorphicCSV(t *testing.T) {
	d1, err := bson.Marshal(bson.D{{Key: "_id", Value: int64(1)}, {Key: "a", Value: "x"}})
	if err != nil {
		t.Fatal(err)
	}
	d2, err := bson.Marshal(bson.D{{Key: "_id", Value: int64(2)}, {Key: "a", Value: "y"}, {Key: "extraField", Value: "z"}})
	if err != nil {
		t.Fatal(err)
	}
	makeIter := func() func(context.Context) (bson.Raw, bool, error) {
		docs := []bson.Raw{d1, d2}
		idx := 0
		return func(context.Context) (bson.Raw, bool, error) {
			if idx >= len(docs) {
				return nil, false, nil
			}
			d := docs[idx]
			idx++
			return d, true, nil
		}
	}

	var ejBuf bytes.Buffer
	n, err := streamMongoDocSource(context.Background(), executor.ExportRequest{Format: executor.ExportEJSON}, &ejBuf, nil, makeIter())
	if err != nil || n != 2 {
		t.Fatalf("ExportEJSON failed: n=%d err=%v", n, err)
	}
	if !strings.Contains(ejBuf.String(), `"extraField":"z"`) || !strings.Contains(ejBuf.String(), `"$numberLong"`) {
		t.Fatalf("unexpected canonical ejson output:\n%s", ejBuf.String())
	}

	var csvBuf bytes.Buffer
	n, err = streamMongoDocSource(context.Background(), executor.ExportRequest{Format: executor.ExportCSV}, &csvBuf, nil, makeIter())
	if err != nil || n != 2 {
		t.Fatalf("ExportCSV failed: n=%d err=%v", n, err)
	}
	csvLines := strings.Split(strings.TrimSpace(csvBuf.String()), "\n")
	if len(csvLines) != 3 {
		t.Fatalf("expected 3 CSV lines (header + 2 rows), got:\n%s", csvBuf.String())
	}
	if !strings.Contains(csvLines[0], "extraField") {
		t.Fatalf("polymorphic field added in doc #2 missing from CSV header: %q", csvLines[0])
	}
	if !strings.Contains(csvLines[2], "z") {
		t.Fatalf("expected extraField value z in row 2, got %q", csvLines[2])
	}
}

func TestGenerateMongoMutation_AllOps(t *testing.T) {
	docID := `{"$oid":"675a10f2a1b2c3d4e5f60001"}`

	// unset with dotted field -> $unsetField
	unsetUnsafe, err := GenerateMongoMutation(GenerateMongoMutationRequest{
		Op:           "unset",
		Collection:   "orders",
		DocIDEJSON:   docID,
		PathSegments: []string{"meta.v1"},
		GuardOld:     true,
		Locale:       i18n.LocaleEN,
	})
	if err != nil || !unsetUnsafe.UsedSetField || !strings.Contains(unsetUnsafe.Statement, "$unsetField") {
		t.Fatalf("expected $unsetField pipeline for dotted unset, got %+v err=%v", unsetUnsafe, err)
	}

	// push
	pushRes, err := GenerateMongoMutation(GenerateMongoMutationRequest{
		Op:            "push",
		Collection:    "orders",
		DocIDEJSON:    docID,
		PathSegments:  []string{"tags"},
		NewValueEJSON: `"vip"`,
		GuardOld:      false,
		Locale:        i18n.LocaleEN,
	})
	if err != nil || !strings.Contains(pushRes.Statement, "$push") {
		t.Fatalf("expected $push statement, got %+v err=%v", pushRes, err)
	}

	// insertOne & replaceOne
	insRes, err := GenerateMongoMutation(GenerateMongoMutationRequest{
		Op:            "insertOne",
		Collection:    "orders",
		DocumentEJSON: `{"status":"PAID"}`,
		Locale:        i18n.LocaleEN,
	})
	if err != nil || !strings.Contains(insRes.Statement, "insertOne") {
		t.Fatalf("expected insertOne statement, got %+v err=%v", insRes, err)
	}

	repRes, err := GenerateMongoMutation(GenerateMongoMutationRequest{
		Op:            "replaceOne",
		Collection:    "orders",
		DocIDEJSON:    docID,
		DocumentEJSON: `{"_id":{"$oid":"675a10f2a1b2c3d4e5f60001"},"status":"SHIPPED"}`,
		Locale:        i18n.LocaleEN,
	})
	if err != nil || !strings.Contains(repRes.Statement, "replaceOne") {
		t.Fatalf("expected replaceOne statement, got %+v err=%v", repRes, err)
	}

	// batch deleteMany
	delRes, err := GenerateMongoMutation(GenerateMongoMutationRequest{
		Op:          "deleteMany",
		Collection:  "orders",
		DocIDsEJSON: []string{docID, `{"$oid":"675a10f2a1b2c3d4e5f60002"}`},
		Locale:      i18n.LocaleEN,
	})
	if err != nil || !strings.Contains(delRes.Statement, "deleteMany") || !strings.Contains(delRes.Statement, "$in") {
		t.Fatalf("expected batch deleteMany $in statement, got %+v err=%v", delRes, err)
	}
}

func TestParseCollectionAdminCommandsAndPlanGuard(t *testing.T) {
	script := `
db.orders.renameCollection("orders_archive", true);
db.orders.validate({ full: true });
db.orders.compact();
db.createView("v_paid", "orders", [{ $match: { status: "PAID" } }]);
db.orders.deleteMany({});
`
	cmds, err := ParseScriptWithLocale("shop_mongo", script, i18n.LocaleEN)
	if err != nil {
		t.Fatalf("ParseScriptWithLocale failed: %v", err)
	}
	if len(cmds) != 5 {
		t.Fatalf("expected 5 parsed commands, got %d", len(cmds))
	}
	wantOps := []string{"renameCollection", "runCommand", "runCommand", "createView", "deleteMany"}
	for i, op := range wantOps {
		if cmds[i].Op != op {
			t.Fatalf("cmd[%d] op=%q want %q", i, cmds[i].Op, op)
		}
	}
	if len(cmds[1].Command) == 0 || cmds[1].Command[0].Key != "validate" {
		t.Fatalf("expected validate command payload in cmd[1], got %+v", cmds[1].Command)
	}
	if len(cmds[2].Command) == 0 || cmds[2].Command[0].Key != "compact" {
		t.Fatalf("expected compact command payload in cmd[2], got %+v", cmds[2].Command)
	}

	// validate must pass ReadOnly check
	if err := ValidateCommandWithLocale(cmds[1], driver.ConnectionProfile{Dialect: driver.DialectMongoDB, ReadOnly: true}, i18n.LocaleEN); err != nil {
		t.Fatalf("expected validate to be allowed in ReadOnly: %v", err)
	}

	// interactive PROD deleteMany({}) is blocked, whereas confirmed ChangePlan allows it when not ReadOnly
	if err := ValidateCommandWithLocale(cmds[4], driver.ConnectionProfile{Dialect: driver.DialectMongoDB, Env: driver.EnvProd}, i18n.LocaleEN); err == nil {
		t.Fatalf("expected empty-filter deleteMany to be blocked in interactive PROD ValidateCommandWithLocale")
	}
	if err := ValidatePlanCommandWithLocale(cmds[4], driver.ConnectionProfile{Dialect: driver.DialectMongoDB, Env: driver.EnvProd}, i18n.LocaleEN); err != nil {
		t.Fatalf("expected ChangePlan ValidatePlanCommandWithLocale to allow empty-filter deleteMany: %v", err)
	}
	if err := ValidatePlanCommandWithLocale(cmds[4], driver.ConnectionProfile{Dialect: driver.DialectMongoDB, ReadOnly: true}, i18n.LocaleEN); err == nil {
		t.Fatalf("expected ReadOnly profile to still block deleteMany in ChangePlan")
	}
}

func testBsonDMap(d bson.D) map[string]any {
	m := make(map[string]any, len(d))
	for _, el := range d {
		m[el.Key] = el.Value
	}
	return m
}

func TestReviewFixes_RenameDotValidateRepairAndSetGen(t *testing.T) {
	// 1. renameCollection with dotted target and dotted source must stay in the same database.
	renameCmds, err := ParseScriptWithLocale("shop", `
db.orders.renameCollection("orders.2024", false);
db.getCollection("fs.files").renameCollection("fs.files_new", true);
`, i18n.LocaleEN)
	if err != nil || len(renameCmds) != 2 {
		t.Fatalf("ParseScript renameCollection failed: len=%d err=%v", len(renameCmds), err)
	}
	if to := testBsonDMap(renameCmds[0].Command)["to"]; to != "shop.orders.2024" {
		t.Fatalf("expected to='shop.orders.2024', got %v", to)
	}
	cmd1Map := testBsonDMap(renameCmds[1].Command)
	if src, to := cmd1Map["renameCollection"], cmd1Map["to"]; src != "shop.fs.files" || to != "shop.fs.files_new" {
		t.Fatalf("expected shop.fs.files -> shop.fs.files_new, got %v -> %v", src, to)
	}

	// 2. validate guard: non-repair validate is RiskLow (audited) and allowed on ReadOnly; repair: true/1 is RiskHigh and blocked on ReadOnly.
	valCmds, err := ParseScriptWithLocale("shop", `
db.logs.validate({ background: true });
db.logs.validate({ full: true });
db.logs.validate({ repair: true });
db.runCommand({ validate: "logs", repair: 1 });
`, i18n.LocaleEN)
	if err != nil || len(valCmds) != 4 {
		t.Fatalf("ParseScript validate failed: len=%d err=%v", len(valCmds), err)
	}
	roProfile := driver.ConnectionProfile{Dialect: driver.DialectMongoDB, Env: driver.EnvProd, ReadOnly: true}
	for i := 0; i < 2; i++ {
		if risk := ClassifyRisk(valCmds[i]); risk != RiskLow {
			t.Fatalf("expected non-repair validate[%d] risk=RiskLow (audited), got %q", i, risk)
		}
		if verr := ValidateCommandWithLocale(valCmds[i], roProfile, i18n.LocaleEN); verr != nil {
			t.Fatalf("expected non-repair validate[%d] allowed on ReadOnly, got %v", i, verr)
		}
	}
	for i := 2; i < 4; i++ {
		if risk := ClassifyRisk(valCmds[i]); risk != RiskHigh {
			t.Fatalf("expected repair validate[%d] risk=RiskHigh, got %q", i, risk)
		}
		if verr := ValidateCommandWithLocale(valCmds[i], roProfile, i18n.LocaleEN); !errors.Is(verr, ErrReadOnlyViolation) {
			t.Fatalf("expected repair validate[%d] blocked on ReadOnly with ErrReadOnlyViolation, got %v", i, verr)
		}
	}

	// 3. setgen: DB-qualified getSiblingDB, lossless replaceOne _id extraction, and dotted $push via $setField + $concatArrays.
	repRes, err := GenerateMongoMutation(GenerateMongoMutationRequest{
		Op:            "replaceOne",
		DB:            "app_archive",
		Collection:    "orders",
		DocumentEJSON: `{"_id": {"$numberLong": "1234567890123456789"}, "price": {"$numberDouble": "10.0"}}`,
		Locale:        i18n.LocaleEN,
	})
	if err != nil {
		t.Fatalf("replaceOne lossless failed: %v", err)
	}
	if !strings.Contains(repRes.Statement, `db.getSiblingDB("app_archive").orders.replaceOne`) ||
		!strings.Contains(repRes.Statement, `NumberLong("1234567890123456789")`) ||
		!strings.Contains(repRes.Statement, `NumberDouble("10.0")`) {
		t.Fatalf("unexpected replaceOne statement:\n%s", repRes.Statement)
	}

	pushRes, err := GenerateMongoMutation(GenerateMongoMutationRequest{
		Op:            "push",
		Collection:    "orders",
		DocIDEJSON:    `{"$oid":"675a10f2a1b2c3d4e5f60001"}`,
		PathSegments:  []string{"meta.tags"},
		NewValueEJSON: `"vip"`,
		Locale:        i18n.LocaleEN,
	})
	if err != nil {
		t.Fatalf("dotted push failed: %v", err)
	}
	if !pushRes.UsedSetField || !strings.Contains(pushRes.Statement, "$setField") || !strings.Contains(pushRes.Statement, "$concatArrays") {
		t.Fatalf("expected dotted push to use $setField + $concatArrays, got:\n%s", pushRes.Statement)
	}

	// 4. Pipeline FormatPipeline & ParsePipeline handle dotted/hyphenated collections via getCollection.
	dottedPipe := FormatPipeline("fs.files", []PipelineStage{
		{ID: "s1", Op: "$match", Body: `{ length: { $gt: 0 } }`, Enabled: true},
	})
	if !strings.Contains(dottedPipe, `db.getCollection("fs.files").aggregate`) {
		t.Fatalf("expected getCollection in formatted pipeline, got:\n%s", dottedPipe)
	}
	parsedDottedPipe, err := ParsePipeline("shop", dottedPipe)
	if err != nil || parsedDottedPipe.Collection != "fs.files" || len(parsedDottedPipe.Stages) != 1 {
		t.Fatalf("ParsePipeline(fs.files) failed: %+v err=%v", parsedDottedPipe, err)
	}
}
