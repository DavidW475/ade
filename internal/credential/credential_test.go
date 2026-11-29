package credential

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/DavidW475/ade/internal/store"
)

func open(t *testing.T) (*Service, *store.Store, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(context.Background(), filepath.Join(dir, "ade.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	s, err := Open(dir, st)
	if err != nil {
		t.Fatal(err)
	}
	return s, st, dir
}

const secretValue = "sk-ant-api03-verysecretvalue-1234"

func TestEncryptedAtRest(t *testing.T) {
	ctx := context.Background()
	s, st, dir := open(t)
	if err := s.Set(ctx, User("u1"), "anthropic", secretValue, "alice"); err != nil {
		t.Fatal(err)
	}
	c, err := st.GetSecret(ctx, store.OwnerUser, "u1", "anthropic")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(c.Ciphertext, []byte("verysecret")) {
		t.Fatal("value stored in plain text")
	}
	// Nothing of the value in the database files either.
	files, _ := filepath.Glob(filepath.Join(dir, "ade.db*"))
	for _, f := range files {
		data, _ := os.ReadFile(f)
		if bytes.Contains(data, []byte("verysecret")) {
			t.Fatalf("value in plain text in %s", f)
		}
	}
	if fi, _ := os.Stat(filepath.Join(dir, KeyFile)); fi.Mode().Perm() != 0o600 {
		t.Fatalf("key file mode %o", fi.Mode().Perm())
	}
	infos, err := s.List(ctx, User("u1"))
	if err != nil || len(infos) != 1 || infos[0].Hint != "…1234" || infos[0].UpdatedBy != "alice" {
		t.Fatalf("list: %+v %v", infos, err)
	}
	if v, _ := s.Get(ctx, User("u1"), "anthropic"); v != secretValue {
		t.Fatalf("get: %q", v)
	}
}

func TestCiphertextBoundToOwner(t *testing.T) {
	ctx := context.Background()
	s, st, _ := open(t)
	if err := s.Set(ctx, User("u1"), "anthropic", secretValue, ""); err != nil {
		t.Fatal(err)
	}
	c, _ := st.GetSecret(ctx, store.OwnerUser, "u1", "anthropic")
	c.OwnerID = "u2"
	if err := st.PutSecret(ctx, c); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, User("u2"), "anthropic"); err == nil {
		t.Fatal("a copied ciphertext can be decrypted for another owner")
	}
}

func TestResolveOrder(t *testing.T) {
	ctx := context.Background()
	s, _, _ := open(t)
	_ = s.Set(ctx, Project("p1"), "anthropic", "project-key-0000", "")
	_ = s.Set(ctx, User("u1"), "anthropic", "user-key-11111", "")
	for _, tc := range []struct{ user, want, source string }{
		{"u1", "user-key-11111", SourceUser},
		{"u2", "project-key-0000", SourceProject},
		{"", "project-key-0000", SourceProject},
	} {
		v, src, err := s.Resolve(ctx, "p1", tc.user, "anthropic")
		if err != nil || v != tc.want || src != tc.source {
			t.Errorf("user %q: %q %q %v", tc.user, v, src, err)
		}
	}
	if v, _, _ := s.Resolve(ctx, "p2", "u2", "anthropic"); v != "" {
		t.Errorf("no credential expected, got %q", v)
	}
	if v, _, _ := s.Resolve(ctx, "p1", "u1", "openai"); v != "" {
		t.Errorf("openai: %q", v)
	}
}

func TestSetValidates(t *testing.T) {
	s, _, _ := open(t)
	for _, tc := range []struct{ name, value string }{{"github", "x"}, {"anthropic", " "}, {"anthropic", "a\nb"}} {
		if err := s.Set(context.Background(), User("u"), tc.name, tc.value, ""); err == nil {
			t.Errorf("%q=%q accepted", tc.name, tc.value)
		}
	}
}

func TestRotateKey(t *testing.T) {
	ctx := context.Background()
	s, st, dir := open(t)
	_ = s.Set(ctx, User("u1"), "anthropic", secretValue, "")
	_ = s.Set(ctx, Project("p1"), "openai", "sk-openai-key-5678", "")
	before, _ := os.ReadFile(filepath.Join(dir, KeyFile))
	n, err := s.RotateKey(ctx)
	if err != nil || n != 2 {
		t.Fatalf("rotate: %d %v", n, err)
	}
	after, _ := os.ReadFile(filepath.Join(dir, KeyFile))
	if bytes.Equal(before, after) || bytes.Count(after, []byte("\n")) != 2 {
		t.Fatalf("key file not replaced by a single new key:\n%s", after)
	}
	// A fresh service with only the new key reads everything.
	s2, err := Open(dir, st)
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := s2.Get(ctx, User("u1"), "anthropic"); v != secretValue {
		t.Fatalf("after rotation: %q", v)
	}
	if v, _ := s2.Get(ctx, Project("p1"), "openai"); v != "sk-openai-key-5678" {
		t.Fatalf("after rotation: %q", v)
	}
}

func TestKeyFileMustBePrivate(t *testing.T) {
	_, st, dir := open(t)
	if err := os.Chmod(filepath.Join(dir, KeyFile), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, st); err == nil {
		t.Fatal("readable key file accepted")
	}
}

func TestDeletedProjectDropsCredentials(t *testing.T) {
	ctx := context.Background()
	s, st, _ := open(t)
	if err := st.CreateProject(ctx, &store.Project{ID: "p1", Name: "p", RepoPath: "/r", DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	_ = s.Set(ctx, Project("p1"), "anthropic", secretValue, "")
	if err := st.DeleteProject(ctx, "p1"); err != nil {
		t.Fatal(err)
	}
	if cs, _ := st.ListSecrets(ctx, "", ""); len(cs) != 0 {
		t.Fatalf("credentials of a deleted project remain: %d", len(cs))
	}
}
