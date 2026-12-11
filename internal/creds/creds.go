package creds

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/zalando/go-keyring"
	"golang.org/x/crypto/argon2"
)

const keyringService = "TableFold"

// ErrNotFound indicates no credential exists for the given key.
var ErrNotFound = errors.New("credential not found")

// Store abstracts secret persistence across desktop keychains and headless encrypted vaults.
type Store interface {
	Set(key, secret string) error
	Get(key string) (string, error)
	Delete(key string) error
	Backend() string
}

// KeyringStore persists credentials in macOS Keychain / Windows Credential Manager / Linux Secret Service.
type KeyringStore struct{}

func (KeyringStore) Backend() string { return "os-keyring" }

func (KeyringStore) Set(key, secret string) error {
	return keyring.Set(keyringService, key, secret)
}

func (KeyringStore) Get(key string) (string, error) {
	v, err := keyring.Get(keyringService, key)
	if errors.Is(err, keyring.ErrNotFound) {
		return "", ErrNotFound
	}
	return v, err
}

func (KeyringStore) Delete(key string) error {
	err := keyring.Delete(keyringService, key)
	if errors.Is(err, keyring.ErrNotFound) {
		return nil
	}
	return err
}

// FileVaultStore encrypts credentials at rest using Argon2id + AES-256-GCM for headless / Docker modes.
type FileVaultStore struct {
	mu        sync.Mutex
	path      string
	masterKey string
}

type vaultEnvelope struct {
	Version    int    `json:"v"`
	Salt       string `json:"salt"`
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ct"`
}

// NewFileVaultStore creates an encrypted file vault at path using masterKey.
func NewFileVaultStore(path, masterKey string) (*FileVaultStore, error) {
	if masterKey == "" {
		return nil, errors.New("masterKey must not be empty")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	return &FileVaultStore{path: path, masterKey: masterKey}, nil
}

func (v *FileVaultStore) Backend() string { return "file-vault" }

func (v *FileVaultStore) Set(key, secret string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	m, err := v.loadLocked()
	if err != nil {
		return err
	}
	m[key] = secret
	return v.saveLocked(m)
}

func (v *FileVaultStore) Get(key string) (string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	m, err := v.loadLocked()
	if err != nil {
		return "", err
	}
	val, ok := m[key]
	if !ok {
		return "", ErrNotFound
	}
	return val, nil
}

func (v *FileVaultStore) Delete(key string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	m, err := v.loadLocked()
	if err != nil {
		return err
	}
	delete(m, key)
	return v.saveLocked(m)
}

func (v *FileVaultStore) loadLocked() (map[string]string, error) {
	raw, err := os.ReadFile(v.path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	var env vaultEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("corrupt vault file: %w", err)
	}
	salt, err := base64.StdEncoding.DecodeString(env.Salt)
	if err != nil {
		return nil, err
	}
	nonce, err := base64.StdEncoding.DecodeString(env.Nonce)
	if err != nil {
		return nil, err
	}
	ct, err := base64.StdEncoding.DecodeString(env.Ciphertext)
	if err != nil {
		return nil, err
	}
	aesKey := argon2.IDKey([]byte(v.masterKey), salt, 1, 32*1024, 2, 32)
	block, err := aes.NewCipher(aesKey)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plain, err := gcm.Open(nil, nonce, ct, nil)
	if err != nil {
		return nil, fmt.Errorf("decrypt vault failed (check TABLEFOLD_MASTER_KEY): %w", err)
	}
	m := map[string]string{}
	if err := json.Unmarshal(plain, &m); err != nil {
		return nil, err
	}
	return m, nil
}

func (v *FileVaultStore) saveLocked(m map[string]string) error {
	plain, err := json.Marshal(m)
	if err != nil {
		return err
	}
	salt := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		return err
	}
	aesKey := argon2.IDKey([]byte(v.masterKey), salt, 1, 32*1024, 2, 32)
	block, err := aes.NewCipher(aesKey)
	if err != nil {
		return err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return err
	}
	ct := gcm.Seal(nil, nonce, plain, nil)
	env := vaultEnvelope{
		Version:    1,
		Salt:       base64.StdEncoding.EncodeToString(salt),
		Nonce:      base64.StdEncoding.EncodeToString(nonce),
		Ciphertext: base64.StdEncoding.EncodeToString(ct),
	}
	out, err := json.Marshal(env)
	if err != nil {
		return err
	}
	tmp := v.path + ".tmp"
	if err := os.WriteFile(tmp, out, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, v.path)
}

// MemoryStore is an in-memory credential store intended for tests.
type MemoryStore struct {
	mu   sync.RWMutex
	data map[string]string
}

func NewMemoryStore() *MemoryStore { return &MemoryStore{data: map[string]string{}} }
func (*MemoryStore) Backend() string { return "memory" }

func (m *MemoryStore) Set(k, v string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data[k] = v
	return nil
}

func (m *MemoryStore) Get(k string) (string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	v, ok := m.data[k]
	if !ok {
		return "", ErrNotFound
	}
	return v, nil
}

func (m *MemoryStore) Delete(k string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.data, k)
	return nil
}

// NewDefaultStore selects OS keyring in desktop mode when available, or FileVaultStore in headless/server mode.
func NewDefaultStore(dataDir string, preferKeyring bool) (Store, error) {
	if preferKeyring && os.Getenv("TABLEFOLD_MASTER_KEY") == "" {
		ks := KeyringStore{}
		if _, err := ks.Get("__tablefold_probe__"); err == nil || errors.Is(err, ErrNotFound) {
			return ks, nil
		}
	}

	masterKey := os.Getenv("TABLEFOLD_MASTER_KEY")
	if masterKey == "" {
		keyPath := filepath.Join(dataDir, ".vault.key")
		raw, err := os.ReadFile(keyPath)
		switch {
		case err == nil:
			trimmed := strings.TrimSpace(string(raw))
			if len(trimmed) < 16 {
				return nil, fmt.Errorf("invalid vault key file %q: key too short", keyPath)
			}
			masterKey = trimmed
		case !errors.Is(err, os.ErrNotExist):
			return nil, fmt.Errorf("read vault key %q: %w", keyPath, err)
		default:
			if err := os.MkdirAll(dataDir, 0o700); err != nil {
				return nil, err
			}
			buf := make([]byte, 32)
			if _, err := io.ReadFull(rand.Reader, buf); err != nil {
				return nil, err
			}
			masterKey = base64.StdEncoding.EncodeToString(buf)
			f, err := os.OpenFile(keyPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if err != nil {
				return nil, fmt.Errorf("create vault key %q: %w", keyPath, err)
			}
			_, werr := f.WriteString(masterKey)
			cerr := f.Close()
			if werr != nil {
				return nil, fmt.Errorf("write vault key %q: %w", keyPath, werr)
			}
			if cerr != nil {
				return nil, fmt.Errorf("close vault key %q: %w", keyPath, cerr)
			}
		}
	}
	return NewFileVaultStore(filepath.Join(dataDir, "vault.enc"), masterKey)
}
