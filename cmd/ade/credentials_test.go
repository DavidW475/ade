package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCredentialsRotateKeyOffline(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.yaml")
	data := filepath.Join(dir, "data")
	if err := os.WriteFile(cfg, []byte("listen: 127.0.0.1:1\ndata_dir: "+data+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if err := run([]string{"credentials", "rotate-key", "--config", cfg}, &out, &errOut); err != nil {
		t.Fatalf("rotate-key: %v (%s)", err, errOut.String())
	}
	if !strings.Contains(out.String(), "0 credential(s) re-encrypted") {
		t.Fatalf("output %q", out.String())
	}
	if _, err := os.Stat(filepath.Join(data, "credentials.key")); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"credentials", "nope"}, &out, &errOut); exitCode(err) != 2 {
		t.Fatalf("unknown subcommand: %v", err)
	}
}
