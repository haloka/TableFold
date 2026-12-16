package dba

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/haloka/TableFold/internal/driver"
	"github.com/haloka/TableFold/internal/i18n"
	"github.com/haloka/TableFold/internal/mongoql"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestParseMongoExplain_Classic_SBE_And_Sharded(t *testing.T) {
	// 1. Classic explain with COLLSCAN + high scan ratio + SORT + rejectedPlans
	classic := bson.D{
		{Key: "queryPlanner", Value: bson.D{
			{Key: "winningPlan", Value: bson.D{
				{Key: "stage", Value: "SORT"},
				{Key: "sortPattern", Value: bson.D{{Key: "createdAt", Value: -1}}},
				{Key: "inputStage", Value: bson.D{{Key: "stage", Value: "COLLSCAN"}}},
			}},
			{Key: "rejectedPlans", Value: bson.A{
				bson.D{{Key: "stage", Value: "IXSCAN"}, {Key: "indexName", Value: "idx_status"}},
			}},
		}},
		{Key: "executionStats", Value: bson.D{
			{Key: "nReturned", Value: int64(5)},
			{Key: "executionTimeMillis", Value: int64(42)},
			{Key: "totalDocsExamined", Value: int64(2500)},
			{Key: "executionStages", Value: bson.D{
				{Key: "stage", Value: "SORT"},
				{Key: "usedDisk", Value: true},
				{Key: "nReturned", Value: int64(5)},
				{Key: "inputStage", Value: bson.D{
					{Key: "stage", Value: "COLLSCAN"},
					{Key: "docsExamined", Value: int64(2500)},
					{Key: "nReturned", Value: int64(5)},
				}},
			}},
		}},
	}
	rawClassic, _ := bson.Marshal(classic)
	resClassic, err := ParseMongoExplainBSON(rawClassic, "app", "orders", "orders.find", "db.orders.find({})", "analyze")
	if err != nil {
		t.Fatalf("ParseMongoExplainBSON(classic) failed: %v", err)
	}
	if resClassic.Root.Op != "SORT" {
		t.Fatalf("unexpected classic root: %+v", resClassic.Root)
	}
	if len(resClassic.Diagnostics) < 4 {
		t.Fatalf("expected COLLSCAN + ratio + SORT/usedDisk + rejectedPlans diagnostics, got %+v", resClassic.Diagnostics)
	}

	// 2. MongoDB 7.0+ SBE explain (queryPlan + slotBasedPlan)
	sbe := bson.D{
		{Key: "queryPlanner", Value: bson.D{
			{Key: "winningPlan", Value: bson.D{
				{Key: "queryPlan", Value: bson.D{
					{Key: "stage", Value: "FETCH"},
					{Key: "inputStage", Value: bson.D{
						{Key: "stage", Value: "IXSCAN"},
						{Key: "indexName", Value: "idx_user_created"},
					}},
				}},
				{Key: "slotBasedPlan", Value: bson.D{{Key: "slots", Value: "$$RESULT=s5"}}},
			}},
		}},
	}
	rawSBE, _ := bson.Marshal(sbe)
	resSBE, err := ParseMongoExplainBSON(rawSBE, "app", "orders", "orders.find", "db.orders.find({})", "estimate")
	if err != nil {
		t.Fatalf("ParseMongoExplainBSON(sbe) failed: %v", err)
	}
	if resSBE.Root.Op != "FETCH" || resSBE.Root.Tag != "SBE" {
		t.Fatalf("unexpected SBE root: %+v", resSBE.Root)
	}

	// 3. Sharded explain (mongos)
	sharded := bson.D{
		{Key: "shards", Value: bson.D{
			{Key: "shard01", Value: bson.D{
				{Key: "executionStats", Value: bson.D{
					{Key: "executionTimeMillis", Value: int64(12)},
					{Key: "nReturned", Value: int64(10)},
					{Key: "totalDocsExamined", Value: int64(10)},
					{Key: "executionStages", Value: bson.D{{Key: "stage", Value: "IXSCAN"}, {Key: "indexName", Value: "idx_1"}}},
				}},
			}},
			{Key: "shard02", Value: bson.D{
				{Key: "executionStats", Value: bson.D{
					{Key: "executionTimeMillis", Value: int64(28)},
					{Key: "nReturned", Value: int64(20)},
					{Key: "totalDocsExamined", Value: int64(20)},
					{Key: "executionStages", Value: bson.D{{Key: "stage", Value: "IXSCAN"}, {Key: "indexName", Value: "idx_1"}}},
				}},
			}},
		}},
	}
	rawSharded, _ := bson.Marshal(sharded)
	resSharded, err := ParseMongoExplainBSON(rawSharded, "app", "orders", "orders.find", "db.orders.find({})", "analyze")
	if err != nil {
		t.Fatalf("ParseMongoExplainBSON(sharded) failed: %v", err)
	}
	if resSharded.Fanout != 2 || len(resSharded.Root.Children) != 2 {
		t.Fatalf("unexpected sharded explain tree: fanout=%d children=%d", resSharded.Fanout, len(resSharded.Root.Children))
	}
}

