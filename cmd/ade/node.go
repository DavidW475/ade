package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/DavidW475/ade/internal/api"
	"github.com/DavidW475/ade/internal/cluster"
	"github.com/DavidW475/ade/internal/daemon"
)

const nodeUsage = `Usage:
  ade node token [--name <name>]       create a one-time enrollment token (hub, admins)
  ade node list                        list nodes with state and capabilities (hub)
  ade node drain [--undo] <name>       no new work for the node (hub)
  ade node revoke <name>               refuse the node's certificate from now on (hub)
  ade node enroll <hub-url> --token <token> [--name <name>]
                                       enroll this machine as a node of the hub

A node runs work for a hub (multi-host, doc/multi-host.md). After enrolling, start it with
ade serve --role node (or role: node in config.yaml, or ade install-service --role node).
`

func cmdNode(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		_, _ = fmt.Fprint(stderr, nodeUsage)
		return usageError{"no subcommand given"}
	}
	sub, rest := args[0], args[1:]
	fs := flag.NewFlagSet("node "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { _, _ = fmt.Fprint(stderr, nodeUsage) }
	var name, token string
	var undo bool
	switch sub {
	case "token":
		fs.StringVar(&name, "name", "", "name of the node (default: the node chooses)")
	case "enroll":
		fs.StringVar(&token, "token", "", "enrollment token from ade node token")
		fs.StringVar(&name, "name", "", "name of this node")
	case "drain":
		fs.BoolVar(&undo, "undo", false, "accept new work again")
	}
	// The hub URL of enroll may come before the options.
	var first string
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		first, rest = rest[0], rest[1:]
	}
	cfg, cfgPath, err := loadConfig(fs, rest, true)
	if err != nil {
		return err
	}
	if first == "" && fs.NArg() > 0 {
		first = fs.Arg(0)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	if sub == "enroll" {
		if first == "" || token == "" {
			return usageError{"ade node enroll <hub-url> --token <token> [--name <name>]"}
		}
		st, err := cluster.Enroll(ctx, filepath.Join(cfg.DataDir, cluster.NodeDir), first, token, name)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(stdout, "enrolled as node %s at %s\nStart it with: ade serve --role node  (or: ade install-service --role node)\n", st.Name, st.HubURL)
		return nil
	}

	if _, _, err := daemon.EnsureRunning(ctx, cfg, cfgPath); err != nil {
		return err
	}
	c := daemon.NewClient(cfg)
	one := func() (string, error) {
		if first == "" {
			return "", usageError{"ade node " + sub + " <name>"}
		}
		return url.PathEscape(first), nil
	}
	switch sub {
	case "token":
		var res api.NodeTokenResponse
		if err := c.Do(ctx, http.MethodPost, "/api/nodes/tokens", api.NodeTokenRequest{Name: name}, &res); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(stdout, "Run on the new node (once, until %s):\n  %s\n", res.Expires.Local().Format("15:04"), res.Command)
		return nil
	case "list":
		var ns []cluster.NodeView
		if err := c.Do(ctx, http.MethodGet, "/api/nodes", nil, &ns); err != nil {
			return err
		}
		if len(ns) == 0 {
			_, _ = fmt.Fprintln(stdout, "No nodes. Create an enrollment token with: ade node token")
			return nil
		}
		tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "NAME\tSTATUS\tONLINE\tLAST SEEN\tCPUS\tRUNTIME\tLABELS")
		for _, n := range ns {
			var caps cluster.Capabilities
			_ = json.Unmarshal(n.Capabilities, &caps)
			seen := "–"
			if n.LastSeen != nil {
				seen = n.LastSeen.Local().Format("2006-01-02 15:04:05")
			}
			online := "no"
			if n.Online {
				online = "yes"
			}
			rt := caps.ContainerRuntime
			if rt == "" {
				rt = "–"
			}
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%s\t%s\n", n.Name, n.Status, online, seen, caps.CPUs, rt, strings.Join(caps.Labels, ","))
		}
		return tw.Flush()
	case "drain":
		ref, err := one()
		if err != nil {
			return err
		}
		var v cluster.NodeView
		if err := c.Do(ctx, http.MethodPost, "/api/nodes/"+ref+"/drain", api.DrainRequest{Draining: !undo}, &v); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(stdout, "node %s is %s\n", v.Name, v.Status)
		return nil
	case "revoke":
		ref, err := one()
		if err != nil {
			return err
		}
		var v cluster.NodeView
		if err := c.Do(ctx, http.MethodPost, "/api/nodes/"+ref+"/revoke", nil, &v); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(stdout, "node %s revoked\n", v.Name)
		return nil
	}
	_, _ = fmt.Fprint(stderr, nodeUsage)
	return usageError{"unknown subcommand " + sub}
}
