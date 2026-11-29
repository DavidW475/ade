package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/DavidW475/ade/internal/api"
	"github.com/DavidW475/ade/internal/daemon"
)

const loginUsage = `Usage:
  ade login [--name <context>] [--ca <ca.crt>] <url>
      sign in to a remote ADE (remote.public_url): confirm the shown code in your browser;
      the CLI stores an API token (90 days) as a context and switches to it
  ade logout [<context>]      forget a context's token (revoke it on the Account page)
  ade context [list]          list contexts (* = active)
  ade context use <name>      talk to this ADE; "local" for the local daemon

ADE_CONTEXT=<name> overrides the active context for one command.
`

func cmdLogin(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { _, _ = fmt.Fprint(stderr, loginUsage) }
	name := fs.String("name", "", "name of the context (default: the host)")
	ca := fs.String("ca", "", "CA certificate of a self-signed remote listener (data_dir/tls/ca.crt there)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return usageError{"ade login <url>"}
	}
	u, err := url.Parse(strings.TrimSuffix(fs.Arg(0), "/"))
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return usageError{"the URL must be https://host[:port] (remote.public_url of the other ADE)"}
	}
	if *name == "" {
		*name = u.Hostname()
	}
	if *name == "local" {
		return usageError{`"local" is reserved for the local daemon`}
	}
	ctxDef := &daemon.Context{URL: u.String()}
	if *ca != "" {
		abs, err := filepath.Abs(*ca)
		if err != nil {
			return err
		}
		ctxDef.CAFile = abs
	}
	hc, err := ctxDef.HTTPClient()
	if err != nil {
		return err
	}
	hc.Timeout = 15 * time.Second
	host, _ := os.Hostname()

	var begin api.CLIBeginResponse
	if err := postJSON(hc, u.String()+"/auth/cli/begin", map[string]string{"name": "ade login on " + host}, &begin); err != nil {
		return fmt.Errorf("start login: %w", err)
	}
	_, _ = fmt.Fprintf(stdout, "Open this page in a browser where you are signed in to ADE and confirm the code:\n  %s\n\n  Code: %s\n\nWaiting …\n", begin.VerifyURL, begin.UserCode)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	interval := time.Duration(max(begin.Interval, 1)) * time.Second
	for {
		select {
		case <-ctx.Done():
			return errors.New("login timed out – run ade login again")
		case <-time.After(interval):
		}
		var out map[string]string
		err := postJSON(hc, u.String()+"/auth/cli/poll", map[string]string{"device_code": begin.DeviceCode}, &out)
		if err != nil {
			return fmt.Errorf("login: %w", err)
		}
		if tok := out["token"]; tok != "" {
			ctxDef.Token = tok
			break
		}
	}
	creds, err := daemon.LoadCredentials()
	if err != nil {
		return err
	}
	creds.Contexts[*name] = ctxDef
	creds.Current = *name
	if err := creds.Save(); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stdout, "Signed in. Context %q is active (ade context use local switches back).\n", *name)
	return nil
}

// postJSON posts in and decodes the answer; 202 decodes too (pending).
func postJSON(hc *http.Client, u string, in, out any) error {
	data, _ := json.Marshal(in)
	resp, err := hc.Post(u, "application/json", bytes.NewReader(data))
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&e)
		if e.Error == "" {
			e.Error = resp.Status
		}
		return errors.New(e.Error)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func cmdLogout(args []string, stdout io.Writer) error {
	creds, err := daemon.LoadCredentials()
	if err != nil {
		return err
	}
	name := creds.Current
	switch len(args) {
	case 0:
	case 1:
		name = args[0]
	default:
		return usageError{"ade logout [<context>]"}
	}
	if name == "" || creds.Contexts[name] == nil {
		return fmt.Errorf("no context %q", name)
	}
	delete(creds.Contexts, name)
	if creds.Current == name {
		creds.Current = ""
	}
	if err := creds.Save(); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stdout, "Context %s removed. The token stays valid until you revoke it on the Account page.\n", name)
	return nil
}

func cmdContext(args []string, stdout io.Writer) error {
	creds, err := daemon.LoadCredentials()
	if err != nil {
		return err
	}
	switch {
	case len(args) == 0 || (len(args) == 1 && args[0] == "list"):
		mark := func(active bool) string {
			if active {
				return "*"
			}
			return " "
		}
		_, _ = fmt.Fprintf(stdout, "%s local\n", mark(creds.Current == ""))
		for _, n := range creds.Names() {
			_, _ = fmt.Fprintf(stdout, "%s %s  %s\n", mark(creds.Current == n), n, creds.Contexts[n].URL)
		}
		return nil
	case len(args) == 2 && args[0] == "use":
		n := args[1]
		if n == "local" {
			n = ""
		} else if creds.Contexts[n] == nil {
			return fmt.Errorf("no context %q – ade context list", n)
		}
		creds.Current = n
		if err := creds.Save(); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(stdout, "active context: %s\n", args[1])
		return nil
	}
	return usageError{"ade context [list] | ade context use <name>"}
}