func TestProfileMongoDocuments_PolymorphicAndSpaceSaving(t *testing.T) {
	dec, _ := bson.ParseDecimal128("499.00")
	var docs []bson.Raw
	for i := 0; i < 25; i++ {
		var amt any = dec
		if i == 0 {
			amt = "499.00" // polymorphic string outlier
		} else if i == 1 {
			amt = float64(99.5) // polymorphic double outlier
		}
		d := bson.D{
			{Key: "_id", Value: bson.NewObjectID()},
			{Key: "amount", Value: amt},
			{Key: "status", Value: fmt.Sprintf("S_%02d", i%22)},
			{Key: "items", Value: bson.A{bson.D{{Key: "sku", Value: fmt.Sprintf("SKU_%d", i%3)}}}},
			{Key: "createdAt", Value: bson.NewDateTimeFromTime(time.Date(2026, 12, 1+i%5, 0, 0, 0, 0, time.UTC))},
		}
		b, _ := bson.Marshal(d)
		docs = append(docs, bson.Raw(b))
	}

	rep := ProfileMongoDocuments(docs)
	if rep.SampleSize != 25 {
		t.Fatalf("expected sample size 25, got %d", rep.SampleSize)
	}
	if !strings.Contains(rep.DraftValidatorJSON, "$jsonSchema") {
		t.Fatalf("expected $jsonSchema draft, got %s", rep.DraftValidatorJSON)
	}

	var amountField, itemsSkuField, statusField *SchemaFieldProfile
	for i := range rep.Fields {
		switch rep.Fields[i].Path {
		case "amount":
			amountField = &rep.Fields[i]
		case "items[].sku":
			itemsSkuField = &rep.Fields[i]
		case "status":
			statusField = &rep.Fields[i]
		}
	}
	if amountField == nil || !amountField.Polymorphic {
		t.Fatalf("expected amount to be flagged Polymorphic=true, got %+v", amountField)
	}
	if itemsSkuField == nil || itemsSkuField.PresencePct != 100 {
		t.Fatalf("expected items[].sku path at 100%% presence, got %+v", itemsSkuField)
	}
	if statusField == nil || len(statusField.TopValues) > 20 {
		t.Fatalf("expected Space-Saving TopValues capped at 20, got %+v", statusField)
	}
}

func TestMongoIndexAndValidatorChangePlans(t *testing.T) {
	prof := driver.ConnectionProfile{ID: "c-mongo", Name: "prod-rs0", Dialect: driver.DialectMongoDB, Env: driver.EnvProd}
	drv := stubMongoProfileDriver{p: prof}

	hidePlan, err := PlanMongoIndexAction(drv, "app", "orders", "idx_legacy", "hide")
	if err != nil || hidePlan.Risk != RiskLow || !strings.Contains(hidePlan.CombinedScript, `hidden: true`) {
		t.Fatalf("unexpected hide plan: %+v err=%v", hidePlan, err)
	}
	dropPlan, err := PlanMongoIndexAction(drv, "app", "orders", "idx_legacy", "drop")
	if err != nil || dropPlan.Risk != RiskDestructive || dropPlan.ConfirmMode != "conn_and_object" {
		t.Fatalf("unexpected drop plan: %+v err=%v", dropPlan, err)
	}
	valPlan, err := PlanMongoValidator(drv, "app", "orders", `{"$jsonSchema":{"bsonType":"object"}}`, "moderate", "warn")
	if err != nil || !strings.Contains(valPlan.CombinedScript, "collMod") {
		t.Fatalf("unexpected validator plan: %+v err=%v", valPlan, err)
	}
}

