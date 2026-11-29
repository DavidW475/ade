package api

import (
	"net"
	"net/http"
	"sync"
	"time"
)

// Failed logins per client IP and minute before /auth/login answers 429. Tickets have 256 bits,
// the limit keeps the log and the CPU quiet when someone probes the remote listener.
const (
	maxFailedLogins = 10
	loginWindow     = time.Minute
)

type loginLimiter struct {
	mu    sync.Mutex
	fails map[string][]time.Time
	now   func() time.Time
}

func newLoginLimiter() *loginLimiter {
	return &loginLimiter{fails: map[string][]time.Time{}, now: time.Now}
}

func (l *loginLimiter) recent(ip string) []time.Time {
	cut := l.now().Add(-loginWindow)
	ts := l.fails[ip]
	i := 0
	for i < len(ts) && ts[i].Before(cut) {
		i++
	}
	ts = ts[i:]
	if len(ts) == 0 {
		delete(l.fails, ip)
	} else {
		l.fails[ip] = ts
	}
	return ts
}

func (l *loginLimiter) allow(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.recent(ip)) < maxFailedLogins
}

func (l *loginLimiter) fail(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.fails) > 10000 { // bounded memory
		l.fails = map[string][]time.Time{}
	}
	l.fails[ip] = append(l.recent(ip), l.now())
}

// clientIP is the IP of the TCP peer (no X-Forwarded-For: ADE is not meant to sit behind a
// proxy that would rewrite it).
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
