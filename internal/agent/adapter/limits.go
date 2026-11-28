package adapter

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	usageRe      = regexp.MustCompile(`(?i)hit your[a-z0-9 \-]{0,40}limit|usage limit reached|usage limit`)
	rateRe       = regexp.MustCompile(`(?i)rate_limit_error|rate limit|too many requests|(?:api error|status|http|code)\W{0,3}429\b`)
	overloadRe   = regexp.MustCompile(`(?i)overloaded_error|api error\W{0,3}(?:529\b|overloaded)|(?:status|http|code)\W{0,3}529\b`)
	epochRe      = regexp.MustCompile(`\|(\d{10})\b`)
	resetsRe     = regexp.MustCompile(`(?i)resets?\s+(?:(mon|tue|wed|thu|fri|sat|sun)[a-z]*\.?,?\s+)?(\d{1,2})(?::(\d{2}))?\s*(am|pm)(?:\s*\(([^)]+)\))?`)
	tryAgainRe   = regexp.MustCompile(`(?i)try again in\s+(.*)`)
	durationPart = regexp.MustCompile(`(?i)(\d+)\s*(day|hour|minute|min|second|sec)`)
	weekdays     = map[string]time.Weekday{"sun": time.Sunday, "mon": time.Monday, "tue": time.Tuesday, "wed": time.Wednesday, "thu": time.Thursday, "fri": time.Friday, "sat": time.Saturday}
)

// ClassifyLimit decides whether msg is a usage, rate or overload limit error of a CLI
// (LimitUsage, LimitRate, LimitOverloaded; "" for other errors) and, if it can be read from
// the message, when the limit resets. The reset time is best effort and may lie in the past.
func ClassifyLimit(msg string, now time.Time) (string, *time.Time) {
	switch {
	case usageRe.MatchString(msg):
		return LimitUsage, resetTime(msg, now)
	case rateRe.MatchString(msg):
		return LimitRate, nil
	case overloadRe.MatchString(msg):
		return LimitOverloaded, nil
	}
	return "", nil
}

func resetTime(msg string, now time.Time) *time.Time {
	if m := epochRe.FindStringSubmatch(msg); m != nil {
		if sec, err := strconv.ParseInt(m[1], 10, 64); err == nil {
			t := time.Unix(sec, 0).UTC()
			return &t
		}
	}
	if m := resetsRe.FindStringSubmatch(msg); m != nil {
		return clockReset(m, now)
	}
	if m := tryAgainRe.FindStringSubmatch(msg); m != nil {
		var d time.Duration
		for _, p := range durationPart.FindAllStringSubmatch(m[1], -1) {
			n, _ := strconv.Atoi(p[1])
			switch strings.ToLower(p[2]) {
			case "day":
				d += time.Duration(n) * 24 * time.Hour
			case "hour":
				d += time.Duration(n) * time.Hour
			case "minute", "min":
				d += time.Duration(n) * time.Minute
			default:
				d += time.Duration(n) * time.Second
			}
		}
		if d > 0 {
			t := now.Add(d).UTC()
			return &t
		}
	}
	return nil
}

// clockReset reads "resets [Mon] 5pm (Zone)": the nearest such time after now-1h.
func clockReset(m []string, now time.Time) *time.Time {
	loc := time.UTC
	if z := strings.TrimSpace(m[5]); z != "" && !strings.EqualFold(z, "utc") {
		l, err := time.LoadLocation(z)
		if err != nil {
			return nil
		}
		loc = l
	}
	h, _ := strconv.Atoi(m[2])
	mins := 0
	if m[3] != "" {
		mins, _ = strconv.Atoi(m[3])
	}
	if h < 1 || h > 12 || mins > 59 {
		return nil
	}
	h %= 12
	if strings.EqualFold(m[4], "pm") {
		h += 12
	}
	earliest := now.Add(-time.Hour)
	local := earliest.In(loc)
	for i := 0; i <= 8; i++ {
		d := local.AddDate(0, 0, i)
		t := time.Date(d.Year(), d.Month(), d.Day(), h, mins, 0, 0, loc)
		if !t.After(earliest) {
			continue
		}
		if m[1] != "" && t.In(loc).Weekday() != weekdays[strings.ToLower(m[1][:3])] {
			continue
		}
		if t.After(now.AddDate(0, 0, 7)) {
			return nil
		}
		t = t.UTC()
		return &t
	}
	return nil
}
