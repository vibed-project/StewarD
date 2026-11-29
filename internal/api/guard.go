package api

import (
	"net"
	"net/http"
	"strings"
)

// Guard protects a loopback-only, unauthenticated server from the user's
// own browser:
//
//   - Host must be a loopback name or address, which defeats DNS
//     rebinding (a page on evil.example resolving to 127.0.0.1 still sends
//     Host: evil.example).
//   - Go's CrossOriginProtection rejects cross-origin non-safe requests
//     (Sec-Fetch-Site / Origin checks), which defeats CSRF.
//
// It does not protect against other local processes; in local mode those
// can read the database file anyway (ADR-0005).
func Guard(next http.Handler) http.Handler {
	cop := http.NewCrossOriginProtection()
	inner := cop.Handler(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !loopbackHost(r.Host) {
			writeError(w, http.StatusForbidden, "forbidden_host", "requests must address localhost")
			return
		}
		inner.ServeHTTP(w, r)
	})
}

func loopbackHost(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.Trim(host, "[]"), ".")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
