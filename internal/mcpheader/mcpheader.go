// Package mcpheader validates the fixed request headers of remote MCP servers
// (mcp.<name>.headers). Config and egress proxy share these rules.
package mcpheader

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

const (
	// MaxHeaders is the maximum number of headers per server.
	MaxHeaders = 20
	// MaxValueLen is the maximum length of a header value in bytes.
	MaxValueLen = 1024
)

// forbidden are header names (lowercase) that ADE or the transport controls.
var forbidden = map[string]bool{
	"authorization": true, "proxy-authorization": true, "host": true, "cookie": true,
	"content-length": true, "transfer-encoding": true, "connection": true, "upgrade": true,
	"te": true, "trailer": true, "keep-alive": true, "mcp-session-id": true,
}

// Validate checks the headers: names of letters, digits and "-", no forbidden names, no
// names that differ only in case, values without CR, LF, NUL and "${" (Claude Code would
// expand it from its environment), at most MaxValueLen bytes. nil and empty are valid.
func Validate(h map[string]string) error {
	if len(h) > MaxHeaders {
		return fmt.Errorf("at most %d headers allowed, got %d", MaxHeaders, len(h))
	}
	seen := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(h)) {
		if !validName(name) {
			return fmt.Errorf("header %q: invalid name (letters, digits and - only)", name)
		}
		lower := strings.ToLower(name)
		if forbidden[lower] {
			return fmt.Errorf("header %q: not allowed", name)
		}
		if other, dup := seen[lower]; dup {
			return fmt.Errorf("header %q: duplicate of %q", name, other)
		}
		seen[lower] = name
		v := h[name]
		if len(v) > MaxValueLen {
			return fmt.Errorf("header %q: value longer than %d bytes", name, MaxValueLen)
		}
		if strings.ContainsAny(v, "\r\n\x00") {
			return fmt.Errorf("header %q: value contains CR, LF or NUL", name)
		}
		if strings.Contains(v, "${") {
			return fmt.Errorf("header %q: value must not contain \"${\" (no variables, secrets belong in token)", name)
		}
	}
	return nil
}

func validName(s string) bool {
	if s == "" || len(s) > 256 || s[0] == '-' {
		return false
	}
	for _, c := range []byte(s) {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-':
		default:
			return false
		}
	}
	return true
}
