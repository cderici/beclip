package server

import (
	"crypto/sha256"
	"encoding/base64"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/cderici/beclip/internal/clock"
	"pgregory.net/rapid"
)

// hashForTest is how auth stores a session token.
func hashForTest(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}

func TestSecurityHeadersOnEveryRoute(t *testing.T) {
	a := newApp(t)
	c := a.loggedIn()
	anon := a.client()
	for _, rt := range routes {
		path := strings.ReplaceAll(strings.ReplaceAll(rt.pattern, "{id}", "01J00000000000000000000000"), "{$}", "")
		for _, cl := range []*client{c, anon} {
			res := cl.do(rt.method, path, "", "")
			for k, v := range securityHeaders {
				if got := res.header.Get(k); got != v {
					t.Errorf("%s %s: %s = %q", rt.method, path, k, got)
				}
			}
		}
	}
	res := anon.do("GET", "/no/such/page", "", "")
	if res.code != 404 || res.header.Get("Content-Security-Policy") != wantCSP {
		t.Fatalf("unmatched route: %d, CSP %q", res.code, res.header.Get("Content-Security-Policy"))
	}
}

const wantCSP = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; " +
	"object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

func TestSecurityHeaderValues(t *testing.T) {
	want := map[string]string{
		"Content-Security-Policy": wantCSP,
		"X-Content-Type-Options":  "nosniff",
		"Referrer-Policy":         "no-referrer",
	}
	if len(securityHeaders) != len(want) {
		t.Fatalf("headers %v", securityHeaders)
	}
	for k, v := range want {
		if securityHeaders[k] != v {
			t.Errorf("%s = %q, want %q", k, securityHeaders[k], v)
		}
	}
}

// rawRequest sends a request with exactly the given peer and headers.
func (a *app) rawRequest(method, path, remote string, header map[string][]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	req.RemoteAddr = remote
	for k, vs := range header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	rec := httptest.NewRecorder()
	a.handler.ServeHTTP(rec, req)
	return rec
}

func TestSchemeMismatchGets421(t *testing.T) {
	a := newApp(t)
	cases := []struct {
		name   string
		remote string
		header map[string][]string
		code   int
	}{
		{"LAN client direct over http", "192.168.1.50:5000", nil, 421},
		{"untrusted peer claims https", "192.168.1.50:5000", map[string][]string{"X-Forwarded-Proto": {"https"}}, 421},
		{"trusted proxy says http", "10.0.0.1:5000", map[string][]string{"X-Forwarded-Proto": {"http"}}, 421},
		{"trusted proxy without header", "10.0.0.1:5000", nil, 421},
		{"trusted proxy says https", "10.0.0.1:5000", map[string][]string{"X-Forwarded-Proto": {"https"}}, 401},
		{"trusted proxy, HTTPS in capitals", "10.0.0.1:5000", map[string][]string{"X-Forwarded-Proto": {"HTTPS"}}, 401},
	}
	for _, tc := range cases {
		if rec := a.rawRequest("GET", "/api/items", tc.remote, tc.header); rec.Code != tc.code {
			t.Errorf("%s: %d, want %d", tc.name, rec.Code, tc.code)
		}
	}
	for _, path := range []string{"/healthz", "/readyz"} {
		if rec := a.rawRequest("GET", path, "192.168.1.50:5000", nil); rec.Code != 200 {
			t.Errorf("%s over http: %d", path, rec.Code)
		}
	}
	if !strings.Contains(a.logs.String(), `"route":"scheme-mismatch","status":421`) {
		t.Errorf("421 not logged as a scheme mismatch: %s", a.logs.String())
	}
}

func TestForwardedProtoUsesLastValue(t *testing.T) {
	a := newApp(t)
	cases := []struct {
		vals []string
		code int
	}{
		{[]string{"http, https"}, 401},
		{[]string{"http", "https"}, 401},
		{[]string{"https, http"}, 421},
		{[]string{"https", "http"}, 421},
	}
	for _, tc := range cases {
		rec := a.rawRequest("GET", "/api/items", "10.0.0.1:5000", map[string][]string{"X-Forwarded-Proto": tc.vals})
		if rec.Code != tc.code {
			t.Errorf("X-Forwarded-Proto %q: %d, want %d", tc.vals, rec.Code, tc.code)
		}
	}
}

