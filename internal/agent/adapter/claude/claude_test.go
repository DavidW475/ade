package claude

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DavidW475/ade/internal/agent/adapter"
)

type rec struct {
	typ     string
	payload any
}

type recSink struct {
	events []rec
	resume []string
	turns  int
}

func (s *recSink) Emit(typ string, payload any) { s.events = append(s.events, rec{typ, payload}) }
func (s *recSink) SetResumeID(id string)        { s.resume = append(s.resume, id) }
func (s *recSink) TurnDone()                    { s.turns++ }
func (s *recSink) Baseline() adapter.Tokens     { return adapter.Tokens{} }

func (s *recSink) types() []string {
	out := make([]string, len(s.events))
	for i, e := range s.events {
		out[i] = e.typ
	}
	return out
}

func parseFile(t *testing.T, name string) *recSink {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	s := &recSink{}
	if err := New().Parse(f, s); err != nil {
		t.Fatal(err)
	}
	return s
}

// Recorded with Claude Code 2.1: read a file (Read), append a line and count (Bash).
func TestParseRecordedTask(t *testing.T) {
	s := parseFile(t, "task.jsonl")

	want := []string{"status", "tool_call", "tool_result", "tool_call", "tool_result", "message", "cost"}
	if got := s.types(); !slices.Equal(got, want) {
		t.Fatalf("Events = %v\nwant     %v", got, want)
	}
	if st := s.events[0].payload.(adapter.Status); st.Model != "claude-haiku-5-5" {
		t.Errorf("Status = %+v", st)
	}

	read := s.events[1].payload.(adapter.ToolCall)
	if read.Tool != "Read" || read.ID == "" || !strings.Contains(string(read.Input), "/workspace/a.txt") {
		t.Errorf("Read call = %+v", read)
	}
	readRes := s.events[2].payload.(adapter.ToolResult)
	if readRes.ID != read.ID || !strings.Contains(readRes.Output, "hello") || readRes.IsError {
		t.Errorf("Read result = %+v", readRes)
	}
	bash := s.events[3].payload.(adapter.ToolCall)
	var in struct{ Command string }
	if err := json.Unmarshal(bash.Input, &in); err != nil || bash.Tool != "Bash" || !strings.Contains(in.Command, "wc -l a.txt") {
		t.Errorf("Bash call = %+v (%v)", bash, err)
	}
	if res := s.events[4].payload.(adapter.ToolResult); res.ID != bash.ID || res.Output != "2 a.txt" {
		t.Errorf("Bash result = %+v", res)
	}
	if msg := s.events[5].payload.(adapter.Message); msg.Role != "assistant" || !strings.Contains(msg.Text, "world") {
		t.Errorf("Nachricht = %+v", msg)
	}
	c := s.events[6].payload.(adapter.Cost)
	if math.Abs(c.TurnUSD-0.00398777) > 1e-9 || c.OutputTokens != 683 || c.Turns != 3 || c.CacheReadTokens != 56267 {
		t.Errorf("costs = %+v", c)
	}

	if s.turns != 1 {
		t.Errorf("TurnDone = %d, want 1", s.turns)
	}
	if !slices.Equal(s.resume, []string{"5c272151-5536-458f-ad5b-bdfd71e8a920"}) {
		t.Errorf("Resume-IDs = %v", s.resume)
	}
}

// Resuming with --resume and two instructions in one process: two turns, costs as the
// difference of the cumulative total_cost_usd.
func TestParseRecordedResumeWithFollowUp(t *testing.T) {
	s := parseFile(t, "resume.jsonl")
	want := []string{"status", "message", "cost", "message", "cost"}
	if got := s.types(); !slices.Equal(got, want) {
		t.Fatalf("Events = %v\nwant     %v", got, want)
	}
	if s.turns != 2 {
		t.Errorf("TurnDone = %d, want 2", s.turns)
	}
	c1, c2 := s.events[2].payload.(adapter.Cost), s.events[4].payload.(adapter.Cost)
	if math.Abs(c1.TurnUSD-0.00444588) > 1e-9 || math.Abs(c2.TurnUSD-(0.00511358-0.00444588)) > 1e-9 {
		t.Errorf("costs = %v / %v", c1.TurnUSD, c2.TurnUSD)
	}
	if m := s.events[3].payload.(adapter.Message); m.Text != "3" {
		t.Errorf("second answer = %+v", m)
	}
	if len(s.resume) != 1 {
		t.Errorf("resume ID reported several times: %v", s.resume)
	}
}

