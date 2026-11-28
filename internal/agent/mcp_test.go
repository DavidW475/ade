package agent

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/DavidW475/ade/internal/agent/adapter"
	"github.com/DavidW475/ade/internal/workspace"
)

func TestMCPOnlyForWritingAgentsWithApprovals(t *testing.T) {
	e := setup(t, "")
	e.fake.Caps = &adapter.Capabilities{Input: true, Resume: true, Approvals: true}
	e.m.Close()
	e.m = NewManager(Options{
		Store: e.st, Projects: e.ps, Workspaces: e.ws, Adapters: e.reg, DataDir: e.dataDir,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), DefaultAdapter: "fake",
		FlushInterval: 10 * time.Millisecond, StopTimeout: 2 * time.Second,
		MCP: func(bool) ([]adapter.MCPServer, []string) {
			return []adapter.MCPServer{{Name: "github", URL: "https://example.com/mcp"}}, nil
		},
	})
	t.Cleanup(e.m.Close)

	s := e.start(StartRequest{Task: "hello"})
	waitFor(t, "echo", func() bool { m, _ := e.m.LastMessage(e.ctx, s.ID); return m == "echo: hello" })
	spec := e.fake.Specs()[len(e.fake.Specs())-1]
	if len(spec.MCP) != 1 || spec.MCP[0].Name != "github" {
		t.Fatalf("agent MCP = %+v", spec.MCP)
	}

	// Read-only roles of a factory get no MCP tools (they could write through them).
	ws, err := e.ws.Create(e.ctx, e.project.ID, workspace.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.ws.WaitSetup(e.ctx, ws.ID); err != nil {
		t.Fatal(err)
	}
	r, err := e.m.StartRole(e.ctx, StartRequest{WorkspaceID: ws.ID, Task: "plan"}, RoleStart{Role: "planner", Prompt: "plan", ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "echo", func() bool { m, _ := e.m.LastMessage(e.ctx, r.ID); return m == "echo: plan" })
	if spec := e.fake.Specs()[len(e.fake.Specs())-1]; len(spec.MCP) != 0 {
		t.Fatalf("read-only role MCP = %+v", spec.MCP)
	}

	// Adapters without the approval hook get none either.
	e.fake.Caps = &adapter.Capabilities{Input: true, Resume: true}
	s = e.start(StartRequest{Task: "again"})
	waitFor(t, "echo", func() bool { m, _ := e.m.LastMessage(e.ctx, s.ID); return m == "echo: again" })
	if spec := e.fake.Specs()[len(e.fake.Specs())-1]; len(spec.MCP) != 0 {
		t.Fatalf("adapter without approvals MCP = %+v", spec.MCP)
	}
}