func TestIPv4MappedProxyAddress(t *testing.T) {
	a := newApp(t)
	rec := a.rawRequest("GET", "/api/items", "[::ffff:10.0.0.1]:5000", map[string][]string{
		"X-Forwarded-For": {"203.0.113.9"}, "X-Forwarded-Proto": {"https"},
	})
	if rec.Code != 401 || !strings.Contains(a.logs.String(), `"ip":"203.0.113.9"`) {
		t.Fatalf("mapped proxy address: %d, logs %s", rec.Code, a.logs.String())
	}
}

func TestStorageFailureGives500WithoutDetail(t *testing.T) {
	a := newApp(t)
	c := a.loggedIn()
	if _, err := a.raw.Exec("ALTER TABLE items RENAME TO items_gone"); err != nil {
		t.Fatal(err)
	}
	res := c.do("GET", "/api/items", "", "")
	if res.code != 500 || res.body != `{"error":"internal error"}`+"\n" {
		t.Fatalf("%d %q", res.code, res.body)
	}
	if !strings.Contains(a.logs.String(), `"msg":"item request failed","err":"SQL logic error: no such table: items`) {
		t.Fatalf("log lacks the cause: %s", a.logs.String())
	}
}

func TestRealClientIP(t *testing.T) {
	proxies := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("fd00::/64")}
	cases := []struct {
		name string
		peer string
		xff  []string
		want string
	}{
		{"untrusted peer ignores header", "198.51.100.1", []string{"1.2.3.4"}, "198.51.100.1"},
		{"one proxy", "10.0.0.1", []string{"203.0.113.7"}, "203.0.113.7"},
		{"client-written entry left of the real one", "10.0.0.1", []string{"6.6.6.6, 203.0.113.7"}, "203.0.113.7"},
		{"two proxies", "10.0.0.1", []string{"203.0.113.7, 10.0.0.2"}, "203.0.113.7"},
		{"several header lines in order", "10.0.0.1", []string{"6.6.6.6", "203.0.113.7, 10.0.0.2"}, "203.0.113.7"},
		{"walk crosses header lines", "10.0.0.1", []string{"203.0.113.7", "10.0.0.2"}, "203.0.113.7"},
		{"IPv6 zone with brackets and port", "10.0.0.1", []string{"[fe80::1%eth0]:443"}, "10.0.0.1"},
		{"IPv4 in brackets", "10.0.0.1", []string{"[1.2.3.4]"}, "10.0.0.1"},
		{"unclosed bracket", "10.0.0.1", []string{"[2001:db8::1"}, "10.0.0.1"},
		{"IPv6 in brackets without port", "10.0.0.1", []string{"[2001:db8::1]"}, "2001:db8::1"},
		{"empty entry", "10.0.0.1", []string{"203.0.113.7, "}, "10.0.0.1"},
		{"entry with port", "10.0.0.1", []string{"203.0.113.7:5555"}, "203.0.113.7"},
		{"IPv6 in brackets with port", "10.0.0.1", []string{"[2001:db8::1]:443"}, "2001:db8::1"},
		{"bare IPv6", "10.0.0.1", []string{"2001:db8::1"}, "2001:db8::1"},
		{"IPv4-mapped IPv6", "10.0.0.1", []string{"::ffff:203.0.113.7"}, "203.0.113.7"},
		{"IPv4-mapped trusted peer", "::ffff:10.0.0.1", []string{"203.0.113.7"}, "203.0.113.7"},
		{"IPv6 proxy", "fd00::5", []string{"203.0.113.7"}, "203.0.113.7"},
		{"malformed entry stops at the proxy", "10.0.0.1", []string{"203.0.113.7, garbage"}, "10.0.0.1"},
		{"malformed behind a second proxy", "10.0.0.1", []string{"garbage, 10.0.0.2"}, "10.0.0.2"},
		{"all trusted", "10.0.0.1", []string{"10.0.0.3, 10.0.0.2"}, "10.0.0.3"},
		{"no header", "10.0.0.1", nil, "10.0.0.1"},
		{"zone is malformed", "10.0.0.1", []string{"fe80::1%eth0"}, "10.0.0.1"},
	}
	for _, tc := range cases {
		got := realClientIP(netip.MustParseAddr(tc.peer).Unmap(), tc.xff, proxies)
		if got.String() != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}

