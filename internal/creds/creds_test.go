package creds

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFileVaultStoreRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "vault.enc")

	v, err := NewFileVaultStore(path, "super-secret-master-key")
	if err != nil {
		t.Fatalf("NewFileVaultStore failed: %v", err)
	}
	if _, err := v.Get("conn-1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
	if err := v.Set("conn-1", "p@ssword#123"); err != nil {
		t.Fatalf("Set failed: %v", err)
	}
	got, err := v.Get("conn-1")
	if err != nil || got != "p@ssword#123" {
		t.Fatalf("Get mismatch: got=%q err=%v", got, err)
	}

	// Wrong master key must fail to decrypt.
	wrong, _ := NewFileVaultStore(path, "wrong-key")
	if _, err := wrong.Get("conn-1"); err == nil {
		t.Fatalf("expected decrypt error with wrong key")
	}

	if err := v.Delete("conn-1"); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	if _, err := v.Get("conn-1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
}

func TestNewDefaultStoreDoesNotOverwriteExistingKey(t *testing.T) {
	t.Setenv("TABLEFOLD_MASTER_KEY", "")
	dir := t.TempDir()
	keyPath := filepath.Join(dir, ".vault.key")

	// Corrupted/short key file must return an error and NOT be overwritten.
	if err := os.WriteFile(keyPath, []byte("short"), 0o600); err != nil {
		t.Fatalf("write corrupt key: %v", err)
	}
	if _, err := NewDefaultStore(dir, false); err == nil || !strings.Contains(err.Error(), "too short") {
		t.Fatalf("expected short-key error, got %v", err)
	}
	raw, err := os.ReadFile(keyPath)
	if err != nil || string(raw) != "short" {
		t.Fatalf("corrupt .vault.key must not be overwritten, got=%q err=%v", string(raw), err)
	}

	// Non-existent key file is created once and reused on subsequent calls.
	dir2 := t.TempDir()
	st, err := NewDefaultStore(dir2, false)
	if err != nil {
		t.Fatalf("NewDefaultStore create failed: %v", err)
	}
	if err := st.Set("k1", "val1"); err != nil {
		t.Fatalf("Set failed: %v", err)
	}
	createdKey, err := os.ReadFile(filepath.Join(dir2, ".vault.key"))
	if err != nil {
		t.Fatalf("read generated key: %v", err)
	}
	st2, err := NewDefaultStore(dir2, false)
	if err != nil {
		t.Fatalf("reopen NewDefaultStore failed: %v", err)
	}
	got, err := st2.Get("k1")
	if err != nil || got != "val1" {
		t.Fatalf("reopen secret mismatch: got=%q err=%v", got, err)
	}
	afterKey, _ := os.ReadFile(filepath.Join(dir2, ".vault.key"))
	if string(afterKey) != string(createdKey) {
		t.Fatalf("key was unexpectedly regenerated")
	}
}
