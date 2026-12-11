package dba

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/haloka/TableFold/internal/driver"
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