// realClientIPSimple is the plain statement of the rule: split every line
// into entries, then walk from the right.
func realClientIPSimple(peer netip.Addr, xff []string, proxies []netip.Prefix) netip.Addr {
	var hops []string
	for _, line := range xff {
		hops = append(hops, strings.Split(line, ",")...)
	}
	cur := peer
	for i := len(hops) - 1; i >= 0 && trusted(cur, proxies); i-- {
		a, ok := parseHop(hops[i])
		if !ok {
			return cur
		}
		cur = a
	}
	return cur
}

// TestRealClientIPMatchesSimple checks the header walk, which reads only
// the trusted suffix, against the plain version on random headers.
func TestRealClientIPMatchesSimple(t *testing.T) {
	proxies := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("fd00::/64")}
	entry := rapid.SampledFrom([]string{
		"10.0.0.2", " 10.0.0.3 ", "10.0.0.4:80", "fd00::7", "[fd00::8]:443",
		"203.0.113.7", "2001:db8::1", "[2001:db8::2]:9", "::ffff:10.0.0.5",
		"", " ", "junk", "[1.2.3.4]", "fe80::1%eth0",
	})
	rapid.Check(t, func(rt *rapid.T) {
		lines := rapid.SliceOfN(rapid.Custom(func(t *rapid.T) string {
			return strings.Join(rapid.SliceOfN(entry, 1, 4).Draw(t, "entries"), ",")
		}), 0, 3).Draw(rt, "lines")
		peer := netip.MustParseAddr(rapid.SampledFrom([]string{"10.0.0.1", "fd00::1", "203.0.113.200"}).Draw(rt, "peer"))
		if got, want := realClientIP(peer, lines, proxies), realClientIPSimple(peer, lines, proxies); got != want {
			rt.Fatalf("lines %q peer %s: got %s, want %s", lines, peer, got, want)
		}
	})
}

func TestIPv6RateLimitKeyIsSlash64(t *testing.T) {
	cases := map[string]string{
		"2001:db8:1:2:aaaa::1": "2001:db8:1:2::/64",
		"2001:db8:1:2:bbbb::9": "2001:db8:1:2::/64",
		"203.0.113.7":          "203.0.113.7",
	}
	for in, want := range cases {
		if got := ipKey(netip.MustParseAddr(in)); got != want {
			t.Errorf("ipKey(%s) = %s, want %s", in, got, want)
		}
	}
}

func TestAuthRateLimit(t *testing.T) {
	a := newApp(t)
	c := a.client()
	for i := range 10 {
		if res := c.postJSON("/auth/webauthn/login/begin", ""); res.code != 200 {
			t.Fatalf("request %d: %d", i, res.code)
		}
	}
	res := c.postJSON("/auth/webauthn/login/begin", "")
	if res.code != 429 || res.header.Get("Retry-After") != "6" {
		t.Fatalf("11th request: %d, Retry-After %q", res.code, res.header.Get("Retry-After"))
	}
	// Another address in the same IPv6 /64 shares the bucket; another
	// IPv4 client does not.
	v6a, v6b := a.client(), a.client()
	v6a.ip, v6b.ip = "2001:db8:1:2::1", "2001:db8:1:2::ffff"
	for range 10 {
		v6a.postJSON("/auth/webauthn/login/begin", "")
	}
	if res := v6b.postJSON("/auth/webauthn/login/begin", ""); res.code != 429 {
		t.Fatalf("same /64: %d", res.code)
	}
	other := a.client()
	other.ip = "198.51.100.9"
	if res := other.postJSON("/auth/webauthn/login/begin", ""); res.code != 200 {
		t.Fatalf("other client: %d", res.code)
	}
	a.clock.Advance(6 * time.Second)
	if res := c.postJSON("/auth/webauthn/login/begin", ""); res.code != 200 {
		t.Fatalf("after Retry-After: %d", res.code)
	}
}

func TestCreateItemRateLimitIsPerUser(t *testing.T) {
	a := newApp(t)
	c := a.loggedIn()
	for i := range 30 {
		if res := c.push("item " + itoa(int64(i))); res.code != 201 {
			t.Fatalf("push %d: %d", i, res.code)
		}
	}
	res := c.push("one too many")
	if res.code != 429 || res.header.Get("Retry-After") != "1" {
		t.Fatalf("31st push: %d, Retry-After %q", res.code, res.header.Get("Retry-After"))
	}
	// Reads are not limited.
	if res := c.do("GET", "/api/items", "", ""); res.code != 200 {
		t.Fatalf("list while limited: %d", res.code)
	}
}

