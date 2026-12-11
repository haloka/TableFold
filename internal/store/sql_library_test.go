package store

import (
	"context"
	"testing"
)

func TestSavedQueriesAndSnippetsCRUD(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	// Empty lists should be non-nil slices.
	sqList, err := st.ListSavedQueries(ctx)
	if err != nil || sqList == nil || len(sqList) != 0 {
		t.Fatalf("expected empty non-nil saved queries list, got %v err=%v", sqList, err)
	}
	snipList, err := st.ListSnippets(ctx)
	if err != nil || snipList == nil || len(snipList) != 0 {
		t.Fatalf("expected empty non-nil snippets list, got %v err=%v", snipList, err)
	}

	// Create saved queries and check pinned ordering + ViewMode normalization.
	q1, err := st.UpsertSavedQuery(ctx, SavedQueryRecord{
		Title:       "Unpinned Query",
		Description: "First query",
		Dialect:     "mysql",
		ConnID:      "c1",
		DB:          "app_db",
		SQL:         "SELECT 1;",
		Pinned:      false,
		ViewMode:    "INVALID",
	})
	if err != nil {
		t.Fatalf("upsert q1: %v", err)
	}
	if q1.ID == "" || q1.CreatedAt == "" || q1.UpdatedAt == "" {
		t.Fatalf("expected generated ID and timestamps, got %+v", q1)
	}
	if q1.ViewMode != "" {
		t.Fatalf("expected invalid viewMode normalized to empty, got %q", q1.ViewMode)
	}

	q2, err := st.UpsertSavedQuery(ctx, SavedQueryRecord{
		Title:    "Pinned Query",
		Dialect:  "redis",
		ConnID:   "c2",
		DB:       "db0",
		SQL:      "GET foo",
		Pinned:   true,
		ViewMode: "Structured",
	})
	if err != nil {
		t.Fatalf("upsert q2: %v", err)
	}
	if q2.ViewMode != "structured" {
		t.Fatalf("expected normalized viewMode 'structured', got %q", q2.ViewMode)
	}

	// Update q1 preserving created_at and updating fields.
	q1Updated, err := st.UpsertSavedQuery(ctx, SavedQueryRecord{
		ID:          q1.ID,
		Title:       "Updated Query",
		Description: "Edited",
		Dialect:     "mysql",
		ConnID:      "c1",
		DB:          "lottery_credit",
		SQL:         "SELECT * FROM orders LIMIT 10;",
		Pinned:      false,
		ViewMode:    "console",
	})
	if err != nil {
		t.Fatalf("update q1: %v", err)
	}
	if q1Updated.CreatedAt != q1.CreatedAt || q1Updated.Title != "Updated Query" || q1Updated.DB != "lottery_credit" || q1Updated.ViewMode != "console" {
		t.Fatalf("unexpected updated query: %+v (orig created=%s)", q1Updated, q1.CreatedAt)
	}

	if err := st.ensureMigrations(); err != nil {
		t.Fatalf("ensureMigrations should be idempotent: %v", err)
	}

	sqList, err = st.ListSavedQueries(ctx)
	if err != nil || len(sqList) != 2 {
		t.Fatalf("expected 2 saved queries, got %d err=%v", len(sqList), err)
	}
	if sqList[0].ID != q2.ID || !sqList[0].Pinned {
		t.Fatalf("expected pinned query first, got %+v", sqList)
	}

	if err := st.DeleteSavedQuery(ctx, q1.ID); err != nil {
		t.Fatalf("delete q1: %v", err)
	}
	sqList, _ = st.ListSavedQueries(ctx)
	if len(sqList) != 1 || sqList[0].ID != q2.ID {
		t.Fatalf("expected only q2 remaining, got %+v", sqList)
	}

	// Snippets: custom + builtin override ID.
	s1, err := st.UpsertSnippet(ctx, SnippetRecord{
		Title:       "Custom Slow Check",
		Description: "Find long running transactions",
		Dialect:     "mysql",
		Tags:        "dba,slow",
		Body:        "SELECT * FROM information_schema.innodb_trx;",
	})
	if err != nil {
		t.Fatalf("upsert s1: %v", err)
	}
	sBuiltin, err := st.UpsertSnippet(ctx, SnippetRecord{
		ID:          "builtin:shard-select",
		Title:       "Custom Shard Template",
		Description: "Overridden builtin",
		Dialect:     "mysql",
		Tags:        "shard",
		Body:        "/*+ SHARD(room_id=60301) */ SELECT * FROM @roomcard_member_bet_detail_log;",
	})
	if err != nil {
		t.Fatalf("upsert builtin override: %v", err)
	}
	if sBuiltin.ID != "builtin:shard-select" {
		t.Fatalf("expected builtin:shard-select ID, got %q", sBuiltin.ID)
	}

	snipList, err = st.ListSnippets(ctx)
	if err != nil || len(snipList) != 2 {
		t.Fatalf("expected 2 snippets, got %d err=%v", len(snipList), err)
	}

	if err := st.DeleteSnippet(ctx, s1.ID); err != nil {
		t.Fatalf("delete s1: %v", err)
	}
	snipList, _ = st.ListSnippets(ctx)
	if len(snipList) != 1 || snipList[0].ID != "builtin:shard-select" {
		t.Fatalf("expected builtin override remaining, got %+v", snipList)
	}
}

func TestMigrateLegacySavedQueriesViewMode(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	if _, err := st.db.ExecContext(ctx, `DROP TABLE saved_queries`); err != nil {
		t.Fatalf("drop saved_queries: %v", err)
	}
	if _, err := st.db.ExecContext(ctx, `
		CREATE TABLE saved_queries (
			id TEXT PRIMARY KEY,
			title TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '',
			dialect TEXT NOT NULL DEFAULT 'mysql',
			conn_id TEXT NOT NULL DEFAULT '',
			db_name TEXT NOT NULL DEFAULT '',
			sql_text TEXT NOT NULL,
			pinned INTEGER NOT NULL DEFAULT 0,
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		)
	`); err != nil {
		t.Fatalf("recreate legacy saved_queries: %v", err)
	}
	if _, err := st.db.ExecContext(ctx, `
		INSERT INTO saved_queries (id, title, dialect, conn_id, db_name, sql_text, pinned)
		VALUES ('sq-legacy-1', 'Legacy Redis Key', 'redis', 'r1', 'db0', 'GET legacy:key', 1)
	`); err != nil {
		t.Fatalf("insert legacy row: %v", err)
	}

	if err := st.migrateSavedQueriesViewMode(); err != nil {
		t.Fatalf("migrateSavedQueriesViewMode failed: %v", err)
	}

	list, err := st.ListSavedQueries(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("expected 1 legacy saved query, got %+v err=%v", list, err)
	}
	if list[0].ID != "sq-legacy-1" || list[0].ViewMode != "" || !list[0].Pinned {
		t.Fatalf("unexpected migrated row: %+v", list[0])
	}

	updated, err := st.UpsertSavedQuery(ctx, SavedQueryRecord{
		ID:       list[0].ID,
		Title:    list[0].Title,
		Dialect:  list[0].Dialect,
		ConnID:   list[0].ConnID,
		DB:       list[0].DB,
		SQL:      list[0].SQL,
		Pinned:   list[0].Pinned,
		ViewMode: "structured",
	})
	if err != nil || updated.ViewMode != "structured" {
		t.Fatalf("expected UpsertSavedQuery after migration to persist viewMode=structured, got %+v err=%v", updated, err)
	}
}