func TestParseErrorsAndOddLines(t *testing.T) {
	in := strings.Join([]string{
		`not json`,
		``,
		`{"type":"assistant","message":{"content":[{"type":"thinking","thinking":"pondering"},{"type":"text","text":"  "}]},"parent_tool_use_id":"toolu_parent"}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Task","input":{}}]},"parent_tool_use_id":"toolu_parent"}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"text","text":"a"},{"type":"image"}],"is_error":true}]}}`,
		`{"type":"user","message":{"content":"normale Nutzernachricht"}}`,
		// Claude Code 2.1: message is a string here.
		`{"type":"system","subtype":"permission_denied","tool_name":"Bash","tool_use_id":"t2","decision_reason_type":"subcommandResults","message":"This Bash command contains multiple operations.","session_id":"s"}`,
		`{"type":"rate_limit_event","rate_limit_info":{"status":"allowed"}}`,
		`{"type":"result","subtype":"error_max_turns","is_error":true,"errors":["too many turns"]}`,
	}, "\n")
	s := &recSink{}
	if err := New().Parse(strings.NewReader(in), s); err != nil {
		t.Fatal(err)
	}
	want := []string{"error", "thinking", "tool_call", "tool_result", "cost", "error"}
	if got := s.types(); !slices.Equal(got, want) {
		t.Fatalf("Events = %v, want %v", got, want)
	}
	if th := s.events[1].payload.(adapter.Thinking); th.Text != "pondering" {
		t.Errorf("Thinking = %+v", th)
	}
	if tc := s.events[2].payload.(adapter.ToolCall); tc.ParentID != "toolu_parent" {
		t.Errorf("ParentID missing: %+v", tc)
	}
	if tr := s.events[3].payload.(adapter.ToolResult); tr.Output != "a\n[Bild]" || !tr.IsError {
		t.Errorf("ToolResult = %+v", tr)
	}
	if e := s.events[5].payload.(adapter.Error); e.Message != "too many turns" {
		t.Errorf("error = %+v", e)
	}
	if s.turns != 1 {
		t.Errorf("TurnDone = %d", s.turns)
	}
}

func TestParseTruncatesLargeToolResult(t *testing.T) {
	big := strings.Repeat("ä", adapter.MaxText) // 2 bytes per character (intentionally non-ASCII)
	line, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{
		"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "x", "content": big}},
	}})
	s := &recSink{}
	if err := New().Parse(strings.NewReader(string(line)), s); err != nil {
		t.Fatal(err)
	}
	r := s.events[0].payload.(adapter.ToolResult)
	if !r.Truncated || len(r.Output) > adapter.MaxText || !strings.HasSuffix(r.Output, "ä") {
		t.Errorf("truncation: truncated=%v len=%d", r.Truncated, len(r.Output))
	}
}

func TestCommand(t *testing.T) {
	a := &Adapter{Binary: "sh"} // sh exists everywhere; the call is only built
	c, err := a.Command(adapter.Spec{Task: "Hello", Model: "haiku", PermissionMode: "acceptEdits", ResumeID: "abc"})
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Join(c.Args, " ")
	for _, want := range []string{"-p", "--input-format stream-json", "--output-format stream-json", "--verbose", "--model haiku", "--permission-mode acceptEdits", "--resume abc"} {
		if !strings.Contains(args, want) {
			t.Errorf("arguments %q do not contain %q", args, want)
		}
	}
	var msg struct {
		Type    string
		Message struct{ Role, Content string }
	}
	if err := json.Unmarshal(c.Input, &msg); err != nil || msg.Type != "user" || msg.Message.Content != "Hello" || c.Input[len(c.Input)-1] != '\n' {
		t.Errorf("Input = %q (%v)", c.Input, err)
	}

	for _, spec := range []adapter.Spec{
		{Task: "x", PermissionMode: "alles"},
		{Task: "x", Model: "--dangerously-skip-permissions"},
		{Task: "x", ResumeID: "-x"},
	} {
		if _, err := a.Command(spec); err == nil {
			t.Errorf("Command(%+v) without an error", spec)
		}
	}
	if _, err := (&Adapter{Binary: "ade-does-not-exist"}).Command(adapter.Spec{Task: "x"}); err == nil {
		t.Error("missing program without an error")
	}
	if _, err := a.EncodeInput("  "); err == nil {
		t.Error("empty instruction without an error")
	}
}

