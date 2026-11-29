// Package credential stores credentials of users and projects (provider API keys and
// subscription tokens, M15 #142) encrypted at rest and resolves which one applies to a session.
//
// The values are encrypted with AES-256-GCM. The keys are in data_dir/credentials.key (0600,
// one "<id> <base64>" line per key, the first is the current one); every row names the key it
// was encrypted with, so a key rotation that is interrupted loses nothing. The additional data
// of the encryption is owner and name, so a ciphertext can't be moved to another owner.
package credential

import (
	"bufio"
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/DavidW475/ade/internal/apperr"
	"github.com/DavidW475/ade/internal/store"
)

// KeyFile is the name of the key file in data_dir.
const KeyFile = "credentials.key"

// Names are the credentials that can be stored: providers whose keys the egress proxy
// injects (or that go into a local agent's environment), and SCM tokens for push, pull
// requests and merges (github, azure; scm.CredentialName).
var Names = []string{"anthropic", "openai", "github", "azure"}

// maxValue limits a credential's length.
const maxValue = 16 << 10

// Store is the part of the database the service needs.
type Store interface {
	PutSecret(ctx context.Context, c *store.Secret) error
	GetSecret(ctx context.Context, kind, id, name string) (*store.Secret, error)
	ListSecrets(ctx context.Context, kind, id string) ([]*store.Secret, error)
	DeleteSecret(ctx context.Context, kind, id, name string) error
	ReplaceSecretCiphertexts(ctx context.Context, cs []*store.Secret) error
}

// Owner is a user or project.
type Owner struct {
	Kind string // store.OwnerUser or store.OwnerProject
	ID   string
}

// User is the owner for a user's credentials.
func User(id string) Owner { return Owner{store.OwnerUser, id} }

// Project is the owner for a project's credentials.
func Project(id string) Owner { return Owner{store.OwnerProject, id} }

// Info describes a stored credential without its value.
type Info struct {
	Name      string    `json:"name"`
	UpdatedAt time.Time `json:"updated_at"`
	UpdatedBy string    `json:"updated_by,omitempty"`
	// Hint is the end of the value (last 4 characters) so people recognize which key it is.
	Hint string `json:"hint"`
}

// Service encrypts, stores and reads credentials.
type Service struct {
	st   Store
	path string

	mu   sync.RWMutex
	keys []key // keys[0] is the current one
}

type key struct {
	id   string
	aead cipher.AEAD
	raw  []byte
}