type stubMongoProfileDriver struct {
	driver.DBDriver
	p driver.ConnectionProfile
}

func (s stubMongoProfileDriver) Dialect() driver.Dialect           { return driver.DialectMongoDB }
func (s stubMongoProfileDriver) Profile() driver.ConnectionProfile { return s.p }

func TestPlanMongoCreateIndexAndCollectionActions(t *testing.T) {
	prof := driver.ConnectionProfile{ID: "c-mongo", Name: "prod-rs0", Dialect: driver.DialectMongoDB, Env: driver.EnvProd}
	drv := stubMongoProfileDriver{p: prof}

	ttl := int64(86400)
	idxPlan, err := PlanMongoCreateIndexWithLocale(drv, "shop_mongo", "orders", MongoCreateIndexSpec{
		Keys: []MongoCreateIndexKey{
			{Field: "status", Direction: 1},
			{Field: "createdAt", Direction: -1},
		},
		Hidden:             true,
		Unique:             true,
		ExpireAfterSeconds: &ttl,
		PartialFilterEJSON: `{"status":"PAID"}`,
		CollationLocale:    "en",
		CollationStrength:  2,
	}, i18n.LocaleEN)
	if err != nil {
		t.Fatalf("PlanMongoCreateIndexWithLocale failed: %v", err)
	}
	if !strings.Contains(idxPlan.CombinedScript, "createIndex") || !strings.Contains(idxPlan.CombinedScript, "hidden: true") {
		t.Fatalf("unexpected createIndex script: %s", idxPlan.CombinedScript)
	}
	if len(idxPlan.Warnings) == 0 {
		t.Fatalf("expected TTL compound-key warning in idxPlan.Warnings")
	}

	clearPlan, err := PlanMongoCollectionActionWithLocale(drv, "shop_mongo", "orders", "clear", MongoCollectionActionParams{}, i18n.LocaleEN)
	if err != nil {
		t.Fatalf("clear action failed: %v", err)
	}
	if clearPlan.Risk != RiskDestructive || clearPlan.ConfirmMode != "conn_and_object" || !strings.Contains(clearPlan.CombinedScript, "deleteMany({})") {
		t.Fatalf("unexpected clear plan: %+v", clearPlan)
	}

	renamePlan, err := PlanMongoCollectionActionWithLocale(drv, "shop_mongo", "orders", "rename", MongoCollectionActionParams{TargetName: "orders_v2", DropTarget: true}, i18n.LocaleEN)
	if err != nil || !strings.Contains(renamePlan.CombinedScript, `renameCollection("orders_v2", true)`) {
		t.Fatalf("unexpected rename plan: %+v err=%v", renamePlan, err)
	}

	valPlan, err := PlanMongoCollectionActionWithLocale(drv, "shop_mongo", "orders", "validate", MongoCollectionActionParams{FullValidate: true}, i18n.LocaleEN)
	if err != nil || !strings.Contains(valPlan.CombinedScript, "validate({ full: true })") || valPlan.Risk != RiskRead {
		t.Fatalf("unexpected validate plan (expected RiskRead): %+v err=%v", valPlan, err)
	}

	// createView must reject injected/invalid pipeline and sanitize valid pipelines.
	if _, err := PlanMongoCollectionActionWithLocale(drv, "shop_mongo", "orders", "createView", MongoCollectionActionParams{
		TargetName:    "v_bad",
		PipelineEJSON: `[]); db.orders.drop(); //`,
	}, i18n.LocaleEN); err == nil {
		t.Fatalf("expected createView to reject injected pipeline string")
	}
	viewPlan, err := PlanMongoCollectionActionWithLocale(drv, "shop_mongo", "orders", "createView", MongoCollectionActionParams{
		TargetName:    "v_paid",
		PipelineEJSON: `[{"$match":{"status":"PAID"}}]`,
	}, i18n.LocaleEN)
	if err != nil || !strings.Contains(viewPlan.CombinedScript, `db.createView("v_paid", "orders",`) {
		t.Fatalf("unexpected valid createView plan: %+v err=%v", viewPlan, err)
	}
}

