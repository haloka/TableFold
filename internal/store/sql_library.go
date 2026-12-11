package store

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"time"
)

var libIDSeq atomic.Uint64

func nextLibraryID(prefix string) string {
	return fmt.Sprintf("%s-%d-%d", prefix, time.Now().UnixNano(), libIDSeq.Add(1))
}

// SavedQueryRecord stores a user-saved query in the SQLite workspace library.
type SavedQueryRecord struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Dialect     string `json:"dialect"`
	ConnID      string `json:"connId"`
	DB          string `json:"db"`
	SQL         string `json:"sql"`
	Pinned      bool   `json:"pinned"`
	ViewMode    string `json:"viewMode"`
	CreatedAt   string `json:"createdAt"`
	UpdatedAt   string `json:"updatedAt"`
}

// SnippetRecord stores a user-created snippet or an override for a built-in template.
type SnippetRecord struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Dialect     string `json:"dialect"`
	Tags        string `json:"tags"`
	Body        string `json:"body"`
	CreatedAt   string `json:"createdAt"`
	UpdatedAt   string `json:"updatedAt"`
}

// ListSavedQueries returns all saved queries ordered by pinned status and recency.
func (s *Store) ListSavedQueries(ctx context.Context) ([]SavedQueryRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, title, description, dialect, conn_id, db_name, sql_text, pinned, view_mode,
		       COALESCE(CAST(created_at AS TEXT), ''), COALESCE(CAST(updated_at AS TEXT), '')
		FROM saved_queries
		ORDER BY pinned DESC, updated_at DESC, id DESC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]SavedQueryRecord, 0)
	for rows.Next() {
		var r SavedQueryRecord
		var pinned int
		if err := rows.Scan(&r.ID, &r.Title, &r.Description, &r.Dialect, &r.ConnID, &r.DB, &r.SQL, &pinned, &r.ViewMode, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		r.Pinned = pinned != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

// UpsertSavedQuery creates or updates a saved query and returns the persisted record.
func (s *Store) UpsertSavedQuery(ctx context.Context, r SavedQueryRecord) (SavedQueryRecord, error) {
	r.Title = strings.TrimSpace(r.Title)
	if r.Title == "" {
		return SavedQueryRecord{}, fmt.Errorf("saved query title is required")
	}
	r.ID = strings.TrimSpace(r.ID)
	if r.ID == "" {
		r.ID = nextLibraryID("sq")
	}
	if strings.TrimSpace(r.Dialect) == "" {
		r.Dialect = "mysql"
	}
	switch strings.ToLower(strings.TrimSpace(r.ViewMode)) {
	case "structured":
		r.ViewMode = "structured"
	case "console":
		r.ViewMode = "console"
	default:
		r.ViewMode = ""
	}
	pinnedInt := 0
	if r.Pinned {
		pinnedInt = 1
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO saved_queries (id, title, description, dialect, conn_id, db_name, sql_text, pinned, view_mode)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			title = excluded.title,
			description = excluded.description,
			dialect = excluded.dialect,
			conn_id = excluded.conn_id,
			db_name = excluded.db_name,
			sql_text = excluded.sql_text,
			pinned = excluded.pinned,
			view_mode = excluded.view_mode,
			updated_at = CURRENT_TIMESTAMP
	`, r.ID, r.Title, r.Description, r.Dialect, r.ConnID, r.DB, r.SQL, pinnedInt, r.ViewMode)
	if err != nil {
		return SavedQueryRecord{}, err
	}
	var saved SavedQueryRecord
	var pinnedOut int
	err = s.db.QueryRowContext(ctx, `
		SELECT id, title, description, dialect, conn_id, db_name, sql_text, pinned, view_mode,
		       COALESCE(CAST(created_at AS TEXT), ''), COALESCE(CAST(updated_at AS TEXT), '')
		FROM saved_queries
		WHERE id = ?
	`, r.ID).Scan(&saved.ID, &saved.Title, &saved.Description, &saved.Dialect, &saved.ConnID, &saved.DB, &saved.SQL, &pinnedOut, &saved.ViewMode, &saved.CreatedAt, &saved.UpdatedAt)
	if err != nil {
		return SavedQueryRecord{}, err
	}
	saved.Pinned = pinnedOut != 0
	return saved, nil
}

// DeleteSavedQuery deletes a saved query by ID.
func (s *Store) DeleteSavedQuery(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM saved_queries WHERE id = ?`, id)
	return err
}

// ListSnippets returns all custom snippets and built-in snippet overrides.
func (s *Store) ListSnippets(ctx context.Context) ([]SnippetRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, title, description, dialect, tags, body,
		       COALESCE(CAST(created_at AS TEXT), ''), COALESCE(CAST(updated_at AS TEXT), '')
		FROM sql_snippets
		ORDER BY updated_at DESC, id DESC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]SnippetRecord, 0)
	for rows.Next() {
		var r SnippetRecord
		if err := rows.Scan(&r.ID, &r.Title, &r.Description, &r.Dialect, &r.Tags, &r.Body, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// UpsertSnippet creates or updates a custom snippet or built-in override ("builtin:<id>").
func (s *Store) UpsertSnippet(ctx context.Context, r SnippetRecord) (SnippetRecord, error) {
	r.Title = strings.TrimSpace(r.Title)
	if r.Title == "" || strings.TrimSpace(r.Body) == "" {
		return SnippetRecord{}, fmt.Errorf("snippet title and body are required")
	}
	r.ID = strings.TrimSpace(r.ID)
	if r.ID == "" {
		r.ID = nextLibraryID("snip")
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO sql_snippets (id, title, description, dialect, tags, body)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			title = excluded.title,
			description = excluded.description,
			dialect = excluded.dialect,
			tags = excluded.tags,
			body = excluded.body,
			updated_at = CURRENT_TIMESTAMP
	`, r.ID, r.Title, r.Description, strings.TrimSpace(r.Dialect), strings.TrimSpace(r.Tags), r.Body)
	if err != nil {
		return SnippetRecord{}, err
	}
	var saved SnippetRecord
	err = s.db.QueryRowContext(ctx, `
		SELECT id, title, description, dialect, tags, body,
		       COALESCE(CAST(created_at AS TEXT), ''), COALESCE(CAST(updated_at AS TEXT), '')
		FROM sql_snippets
		WHERE id = ?
	`, r.ID).Scan(&saved.ID, &saved.Title, &saved.Description, &saved.Dialect, &saved.Tags, &saved.Body, &saved.CreatedAt, &saved.UpdatedAt)
	if err != nil {
		return SnippetRecord{}, err
	}
	return saved, nil
}

// DeleteSnippet deletes a snippet or built-in override by ID.
func (s *Store) DeleteSnippet(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM sql_snippets WHERE id = ?`, id)
	return err
}
