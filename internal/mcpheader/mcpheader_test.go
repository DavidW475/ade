package mcpheader

import (
	"strconv"
	"strings"
	"testing"
)

func TestValidate(t *testing.T) {
	many := map[string]string{}
	for i := range MaxHeaders + 1 {
		many["X-H"+strconv.Itoa(i)] = "v"
	}
	ok := map[string]string{"X-MCP-Readonly": "true", "X-MCP-Toolsets": "repos,issues", "X-Empty": ""}
	if err := Validate(ok); err != nil {
		t.Fatal(err)
	}
	if err := Validate(nil); err != nil {
		t.Fatal(err)
	}
	if err := Validate(map[string]string{"X-A": strings.Repeat("a", MaxValueLen)}); err != nil {
		t.Fatal(err)
	}
	bad := []map[string]string{
		many,
		{"X A": "v"}, {"X:A": "v"}, {"X_A": "v"}, {"": "v"}, {"-X": "v"},
		{"X-A": "a\nb"}, {"X-A": "a\rb"}, {"X-A": "a\x00b"},
		{"X-A": strings.Repeat("a", MaxValueLen+1)},
		{"X-A": "1", "x-a": "2"},
		{"X-A": "${HOME}"},
	}
	for _, n := range []string{"Authorization", "proxy-authorization", "HOST", "Cookie", "Content-Length",
		"Transfer-Encoding", "Connection", "Upgrade", "te", "Trailer", "Keep-Alive", "Mcp-Session-Id"} {
		bad = append(bad, map[string]string{n: "v"})
	}
	for _, h := range bad {
		if err := Validate(h); err == nil {
			t.Errorf("Validate(%v) = nil, want error", h)
		}
	}
}
