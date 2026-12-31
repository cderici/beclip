package server

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/descope/virtualwebauthn"

	"github.com/cderici/beclip/internal/auth"
	"github.com/cderici/beclip/internal/clock"
	"github.com/cderici/beclip/internal/events"
	"github.com/cderici/beclip/internal/items"
	"github.com/cderici/beclip/internal/seal"
	"github.com/cderici/beclip/internal/store"
)

const testOrigin = "https://clip.example.com"

var testRP = virtualwebauthn.RelyingParty{ID: "clip.example.com", Name: "BeClip", Origin: testOrigin}

var t0 = time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)

// app is the real HTTP stack over a real database, with a fake clock.
type app struct {
	t       *testing.T
	db      *store.DB
	raw     *sql.DB
	clock   *clock.Fake
	auth    *auth.Service
	items   *items.Service
	hub     *events.Hub
	logs    *syncBuffer
	handler *Server
}

// testProxy is the trusted proxy every test request passes through.
const testProxy = "10.0.0.1"

type hubPublisher struct{ hub *events.Hub }

func (p hubPublisher) Publish(userID int64, ev items.Event) {
	p.hub.Publish(userID, events.Event{Type: ev.Type, Data: ev})
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// appOptions change the settings of a test app; nil fields change nothing.
type appOptions struct {
	auth  func(*auth.Config)
	items func(*items.Config)
	deps  func(*Deps)
}

func newApp(t *testing.T, mod ...func(*Deps)) *app {
	t.Helper()
	return newAppWith(t, appOptions{deps: func(d *Deps) {
		for _, m := range mod {
			m(d)
		}
	}})
}

func newAppWith(t *testing.T, o appOptions) *app {
	t.Helper()
	path := filepath.Join(t.TempDir(), "beclip.db")
	db, err := store.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	clk := clock.NewFake(t0)
	cfg := auth.DefaultConfig("clip.example.com", testOrigin)
	if o.auth != nil {
		o.auth(&cfg)
	}
	a, err := auth.New(db.Auth(), clk, cfg)
	if err != nil {
		t.Fatal(err)
	}
	s, err := seal.New(bytes.Repeat([]byte{5}, seal.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	hub := events.New()
	icfg := items.Config{RetentionItems: 500, RetentionDays: 30, SensitiveTTL: 15 * time.Minute, MaxTextBytes: 1 << 20, MaxFileBytes: 1 << 20}
	if o.items != nil {
		o.items(&icfg)
	}
	it, err := items.New(context.Background(), db.Items(), s, hubPublisher{hub}, clk, icfg)
	if err != nil {
		t.Fatal(err)
	}
	logs := &syncBuffer{}
	d := Deps{
		Origin:         testOrigin,
		TrustedProxies: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")},
		Ready:          db.Ping,
		Auth:           a,
		Items:          it,
		Hub:            hub,
		Clock:          clk,
		Assets:         testAssets,
		Log:            slog.New(slog.NewJSONHandler(logs, nil)),
	}
	if o.deps != nil {
		o.deps(&d)
	}
	return &app{t: t, db: db, raw: raw, clock: clk, auth: a, items: it, hub: hub, logs: logs, handler: New(d)}
}

// client is a browser: it keeps cookies and sends the Origin header.
type client struct {
	app     *app
	cookies map[string]*http.Cookie
	origin  string
	ip      string // the client address the proxy reports
	authr   virtualwebauthn.Authenticator
	cred    virtualwebauthn.Credential
}

func (a *app) client() *client {
	return &client{
		app: a, cookies: map[string]*http.Cookie{}, origin: testOrigin, ip: "203.0.113.7",
		authr: virtualwebauthn.NewAuthenticator(),
		cred:  virtualwebauthn.NewCredential(virtualwebauthn.KeyTypeEC2),
	}
}

type response struct {
	code    int
	body    string
	header  http.Header
	cookies []*http.Cookie
}

func (c *client) do(method, path, contentType, body string) response {
	c.app.t.Helper()
	return c.send(c.request(method, path, contentType, body))
}

// send serves a request made with c.request and keeps the cookies it sets.
func (c *client) send(req *http.Request) response {
	c.app.t.Helper()
	rec := httptest.NewRecorder()
	c.app.handler.ServeHTTP(rec, req)
	res := rec.Result()
	b, _ := io.ReadAll(res.Body)
	for _, ck := range res.Cookies() {
		if ck.MaxAge < 0 {
			delete(c.cookies, ck.Name)
		} else {
			c.cookies[ck.Name] = ck
		}
	}
	return response{code: rec.Code, body: string(b), header: res.Header, cookies: res.Cookies()}
}

// request builds a request from this client, as the proxy forwards it.
func (c *client) request(method, path, contentType, body string) *http.Request {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = testProxy + ":4242"
	req.Header.Set("X-Forwarded-For", c.ip)
	req.Header.Set("X-Forwarded-Proto", "https")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if c.origin != "" {
		req.Header.Set("Origin", c.origin)
	}
	for _, ck := range c.cookies {
		req.AddCookie(&http.Cookie{Name: ck.Name, Value: ck.Value})
	}
	return req
}

func (c *client) postJSON(path, body string) response {
	return c.do("POST", path, "application/json", body)
}

// register enrolls this client's passkey with an enrollment token over HTTP.
func (c *client) register(token, label string) response {
	c.app.t.Helper()
	res := c.postJSON("/auth/webauthn/register/begin", `{"token":"`+token+`","label":"`+label+`"}`)
	if res.code != 200 {
		return res
	}
	ao, err := virtualwebauthn.ParseAttestationOptions(res.body)
	if err != nil {
		c.app.t.Fatal(err)
	}
	att := virtualwebauthn.CreateAttestationResponse(testRP, c.authr, c.cred, *ao)
	res = c.postJSON("/auth/webauthn/register/finish", att)
	if res.code == 204 {
		c.authr.Options.UserHandle = []byte(ao.UserID)
		c.authr.AddCredential(c.cred)
	}
	return res
}

// login signs in with this client's passkey over HTTP.
func (c *client) login() response {
	c.app.t.Helper()
	res := c.postJSON("/auth/webauthn/login/begin", "")
	if res.code != 200 {
		return res
	}
	ao, err := virtualwebauthn.ParseAssertionOptions(res.body)
	if err != nil {
		c.app.t.Fatal(err)
	}
	return c.postJSON("/auth/webauthn/login/finish", virtualwebauthn.CreateAssertionResponse(testRP, c.authr, c.cred, *ao))
}

func (a *app) enrollToken() string {
	a.t.Helper()
	tok, _, err := a.auth.CreateEnrollment(context.Background(), "owner", "local")
	if err != nil {
		a.t.Fatal(err)
	}
	return tok
}

// loggedIn returns a client with a registered passkey and a session.
func (a *app) loggedIn() *client {
	a.t.Helper()
	c := a.client()
	if res := c.register(a.enrollToken(), "laptop"); res.code != 204 {
		a.t.Fatalf("register: %d %s", res.code, res.body)
	}
	return c
}

func findCookie(cs []*http.Cookie, name string) *http.Cookie {
	for _, c := range cs {
		if c.Name == name {
			return c
		}
	}
	return nil
}
