package store

import (
	"context"
	"testing"

	"github.com/haloka/TableFold/internal/driver"
)

func TestObjectInspectorCacheLifecycle(t *testing.T) {
	ctx := context.Background()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open memory store: %v", err)
	}
	defer st.Close()

	if err := st.SaveConnection(ctx, driver.ConnectionProfile{
		ID:            "c1",
		Name:          "test-conn",
		Dialect:       driver.DialectSQLite,
		Host:          "localhost",
		Port:          0,
		User:          "",
		CredentialRef: "",
	}); err != nil {
		t.Fatalf("SaveConnection: %v", err)
	}

	// Miss initially
	entry, err := st.GetObjectInspectorCache(ctx, "c1", "main", "orders")
	if err != nil {
		t.Fatalf("GetObjectInspectorCache miss: %v", err)
	}
	if entry != nil {
		t.Fatalf("expected nil cache entry on miss, got %+v", entry)
	}

	// Save and fetch
	if err := st.SaveObjectInspectorCache(ctx, "c1", "main", "orders", "fp-1", `{"table":"orders"}`); err != nil {
		t.Fatalf("SaveObjectInspectorCache: %v", err)
	}
	entry, err = st.GetObjectInspectorCache(ctx, "c1", "main", "orders")
	if err != nil {
		t.Fatalf("GetObjectInspectorCache hit: %v", err)
	}
	if entry == nil || entry.Fingerprint != "fp-1" || entry.DetailJSON != `{"table":"orders"}` || entry.UpdatedAt == "" {
		t.Fatalf("unexpected cache entry: %+v", entry)
	}

	// Upsert updates fingerprint & JSON
	if err := st.SaveObjectInspectorCache(ctx, "c1", "main", "orders", "fp-2", `{"table":"orders","v":2}`); err != nil {
		t.Fatalf("SaveObjectInspectorCache upsert: %v", err)
	}
	entry, err = st.GetObjectInspectorCache(ctx, "c1", "main", "orders")
	if err != nil || entry == nil || entry.Fingerprint != "fp-2" || entry.DetailJSON != `{"table":"orders","v":2}` {
		t.Fatalf("unexpected upserted entry: %+v err=%v", entry, err)
	}

	// FindSchemaTemplateByTable fallback
	if err := st.SaveSchemaTemplate(ctx, "c1", "main", "@orders", &driver.TableDetail{
		Schema: "main",
		Table:  "orders_0001",
		Columns: []driver.ColumnMeta{
			{Name: "id", Type: "INTEGER", PrimaryKey: true},
		},
	}); err != nil {
		t.Fatalf("SaveSchemaTemplate: %v", err)
	}
	td, updatedAt, err := st.FindSchemaTemplateByTable(ctx, "c1", "main", "orders_0001")
	if err != nil || td == nil || td.Table != "orders_0001" || updatedAt == "" {
		t.Fatalf("FindSchemaTemplateByTable by template_table: td=%+v updatedAt=%q err=%v", td, updatedAt, err)
	}
	td2, _, err := st.FindSchemaTemplateByTable(ctx, "c1", "main", "@orders")
	if err != nil || td2 == nil || td2.Table != "orders_0001" {
		t.Fatalf("FindSchemaTemplateByTable by group_key: td=%+v err=%v", td2, err)
	}

	// DeleteConnection cleans up object_inspector_cache
	if err := st.DeleteConnection(ctx, "c1"); err != nil {
		t.Fatalf("DeleteConnection: %v", err)
	}
	entry, err = st.GetObjectInspectorCache(ctx, "c1", "main", "orders")
	if err != nil || entry != nil {
		t.Fatalf("expected cache cleanup after DeleteConnection, got entry=%+v err=%v", entry, err)
	}
}
