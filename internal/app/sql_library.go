package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/haloka/TableFold/internal/i18n"
	"github.com/haloka/TableFold/internal/store"
)

const maxLocalSQLFileBytes = 20 * 1024 * 1024

// LocalSQLFile represents a local SQL/script file opened or saved via the desktop file dialog.
type LocalSQLFile struct {
	Path    string `json:"path"`
	Name    string `json:"name"`
	Content string `json:"content"`
}

// SaveLocalSQLFileRequest saves editor text to an approved local path or prompts via SaveFileDialog.
type SaveLocalSQLFileRequest struct {
	Path          string `json:"path,omitempty"`
	SuggestedName string `json:"suggestedName,omitempty"`
	Content       string `json:"content"`
	ForceSaveAs   bool   `json:"forceSaveAs,omitempty"`
}

// SetSQLFileDialogs registers native desktop file dialog hooks from main.go without importing Wails into internal/app.
func (s *TableFoldService) SetSQLFileDialogs(openFn func(title string) (string, error), saveFn func(title, defaultName string) (string, error)) {
	s.fileDialogMu.Lock()
	defer s.fileDialogMu.Unlock()
	s.openSQLDialog = openFn
	s.saveSQLDialog = saveFn
}

func (s *TableFoldService) ListSavedQueries() ([]store.SavedQueryRecord, error) {
	return s.ListSavedQueriesCtx(context.Background())
}

func (s *TableFoldService) ListSavedQueriesCtx(ctx context.Context) ([]store.SavedQueryRecord, error) {
	return s.store.ListSavedQueries(s.localeCtx(ctx))
}

func (s *TableFoldService) SaveQuery(req store.SavedQueryRecord) (store.SavedQueryRecord, error) {
	return s.SaveQueryCtx(context.Background(), req)
}

func (s *TableFoldService) SaveQueryCtx(ctx context.Context, req store.SavedQueryRecord) (store.SavedQueryRecord, error) {
	ctx = s.localeCtx(ctx)
	if strings.TrimSpace(req.Title) == "" {
		return store.SavedQueryRecord{}, fmt.Errorf("%s", i18n.T(ctx, "app.saved_query_title_required"))
	}
	return s.store.UpsertSavedQuery(ctx, req)
}

func (s *TableFoldService) DeleteSavedQuery(id string) error {
	return s.DeleteSavedQueryCtx(context.Background(), id)
}

func (s *TableFoldService) DeleteSavedQueryCtx(ctx context.Context, id string) error {
	return s.store.DeleteSavedQuery(s.localeCtx(ctx), id)
}

func (s *TableFoldService) ListSnippets() ([]store.SnippetRecord, error) {
	return s.ListSnippetsCtx(context.Background())
}

func (s *TableFoldService) ListSnippetsCtx(ctx context.Context) ([]store.SnippetRecord, error) {
	return s.store.ListSnippets(s.localeCtx(ctx))
}

func (s *TableFoldService) SaveSnippet(req store.SnippetRecord) (store.SnippetRecord, error) {
	return s.SaveSnippetCtx(context.Background(), req)
}

func (s *TableFoldService) SaveSnippetCtx(ctx context.Context, req store.SnippetRecord) (store.SnippetRecord, error) {
	ctx = s.localeCtx(ctx)
	if strings.TrimSpace(req.Title) == "" || strings.TrimSpace(req.Body) == "" {
		return store.SnippetRecord{}, fmt.Errorf("%s", i18n.T(ctx, "app.snippet_title_body_required"))
	}
	return s.store.UpsertSnippet(ctx, req)
}

func (s *TableFoldService) DeleteSnippet(id string) error {
	return s.DeleteSnippetCtx(context.Background(), id)
}

func (s *TableFoldService) DeleteSnippetCtx(ctx context.Context, id string) error {
	return s.store.DeleteSnippet(s.localeCtx(ctx), id)
}

func (s *TableFoldService) OpenLocalSQLFile(title string) (*LocalSQLFile, error) {
	return s.OpenLocalSQLFileCtx(context.Background(), title)
}

func (s *TableFoldService) OpenLocalSQLFileCtx(ctx context.Context, title string) (*LocalSQLFile, error) {
	ctx = s.localeCtx(ctx)
	s.fileDialogMu.Lock()
	openFn := s.openSQLDialog
	s.fileDialogMu.Unlock()
	if openFn == nil {
		return nil, fmt.Errorf("%s", i18n.T(ctx, "app.file_dialog_unavailable"))
	}
	chosen, err := openFn(title)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(chosen) == "" {
		return nil, nil
	}
	clean := filepath.Clean(chosen)
	info, err := os.Stat(clean)
	if err != nil {
		return nil, err
	}
	if info.Size() > maxLocalSQLFileBytes {
		mb := (info.Size() + 1024*1024 - 1) / (1024 * 1024)
		return nil, fmt.Errorf("%s", i18n.T(ctx, "app.sql_file_too_large", mb))
	}
	raw, err := os.ReadFile(clean)
	if err != nil {
		return nil, err
	}
	s.fileDialogMu.Lock()
	if s.approvedSQLPaths == nil {
		s.approvedSQLPaths = map[string]bool{}
	}
	s.approvedSQLPaths[clean] = true
	s.fileDialogMu.Unlock()
	return &LocalSQLFile{
		Path:    clean,
		Name:    filepath.Base(clean),
		Content: strings.TrimPrefix(string(raw), "\uFEFF"),
	}, nil
}

func (s *TableFoldService) SaveLocalSQLFile(req SaveLocalSQLFileRequest) (*LocalSQLFile, error) {
	return s.SaveLocalSQLFileCtx(context.Background(), req)
}

func (s *TableFoldService) SaveLocalSQLFileCtx(ctx context.Context, req SaveLocalSQLFileRequest) (*LocalSQLFile, error) {
	ctx = s.localeCtx(ctx)
	var target string
	if !req.ForceSaveAs && strings.TrimSpace(req.Path) != "" {
		clean := filepath.Clean(req.Path)
		s.fileDialogMu.Lock()
		approved := s.approvedSQLPaths[clean]
		s.fileDialogMu.Unlock()
		if approved {
			target = clean
		}
	}
	if target == "" {
		s.fileDialogMu.Lock()
		saveFn := s.saveSQLDialog
		s.fileDialogMu.Unlock()
		if saveFn == nil {
			return nil, fmt.Errorf("%s", i18n.T(ctx, "app.file_dialog_unavailable"))
		}
		defaultName := strings.TrimSpace(req.SuggestedName)
		if defaultName == "" {
			defaultName = "query.sql"
		}
		chosen, err := saveFn("", defaultName)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(chosen) == "" {
			return nil, nil
		}
		target = filepath.Clean(chosen)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(target, []byte(req.Content), 0o644); err != nil {
		return nil, err
	}
	s.fileDialogMu.Lock()
	if s.approvedSQLPaths == nil {
		s.approvedSQLPaths = map[string]bool{}
	}
	s.approvedSQLPaths[target] = true
	s.fileDialogMu.Unlock()
	return &LocalSQLFile{
		Path:    target,
		Name:    filepath.Base(target),
		Content: req.Content,
	}, nil
}