func TestMongoWatchManager_StopCleansSession(t *testing.T) {
	mgr := NewMongoWatchManager()
	sess := &mongoWatchSession{
		id:     "mwatch-test-1",
		status: "listening",
		subs:   make(map[chan MongoWatchBroadcast]struct{}),
	}
	mgr.mu.Lock()
	mgr.sessions[sess.id] = sess
	mgr.mu.Unlock()

	ch, _, err := mgr.Subscribe(sess.id)
	if err != nil {
		t.Fatalf("Subscribe failed: %v", err)
	}

	mgr.Stop(sess.id)

	mgr.mu.RLock()
	_, stillPresent := mgr.sessions[sess.id]
	mgr.mu.RUnlock()
	if stillPresent {
		t.Fatalf("expected Stop to remove watch session from mgr.sessions")
	}

	pollRes, err := mgr.Poll(sess.id, 0)
	if err != nil || pollRes.Status != "stopped" {
		t.Fatalf("expected stopped poll status after Stop, got %+v err=%v", pollRes, err)
	}

	// Drain final status broadcast and ensure subscriber channel is closed.
	for range ch {
	}
}

func testDbaBsonDMap(d bson.D) map[string]any {
	m := make(map[string]any, len(d))
	for _, el := range d {
		m[el.Key] = el.Value
	}
	return m
}

