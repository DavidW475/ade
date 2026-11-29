package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

// The test binary is a development build ("dev"): ade update never touches it or GitHub.
func TestUpdateDevBuild(t *testing.T) {
	dir := t.TempDir()
	cfg := dir + "/config.yaml"
	if err := os.WriteFile(cfg, []byte("listen: 127.0.0.1:1\ndata_dir: "+dir+"/data\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"update", "--check"}, {"update", "--yes"}} {
		var out, errOut bytes.Buffer
		if err := run(append(args, "--config", cfg), &out, &errOut); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if !strings.Contains(out.String(), "built from source") {
			t.Errorf("%v: output = %q", args, out.String())
		}
	}
}

func TestUpdateCheckDisabled(t *testing.T) {
	old := version
	version = "v0.1.0"
	t.Cleanup(func() { version = old })
	dir := t.TempDir()
	cfg := dir + "/config.yaml"
	if err := os.WriteFile(cfg, []byte("listen: 127.0.0.1:1\ndata_dir: "+dir+"/data\nupdate:\n  check: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if err := run([]string{"update", "--check", "--config", cfg}, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "update.check: false") {
		t.Errorf("output = %q", out.String())
	}
}
