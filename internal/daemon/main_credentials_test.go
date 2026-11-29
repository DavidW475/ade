package daemon

import (
	"os"
	"path/filepath"
	"testing"
)

// TestMain keeps the tests away from the developer's own remote contexts (ade login).
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "ade-credentials-")
	if err != nil {
		panic(err)
	}
	_ = os.Setenv("ADE_CREDENTIALS", filepath.Join(dir, "credentials.yaml"))
	_ = os.Setenv("ADE_CONTEXT", "")
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