func TestCommandReadOnly(t *testing.T) {
	a := &Adapter{Binary: "sh"}
	c, err := a.Command(adapter.Spec{Task: "x", ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(c.Args, "--disallowedTools=Edit,Write,NotebookEdit") {
		t.Fatalf("write tools not blocked: %v", c.Args)
	}
	c, _ = a.Command(adapter.Spec{Task: "x"})
	if strings.Contains(strings.Join(c.Args, " "), "disallowed") {
		t.Fatalf("blocked without ReadOnly: %v", c.Args)
	}
}

func TestCommandWithHook(t *testing.T) {
	a := &Adapter{Binary: "sh"}
	c, err := a.Command(adapter.Spec{Task: "x", Hook: &adapter.Hook{Command: "/opt/ade/ade hook pretooluse", Timeout: 10 * time.Minute}})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.Index(c.Args, "--settings")
	if i < 0 || i+1 >= len(c.Args) {
		t.Fatalf("no --settings in %q", c.Args)
	}
	var s struct {
		Hooks struct {
			PreToolUse []struct {
				Matcher string
				Hooks   []struct {
					Type, Command string
					Timeout       int
				}
			}
		}
	}
	if err := json.Unmarshal([]byte(c.Args[i+1]), &s); err != nil {
		t.Fatal(err)
	}
	pt := s.Hooks.PreToolUse
	if len(pt) != 1 || pt[0].Matcher != "*" || len(pt[0].Hooks) != 1 || pt[0].Hooks[0].Command != "/opt/ade/ade hook pretooluse" ||
		pt[0].Hooks[0].Type != "command" || pt[0].Hooks[0].Timeout != 630 {
		t.Fatalf("Settings %s", c.Args[i+1])
	}
	if c, _ := a.Command(adapter.Spec{Task: "x"}); slices.Contains(c.Args, "--settings") {
		t.Error("--settings without a hook")
	}
}

func TestCommandMCP(t *testing.T) {
	a := &Adapter{Binary: "sh"}
	ghHeaders := map[string]string{"X-MCP-Readonly": "true"}
	c, err := a.Command(adapter.Spec{Task: "x", MCP: []adapter.MCPServer{
		{Name: "github", URL: "https://api.githubcopilot.com/mcp/", TokenEnv: "ADE_MCP_TOKEN_GITHUB", Headers: ghHeaders},
		{Name: "docs", URL: "http://proxy:8080/m/docs"},
		{Name: "hdr", URL: "http://proxy:8080/m/hdr", Headers: map[string]string{"X-A": "b"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.Index(c.Args, "--mcp-config")
	if i < 0 || i+1 >= len(c.Args) {
		t.Fatalf("no --mcp-config in %q", c.Args)
	}
	var cfg struct {
		MCPServers map[string]struct {
			Type    string            `json:"type"`
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(c.Args[i+1]), &cfg); err != nil {
		t.Fatal(err)
	}
	gh, docs := cfg.MCPServers["github"], cfg.MCPServers["docs"]
	if gh.Type != "http" || gh.URL != "https://api.githubcopilot.com/mcp/" || gh.Headers["Authorization"] != "Bearer ${ADE_MCP_TOKEN_GITHUB}" {
		t.Fatalf("github = %+v", gh)
	}
	if gh.Headers["X-MCP-Readonly"] != "true" || len(ghHeaders) != 1 {
		t.Fatalf("github headers = %+v (input %v)", gh.Headers, ghHeaders)
	}
	if h := cfg.MCPServers["hdr"].Headers; len(h) != 1 || h["X-A"] != "b" {
		t.Fatalf("hdr headers = %+v", h)
	}
	if docs.URL != "http://proxy:8080/m/docs" || docs.Headers != nil {
		t.Fatalf("docs = %+v", docs)
	}
	if c, _ := a.Command(adapter.Spec{Task: "x"}); slices.Contains(c.Args, "--mcp-config") {
		t.Error("--mcp-config without servers")
	}
}

func TestParseLimitError(t *testing.T) {
	in := strings.Join([]string{
		`not json`,
		`{"type":"result","subtype":"success","is_error":true,"result":"You've hit your 5-hour limit · resets 5pm (UTC)"}`,
		`{"type":"result","subtype":"error_max_turns","is_error":true,"errors":["too many turns"]}`,
	}, "\n")
	p := &parser{}
	s := &recSink{}
	p.sink = s
	p.now = func() time.Time { return time.Date(2026, 11, 28, 14, 0, 0, 0, time.UTC) }
	for _, l := range strings.Split(in, "\n") {
		p.line([]byte(l))
	}
	var errs []adapter.Error
	for _, e := range s.events {
		if v, ok := e.payload.(adapter.Error); ok {
			errs = append(errs, v)
		}
	}
	if len(errs) != 3 {
		t.Fatalf("errors = %+v", errs)
	}
	if errs[0].Turn {
		t.Errorf("non-JSON line is no turn error: %+v", errs[0])
	}
	want := time.Date(2026, 11, 28, 17, 0, 0, 0, time.UTC)
	if !errs[1].Turn || errs[1].Limit != adapter.LimitUsage || errs[1].ResetsAt == nil || !errs[1].ResetsAt.Equal(want) {
		t.Errorf("limit error = %+v", errs[1])
	}
	if !errs[2].Turn || errs[2].Limit != "" {
		t.Errorf("normal error = %+v", errs[2])
	}
}
