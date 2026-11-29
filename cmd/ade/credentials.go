package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/DavidW475/ade/internal/api"
	"github.com/DavidW475/ade/internal/daemon"
)

//nolint:gosec // G101: usage text, not a credential
const credentialsUsage = `Usage:
  ade credentials rotate-key

Credentials of users and projects (provider API keys and subscription tokens) are set in the
dashboard (Account page, project settings) and stored encrypted in the database. Their key is
in <data_dir>/credentials.key.

  rotate-key   create a new key, re-encrypt every stored credential and drop the old key
               (through the running daemon, or directly if it is stopped; admins only)
`

func cmdCredentials(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] != "rotate-key" {
		_, _ = fmt.Fprint(stderr, credentialsUsage)
		if len(args) == 0 {
			return usageError{"no subcommand given"}
		}
		if args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
			return nil
		}
		return usageError{fmt.Sprintf("unknown subcommand %q", args[0])}
	}
	fs := flag.NewFlagSet("credentials rotate-key", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { _, _ = fmt.Fprint(stderr, credentialsUsage) }
	cfg, _, err := loadConfig(fs, args[1:])
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	c := daemon.NewClient(cfg)
	var n int
	if _, err := c.Health(ctx); err == nil {
		var resp api.RotateKeyResponse
		if err := c.Do(ctx, "POST", "/api/credentials/rotate-key", nil, &resp); err != nil {
			return err
		}
		n = resp.Reencrypted
	} else if errors.Is(err, daemon.ErrNotRunning) && c.Remote() == "" {
		if n, err = daemon.RotateCredentialKey(ctx, cfg); err != nil {
			return err
		}
	} else {
		return err
	}
	_, _ = fmt.Fprintf(stdout, "New credential key; %d credential(s) re-encrypted.\n", n)
	return nil
}