// TestLimiterPruneKeepsLiveBuckets checks that pruning never refills a
// bucket that is still in use.
func TestLimiterPruneKeepsLiveBuckets(t *testing.T) {
	l := newLimiter(10, 10)
	l.allow("prime", t0) // the first call prunes and starts the one-minute timer
	for range 10 {
		l.allow("k", t0.Add(50*time.Second))
	}
	pruneAt := t0.Add(61*time.Second + time.Millisecond)
	l.allow("other", pruneAt) // more than a minute after the last prune: prunes
	if !l.lastPrune.Equal(pruneAt) {
		t.Fatalf("no prune ran: last prune %v", l.lastPrune)
	}
	if _, ok := l.buckets["prime"]; ok {
		t.Fatal("a bucket idle for 61 s was kept")
	}
	if _, ok := l.buckets["k"]; !ok {
		t.Fatal("a bucket used 11 s ago was pruned")
	}
	// 11 s after draining, at 10/min, exactly one token has come back.
	if ok, _ := l.allow("k", t0.Add(61*time.Second+time.Millisecond)); !ok {
		t.Fatal("the refilled token was refused")
	}
	if ok, _ := l.allow("k", t0.Add(61*time.Second+time.Millisecond)); ok {
		t.Fatal("pruning refilled the bucket")
	}
}

func TestSilentHandlerIsLoggedAs200(t *testing.T) {
	logs := &syncBuffer{}
	s := &srv{Deps: Deps{Clock: clock.NewFake(t0), Log: slog.New(slog.NewJSONHandler(logs, nil))}, scheme: "http"}
	h := s.outer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/x", nil))
	if !strings.Contains(logs.String(), `"status":200`) {
		t.Fatalf("log %s", logs.String())
	}
}

func TestLimiterForgetsIdleBuckets(t *testing.T) {
	l := newLimiter(10, 10)
	now := t0
	for i := range 100 {
		l.allow("k"+itoa(int64(i)), now)
	}
	l.allow("fresh", now.Add(2*time.Minute))
	if len(l.buckets) != 1 {
		t.Fatalf("%d buckets after idle time, want 1", len(l.buckets))
	}
}

func TestLogsHoldNoContent(t *testing.T) {
	a := newApp(t)
	c := a.loggedIn()
	const marker = "MARKER-7f3a9c"
	item := decode[itemJSON](t, c.push(marker+" secret text").body)
	c.do("GET", "/api/items?q="+marker, "", "")
	c.do("GET", "/api/items/"+item.ID+"/raw", "", "")
	c.do("PATCH", "/api/items/"+item.ID, "application/json", `{"pinned":true}`)
	c.do("PATCH", "/api/items/"+item.ID, "application/json", `{"note":"`+marker+` note"}`)
	header := base64.StdEncoding.EncodeToString([]byte(marker + " header note"))
	req := c.request("POST", "/api/items", "text/plain; charset=utf-8", "with a note")
	req.Header.Set("X-Note", header)
	if got := decode[itemJSON](t, c.send(req).body); got.Note != marker+" header note" {
		t.Fatalf("created %+v", got)
	}
	logs := a.logs.String()
	if strings.Contains(logs, marker) || strings.Contains(logs, header) {
		t.Fatalf("log contains item text, a note or a search query:\n%s", logs)
	}
	if strings.Contains(logs, c.cookies["__Host-beclip_session"].Value) {
		t.Fatal("log contains the session token")
	}
	if strings.Contains(logs, item.ID) {
		t.Fatal("log contains a raw path")
	}
	for _, want := range []string{
		`"route":"POST /api/items","status":201`,
		`"route":"GET /api/items","status":200`,
		`"route":"GET /api/items/{id}/raw","status":200`,
		`"route":"PATCH /api/items/{id}","status":200`,
		`"ip":"203.0.113.7"`,
	} {
		if !strings.Contains(logs, want) {
			t.Errorf("log lacks %s", want)
		}
	}
}

func TestUnmatchedRouteIsLoggedAsUnmatched(t *testing.T) {
	a := newApp(t)
	a.client().do("GET", "/secret/path?token=abc", "", "")
	logs := a.logs.String()
	if !strings.Contains(logs, `"route":"unmatched","status":404`) || strings.Contains(logs, "secret") || strings.Contains(logs, "abc") {
		t.Fatalf("logs %s", logs)
	}
}
