package adapter

import (
	"testing"
	"time"
)

func TestClassifyLimit(t *testing.T) {
	now := time.Date(2026, 11, 28, 14, 0, 0, 0, time.UTC)
	at := func(h, m int) *time.Time { v := time.Date(2026, 11, 28, h, m, 0, 0, time.UTC); return &v }
	in := func(d time.Duration) *time.Time { v := now.Add(d); return &v }
	epoch := time.Unix(1764345600, 0).UTC()
	tests := []struct {
		name, msg string
		now       time.Time
		kind      string
		resets    *time.Time
	}{
		{"claude 5h", "You've hit your 5-hour limit · resets 5pm (UTC)", now, LimitUsage, at(17, 0)},
		{"just passed stays in the past", "You've hit your 5-hour limit · resets 5pm (UTC)", time.Date(2026, 11, 28, 17, 0, 30, 0, time.UTC), LimitUsage, at(17, 0)},
		{"zone", "You've hit your limit · resets 3:30pm (Europe/Berlin)", now, LimitUsage, at(14, 30)},
		{"epoch", "Claude AI usage limit reached|1764345600", now, LimitUsage, &epoch},
		{"unknown zone", "You've hit your limit · resets 5pm (Nowhere/Land)", now, LimitUsage, nil},
		{"rate", `API Error: 429 {"type":"error","error":{"type":"rate_limit_error"}}`, now, LimitRate, nil},
		{"overloaded", `{"type":"overloaded_error"}`, now, LimitOverloaded, nil},
		{"529", "API Error: 529", now, LimitOverloaded, nil},
		{"codex", "You've hit your usage limit. Try again in 2 hours 5 minutes.", now, LimitUsage, in(2*time.Hour + 5*time.Minute)},
		{"max turns", "turn ended with an error (error_max_turns)", now, "", nil},
		{"prompt too long", "Prompt is too long", now, "", nil},
		{"line number", "panic at main.go:429", now, "", nil},
		{"buffer", "buffer overloaded", now, "", nil},
		{"context limit", "context limit exceeded", now, "", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			kind, resets := ClassifyLimit(tt.msg, tt.now)
			if kind != tt.kind {
				t.Fatalf("kind = %q, want %q", kind, tt.kind)
			}
			if (resets == nil) != (tt.resets == nil) || (resets != nil && !resets.Equal(*tt.resets)) {
				t.Fatalf("resets = %v, want %v", resets, tt.resets)
			}
		})
	}
}