// Open loads the keys from dataDir (and creates the key file at the first start).
func Open(dataDir string, st Store) (*Service, error) {
	s := &Service{st: st, path: filepath.Join(dataDir, KeyFile)}
	keys, err := readKeys(s.path)
	if errors.Is(err, os.ErrNotExist) {
		k, err := newKey()
		if err != nil {
			return nil, err
		}
		keys = []key{k}
		if err := writeKeys(s.path, keys); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	s.keys = keys
	return s, nil
}

// Set stores (or replaces) a credential.
func (s *Service) Set(ctx context.Context, o Owner, name, value, by string) error {
	if !slices.Contains(Names, name) {
		return apperr.Invalid("unknown credential %q (possible: %s)", name, strings.Join(Names, ", "))
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return apperr.Invalid("value missing")
	}
	if len(value) > maxValue || strings.ContainsAny(value, "\r\n\x00") {
		return apperr.Invalid("invalid value (one line, at most %d KiB)", maxValue>>10)
	}
	s.mu.RLock()
	k := s.keys[0]
	s.mu.RUnlock()
	ct, err := seal(k, o, name, value)
	if err != nil {
		return err
	}
	return s.st.PutSecret(ctx, &store.Secret{OwnerKind: o.Kind, OwnerID: o.ID, Name: name, KeyID: k.id, Ciphertext: ct, UpdatedBy: by})
}

// Delete removes a credential.
func (s *Service) Delete(ctx context.Context, o Owner, name string) error {
	return s.st.DeleteSecret(ctx, o.Kind, o.ID, name)
}

// List describes an owner's credentials.
func (s *Service) List(ctx context.Context, o Owner) ([]Info, error) {
	cs, err := s.st.ListSecrets(ctx, o.Kind, o.ID)
	if err != nil {
		return nil, err
	}
	out := []Info{}
	for _, c := range cs {
		info := Info{Name: c.Name, UpdatedAt: c.UpdatedAt, UpdatedBy: c.UpdatedBy}
		if v, err := s.open(c); err == nil {
			info.Hint = hint(v)
		}
		out = append(out, info)
	}
	return out, nil
}

// Get returns a credential's value ("" if there is none).
func (s *Service) Get(ctx context.Context, o Owner, name string) (string, error) {
	c, err := s.st.GetSecret(ctx, o.Kind, o.ID, name)
	if errors.Is(err, apperr.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return s.open(c)
}

// RotateKey creates a new key, re-encrypts every credential with it and drops the old keys.
// Returns the number of re-encrypted credentials.
func (s *Service) RotateKey(ctx context.Context) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k, err := newKey()
	if err != nil {
		return 0, err
	}
	// First the new key next to the old ones: rows encrypted with either stay readable,
	// whatever happens in between.
	all := append([]key{k}, s.keys...)
	if err := writeKeys(s.path, all); err != nil {
		return 0, err
	}
	s.keys = all
	cs, err := s.st.ListSecrets(ctx, "", "")
	if err != nil {
		return 0, err
	}
	for _, c := range cs {
		v, err := s.openLocked(c)
		if err != nil {
			return 0, fmt.Errorf("credential %s of %s %s: %w", c.Name, c.OwnerKind, c.OwnerID, err)
		}
		if c.Ciphertext, err = seal(k, Owner{c.OwnerKind, c.OwnerID}, c.Name, v); err != nil {
			return 0, err
		}
		c.KeyID = k.id
	}
	if err := s.st.ReplaceSecretCiphertexts(ctx, cs); err != nil {
		return 0, err
	}
	if err := writeKeys(s.path, []key{k}); err != nil {
		return 0, err
	}
	s.keys = []key{k}
	return len(cs), nil
}

func (s *Service) open(c *store.Secret) (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.openLocked(c)
}

func (s *Service) openLocked(c *store.Secret) (string, error) {
	for _, k := range s.keys {
		if k.id != c.KeyID {
			continue
		}
		ns := k.aead.NonceSize()
		if len(c.Ciphertext) < ns {
			return "", errors.New("ciphertext too short")
		}
		pt, err := k.aead.Open(nil, c.Ciphertext[:ns], c.Ciphertext[ns:], aad(Owner{c.OwnerKind, c.OwnerID}, c.Name))
		if err != nil {
			return "", errors.New("credential cannot be decrypted")
		}
		return string(pt), nil
	}
	return "", fmt.Errorf("key %s of the credential is missing in %s", c.KeyID, KeyFile)
}

func seal(k key, o Owner, name, value string) ([]byte, error) {
	nonce := make([]byte, k.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return k.aead.Seal(nonce, nonce, []byte(value), aad(o, name)), nil
}

func aad(o Owner, name string) []byte {
	return []byte("ade-credential\x00" + o.Kind + "\x00" + o.ID + "\x00" + name)
}

func hint(v string) string {
	if len(v) < 12 {
		return "…"
	}
	return "…" + v[len(v)-4:]
}

func newKey() (key, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return key{}, err
	}
	return makeKey(raw)
}

func makeKey(raw []byte) (key, error) {
	block, err := aes.NewCipher(raw)
	if err != nil {
		return key{}, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return key{}, err
	}
	sum := sha256.Sum256(raw)
	return key{id: hex.EncodeToString(sum[:4]), aead: aead, raw: raw}, nil
}

// readKeys reads the key file; it must be readable only by the daemon user.
func readKeys(path string) ([]key, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if st.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s is accessible to others (mode %o); run: chmod 600 %s", path, st.Mode().Perm(), path)
	}
	data, err := os.ReadFile(path) //nolint:gosec // G304: path in the own data directory
	if err != nil {
		return nil, err
	}
	var keys []key
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		_, b64, ok := strings.Cut(line, " ")
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
		if !ok || err != nil || len(raw) != 32 {
			return nil, fmt.Errorf("%s: invalid line", path)
		}
		k, err := makeKey(raw)
		if err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("%s contains no key", path)
	}
	return keys, nil
}

// writeKeys writes the key file atomically with mode 0600.
func writeKeys(path string, keys []key) error {
	var b strings.Builder
	b.WriteString("# ADE credential keys (AES-256-GCM). Losing this file makes stored credentials unreadable.\n")
	for _, k := range keys {
		b.WriteString(k.id + " " + base64.StdEncoding.EncodeToString(k.raw) + "\n")
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".credentials.key-*")
	if err != nil {
		return fmt.Errorf("write %s: %w", KeyFile, err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.WriteString(b.String()); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Sources of a resolved credential.
const (
	SourceUser    = "user"
	SourceProject = "project"
)

// Resolve returns the credential name for a session of the user userID ("" = the machine's
// owner or the daemon) in the project projectID: the user's own, else the project's. value is
// "" if neither has one; the caller decides about the host's credentials.
func (s *Service) Resolve(ctx context.Context, projectID, userID, name string) (value, source string, err error) {
	if userID != "" {
		if value, err = s.Get(ctx, User(userID), name); err != nil || value != "" {
			return value, SourceUser, err
		}
	}
	if projectID != "" {
		if value, err = s.Get(ctx, Project(projectID), name); err != nil || value != "" {
			return value, SourceProject, err
		}
	}
	return "", "", nil
}