func TestReviewFixes_RenameCreateViewTtlAndWatch(t *testing.T) {
	prof := driver.ConnectionProfile{ID: "c-mongo", Name: "prod-rs0", Dialect: driver.DialectMongoDB, Env: driver.EnvProd}
	drv := stubMongoProfileDriver{p: prof}

	// 1. rename with DropTarget=true must be RiskDestructive with TargetObject=target and warning.
	renameDropPlan, err := PlanMongoCollectionActionWithLocale(drv, "shop", "orders_tmp", "rename", MongoCollectionActionParams{
		TargetName: "orders",
		DropTarget: true,
	}, i18n.LocaleEN)
	if err != nil {
		t.Fatalf("rename DropTarget plan failed: %v", err)
	}
	if renameDropPlan.Risk != RiskDestructive || renameDropPlan.TargetObject != "orders" || renameDropPlan.ConfirmMode != "conn_and_object" || len(renameDropPlan.Warnings) == 0 {
		t.Fatalf("unexpected rename DropTarget plan: %+v", renameDropPlan)
	}
	renameSafePlan, err := PlanMongoCollectionActionWithLocale(drv, "shop", "orders_tmp", "rename", MongoCollectionActionParams{
		TargetName: "orders_v2",
		DropTarget: false,
	}, i18n.LocaleEN)
	if err != nil || renameSafePlan.Risk != RiskHigh {
		t.Fatalf("expected non-dropTarget rename RiskHigh, got %+v err=%v", renameSafePlan, err)
	}

	// 2. createView preserves 64-bit NumberLong and Double(1.0) through goja re-parse.
	viewPlan, err := PlanMongoCollectionActionWithLocale(drv, "shop", "orders", "createView", MongoCollectionActionParams{
		TargetName:    "v_exact",
		PipelineEJSON: `[{"$match":{"userId":{"$numberLong":"1234567890123456789"},"ratio":{"$numberDouble":"1.0"}}}]`,
	}, i18n.LocaleEN)
	if err != nil {
		t.Fatalf("createView exact failed: %v", err)
	}
	parsedViewCmds, err := mongoql.ParseScript("shop", viewPlan.CombinedScript)
	if err != nil || len(parsedViewCmds) != 1 {
		t.Fatalf("ParseScript(createView) failed: %v (script=%s)", err, viewPlan.CombinedScript)
	}
	pipeVal, ok := testDbaBsonDMap(parsedViewCmds[0].Command)["pipeline"].(bson.A)
	if !ok || len(pipeVal) != 1 {
		t.Fatalf("unexpected parsed pipeline: %+v", parsedViewCmds[0].Command)
	}
	matchDoc := testDbaBsonDMap(testDbaBsonDMap(pipeVal[0].(bson.D))["$match"].(bson.D))
	if uid, ok := matchDoc["userId"].(int64); !ok || uid != int64(1234567890123456789) {
		t.Fatalf("expected exact int64 1234567890123456789, got %T %v", matchDoc["userId"], matchDoc["userId"])
	}
	if ratio, ok := matchDoc["ratio"].(float64); !ok || ratio != 1.0 {
		t.Fatalf("expected float64(1.0), got %T %v", matchDoc["ratio"], matchDoc["ratio"])
	}

	// 3. PlanMongoCreateIndex rejects negative TTL and warns on TTL=0.
	negTTL := int64(-1)
	if _, err := PlanMongoCreateIndexWithLocale(drv, "shop", "orders", MongoCreateIndexSpec{
		Keys:               []MongoCreateIndexKey{{Field: "createdAt", Direction: 1}},
		ExpireAfterSeconds: &negTTL,
	}, i18n.LocaleEN); err == nil {
		t.Fatalf("expected negative TTL to be rejected")
	}
	zeroTTL := int64(0)
	zeroPlan, err := PlanMongoCreateIndexWithLocale(drv, "shop", "orders", MongoCreateIndexSpec{
		Keys:               []MongoCreateIndexKey{{Field: "createdAt", Direction: 1}},
		ExpireAfterSeconds: &zeroTTL,
	}, i18n.LocaleEN)
	if err != nil || len(zeroPlan.Warnings) == 0 {
		t.Fatalf("expected zero TTL plan with warning, got %+v err=%v", zeroPlan, err)
	}

	// 4. buildChangeStreamPipeline preserves envelope dotted keys and qualifies nested $or/$and.
	pipeline, err := buildChangeStreamPipeline(MongoWatchRequest{
		OpTypes:          []string{"insert", "update"},
		MatchFilterEJSON: `{"documentKey._id":"abc","ns.coll":"orders","clusterTime":{"$timestamp":{"t":1,"i":1}},"$or":[{"status":"PAID"},{"amount":{"$gt":10}}]}`,
	}, i18n.LocaleEN)
	if err != nil || len(pipeline) != 2 {
		t.Fatalf("buildChangeStreamPipeline failed: len=%d err=%v", len(pipeline), err)
	}
	matchStage := testDbaBsonDMap(pipeline[1].(bson.D)[0].Value.(bson.D))
	if _, ok := matchStage["documentKey._id"]; !ok {
		t.Fatalf("documentKey._id was wrongly rewritten: %+v", matchStage)
	}
	if _, ok := matchStage["ns.coll"]; !ok {
		t.Fatalf("ns.coll was wrongly rewritten: %+v", matchStage)
	}
	if _, ok := matchStage["clusterTime"]; !ok {
		t.Fatalf("clusterTime was wrongly rewritten: %+v", matchStage)
	}
	orArr := matchStage["$or"].(bson.A)
	if _, ok := testDbaBsonDMap(orArr[0].(bson.D))["fullDocument.status"]; !ok {
		t.Fatalf("expected fullDocument.status inside $or, got %+v", orArr[0])
	}

	// 5. MongoWatchManager monotonic globalSeq across sessions & idle expiry reaper.
	mgr := NewMongoWatchManager()
	s1 := &mongoWatchSession{id: "w1", globalSeq: &mgr.globalSeq, status: "listening", subs: make(map[chan MongoWatchBroadcast]struct{})}
	s2 := &mongoWatchSession{id: "w2", globalSeq: &mgr.globalSeq, status: "listening", subs: make(map[chan MongoWatchBroadcast]struct{}), lastPollAt: time.Now().Add(-time.Hour)}
	s1.appendEvent(MongoWatchEvent{Summary: "a"})
	s2.appendEvent(MongoWatchEvent{Summary: "b"})
	if s1.seq != 1 || s2.seq != 2 {
		t.Fatalf("expected globally monotonic seq 1, 2 across sessions, got %d, %d", s1.seq, s2.seq)
	}
	mgr.mu.Lock()
	mgr.sessions[s2.id] = s2
	mgr.mu.Unlock()
	if !mgr.checkSessionIdleExpired(s2) {
		t.Fatalf("expected stale unpolled session to expire")
	}
	if s2.status != "stopped" {
		t.Fatalf("expected expired session status=stopped, got %q", s2.status)
	}
}

