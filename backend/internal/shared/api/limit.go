package api

import (
	"net"
	"net/http"
	"net/netip"
	"sync"
	"time"
)

// Limiter allows a number of requests per client address per minute.
// shortcut: counts in memory per process, move to the database when running several instances.
type Limiter struct {
	perMinute int
	header    string // set only behind a proxy that overwrites it, e.g. X-Real-IP
	mu        sync.Mutex
	window    time.Time
	seen      map[string]int
}

func NewLimiter(perMinute int, clientIPHeader string) *Limiter {
	return &Limiter{perMinute: perMinute, header: clientIPHeader}
}

// Wrap refuses requests over the limit before do runs.
func (l *Limiter) Wrap(do func(*http.Request) (any, error)) func(*http.Request) (any, error) {
	return func(r *http.Request) (any, error) {
		if err := l.check(r); err != nil {
			return nil, err
		}
		return do(r)
	}
}

func (l *Limiter) check(r *http.Request) error {
	if !l.allow(l.client(r)) {
		return &Error{Status: http.StatusTooManyRequests, Code: "rate_limited", Message: "too many requests; wait a minute"}
	}
	return nil
}

func (l *Limiter) allow(client string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now := time.Now(); now.Sub(l.window) > time.Minute {
		l.window, l.seen = now, map[string]int{}
	}
	l.seen[client]++
	return l.seen[client] <= l.perMinute
}

func (l *Limiter) client(r *http.Request) string {
	host := r.Header.Get(l.header)
	if l.header == "" {
		host, _, _ = net.SplitHostPort(r.RemoteAddr)
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return "unknown"
	}
	if addr = addr.Unmap(); addr.Is6() { // one IPv6 customer owns a whole /64
		prefix, _ := addr.WithZone("").Prefix(64)
		return prefix.String()
	}
	return addr.String()
}
