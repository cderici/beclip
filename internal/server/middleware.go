package server

import (
	"context"
	"log/slog"
	"math"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// securityHeaders are set on every response.
var securityHeaders = map[string]string{
	"Content-Security-Policy": "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self'; " +
		"connect-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'",
	"X-Content-Type-Options": "nosniff",
	"Referrer-Policy":        "no-referrer",
}

// reqInfo is per-request data the outer middleware creates and the inner
// layers fill in.
type reqInfo struct {
	ip    netip.Addr
	route string // the routing table entry, e.g. "GET /api/items/{id}"
}

type reqInfoKey struct{}

func info(r *http.Request) *reqInfo {
	if ri, ok := r.Context().Value(reqInfoKey{}).(*reqInfo); ok {
		return ri
	}
	return &reqInfo{}
}

// clientIP returns the client address of r as the outer middleware found it.
func clientIP(r *http.Request) string {
	if ip := info(r).ip; ip.IsValid() {
		return ip.String()
	}
	return ""
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// outer wraps the whole handler: it finds the client address and scheme,
// sets the security headers, refuses a scheme that doesn't match the
// public URL (except for health checks), and logs one line per request.
// The log line holds the route pattern, never the path, query, body,
// cookies or header values.
func (s *srv) outer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := s.Clock.Now()
		peer := peerAddr(r.RemoteAddr)
		ri := &reqInfo{ip: realClientIP(peer, r.Header.Values("X-Forwarded-For"), s.TrustedProxies), route: "unmatched"}
		r = r.WithContext(context.WithValue(r.Context(), reqInfoKey{}, ri))
		for k, v := range securityHeaders {
			w.Header().Set(k, v)
		}
		rec := &statusRecorder{ResponseWriter: w}
		if scheme := requestScheme(r, peer, s.TrustedProxies); scheme != s.scheme &&
			r.URL.Path != "/healthz" && r.URL.Path != "/readyz" {
			ri.route = "scheme-mismatch"
			writeError(rec, http.StatusMisdirectedRequest, "this server only answers "+s.scheme+" requests through its public address")
		} else {
			next.ServeHTTP(rec, r)
		}
		status := rec.status
		if status == 0 {
			status = http.StatusOK // net/http sends 200 for a handler that writes nothing
		}
		s.Log.Info("request",
			"method", r.Method, "route", ri.route, "status", status,
			"duration_ms", s.Clock.Now().Sub(start).Milliseconds(), "ip", ri.ip.String())
	})
}

func peerAddr(remote string) netip.Addr {
	if ap, err := netip.ParseAddrPort(remote); err == nil {
		return ap.Addr().Unmap()
	}
	a, _ := netip.ParseAddr(remote)
	return a.Unmap()
}

func trusted(a netip.Addr, proxies []netip.Prefix) bool {
	if !a.IsValid() {
		return false
	}
	for _, p := range proxies {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// parseHop parses one X-Forwarded-For entry: an IPv4 address, an IPv6
// address, either with a port ("1.2.3.4:5", "[2001:db8::1]:5"), or an IPv6
// address in brackets without a port. Addresses with a zone are refused.
func parseHop(s string) (netip.Addr, bool) {
	s = strings.TrimSpace(s)
	var a netip.Addr
	if ap, err := netip.ParseAddrPort(s); err == nil {
		a = ap.Addr()
	} else if inner, ok := strings.CutPrefix(s, "["); ok {
		inner, ok = strings.CutSuffix(inner, "]")
		v6, err := netip.ParseAddr(inner)
		if !ok || err != nil || !v6.Is6() {
			return netip.Addr{}, false
		}
		a = v6
	} else if a, err = netip.ParseAddr(s); err != nil {
		return netip.Addr{}, false
	}
	if a.Zone() != "" {
		return netip.Addr{}, false
	}
	return a.Unmap(), true
}

// realClientIP walks X-Forwarded-For from the right while each address is
// a trusted proxy, and returns the first address that isn't. A malformed
// entry stops the walk at the proxy that added it, so the result is never
// an address the client wrote to the left of an untrusted hop. Only the
// trusted suffix of the header is read, so the work doesn't grow with
// what an untrusted client sends.
func realClientIP(peer netip.Addr, xff []string, proxies []netip.Prefix) netip.Addr {
	cur := peer
	for l := len(xff) - 1; l >= 0; l-- {
		line := xff[l]
		for trusted(cur, proxies) {
			i := strings.LastIndexByte(line, ',')
			a, ok := parseHop(line[i+1:])
			if !ok {
				return cur
			}
			cur = a
			if i < 0 {
				break
			}
			line = line[:i]
		}
		if !trusted(cur, proxies) {
			return cur
		}
	}
	return cur
}

// requestScheme returns the last X-Forwarded-Proto value when a trusted
// proxy sent the header. Otherwise it is "http": the server itself only
// listens over plain TCP.
func requestScheme(r *http.Request, peer netip.Addr, proxies []netip.Prefix) string {
	if trusted(peer, proxies) {
		if vals := r.Header.Values("X-Forwarded-Proto"); len(vals) > 0 {
			last := vals[len(vals)-1]
			return strings.ToLower(strings.TrimSpace(last[strings.LastIndexByte(last, ',')+1:]))
		}
	}
	return "http"
}

// limiter keeps one token bucket per key and forgets idle keys.
type limiter struct {
	mu        sync.Mutex
	limit     rate.Limit
	burst     int
	buckets   map[string]*bucket
	lastPrune time.Time
}

type bucket struct {
	lim  *rate.Limiter
	seen time.Time
}

func newLimiter(perMinute, burst int) *limiter {
	return &limiter{limit: rate.Limit(float64(perMinute) / 60), burst: burst, buckets: map[string]*bucket{}}
}

// allow takes one token for key at now. When none is left it returns the
// number of whole seconds until the next token.
func (l *limiter) allow(key string, now time.Time) (bool, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.lastPrune) > time.Minute {
		// A bucket idle this long has refilled completely, so forgetting
		// it changes nothing.
		full := time.Duration(float64(l.burst)/float64(l.limit)*float64(time.Second)) + time.Second
		for k, b := range l.buckets {
			if now.Sub(b.seen) > full {
				delete(l.buckets, k)
			}
		}
		l.lastPrune = now
	}
	b, ok := l.buckets[key]
	if !ok {
		b = &bucket{lim: rate.NewLimiter(l.limit, l.burst)}
		l.buckets[key] = b
	}
	b.seen = now
	if b.lim.AllowN(now, 1) {
		return true, 0
	}
	wait := (1 - b.lim.TokensAt(now)) / float64(l.limit)
	return false, int(math.Ceil(wait))
}

// ipKey groups IPv6 clients by /64, since one host usually holds a whole
// /64; IPv4 clients are keyed by address.
func ipKey(a netip.Addr) string {
	if a.Is6() {
		p, _ := a.Prefix(64)
		return p.String()
	}
	return a.String()
}

// rateLimited refuses a request with 429 when key's bucket is empty.
func (s *srv) rateLimited(l *limiter, key func(*http.Request) string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ok, retry := l.allow(key(r), s.Clock.Now()); !ok {
			w.Header().Set("Retry-After", strconv.Itoa(retry))
			writeError(w, http.StatusTooManyRequests, "too many requests; try again later")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// discardLogger drops everything; it is the default when Deps.Log is nil.
var discardLogger = slog.New(slog.DiscardHandler)