func TestRound2Fixes_DottedDropIndexAndLosslessValidatorPlan(t *testing.T) {
	prof := driver.ConnectionProfile{ID: "c-mongo", Name: "prod-rs0", Dialect: driver.DialectMongoDB, Env: driver.EnvProd}
	drv := stubMongoProfileDriver{p: prof}

	// 1. PlanMongoIndexActionWithLocale("drop") on dotted/hyphenated collection must quote getCollection().
	dropPlan, err := PlanMongoIndexActionWithLocale(drv, "shop", "fs.files", "files_id_1", "drop", i18n.LocaleEN)
	if err != nil {
		t.Fatalf("dropIndex plan failed: %v", err)
	}
	if !strings.Contains(dropPlan.CombinedScript, `db.getCollection("fs.files").dropIndex("files_id_1")`) {
		t.Fatalf("expected db.getCollection(\"fs.files\").dropIndex, got %q", dropPlan.CombinedScript)
	}
	parsedDrop, err := mongoql.ParseScript("shop", dropPlan.CombinedScript)
	if err != nil || len(parsedDrop) != 1 || parsedDrop[0].Collection != "fs.files" {
		t.Fatalf("ParseScript(dropIndex) failed: %+v err=%v", parsedDrop, err)
	}

	// 2. PlanMongoValidatorWithLocale must preserve >2^53 Int64 and Double(10.0) without type/precision loss.
	valPlan, err := PlanMongoValidatorWithLocale(
		drv,
		"shop",
		"orders-2024",
		`{"$jsonSchema":{"bsonType":"object","properties":{"bigId":{"$numberLong":"1234567890123456789"},"minScore":{"$numberDouble":"10.0"}}}}`,
		"strict",
		"error",
		i18n.LocaleEN,
	)
	if err != nil {
		t.Fatalf("PlanMongoValidatorWithLocale failed: %v", err)
	}
	parsedVal, err := mongoql.ParseScript("shop", valPlan.CombinedScript)
	if err != nil || len(parsedVal) != 1 {
		t.Fatalf("ParseScript(collMod validator) failed: %v (script=%s)", err, valPlan.CombinedScript)
	}
	cmdMap := testDbaBsonDMap(parsedVal[0].Command)
	valDoc := testDbaBsonDMap(cmdMap["validator"].(bson.D))
	schemaDoc := testDbaBsonDMap(valDoc["$jsonSchema"].(bson.D))
	propsDoc := testDbaBsonDMap(schemaDoc["properties"].(bson.D))
	if bigID, ok := propsDoc["bigId"].(int64); !ok || bigID != int64(1234567890123456789) {
		t.Fatalf("expected exact int64 1234567890123456789, got %T %v", propsDoc["bigId"], propsDoc["bigId"])
	}
	if minScore, ok := propsDoc["minScore"].(float64); !ok || minScore != 10.0 {
		t.Fatalf("expected float64(10.0), got %T %v", propsDoc["minScore"], propsDoc["minScore"])
	}
	if !strings.Contains(valPlan.CombinedScript, `NumberLong("1234567890123456789")`) ||
		!strings.Contains(valPlan.CombinedScript, `NumberDouble("10.0")`) {
		t.Fatalf("expected lossless literals in validator script, got %s", valPlan.CombinedScript)
	}
}
