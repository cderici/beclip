package server

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/descope/virtualwebauthn"

	"github.com/cderici/beclip/internal/auth"
	"github.com/cderici/beclip/internal/clock"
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
	handler http.Handler
}

func newApp(t *testing.T, authMods ...func(*auth.Config)) *app {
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
	for _, m := range authMods {
		m(&cfg)
	}
	a, err := auth.New(db.Auth(), clk, cfg)
	if err != nil {
		t.Fatal(err)
	}
	h := New(Deps{Origin: testOrigin, Ready: db.Ping, Auth: a})
	return &app{t: t, db: db, raw: raw, clock: clk, auth: a, handler: h}
}

// client is a browser: it keeps cookies and sends the Origin header.
type client struct {
	app     *app
	cookies map[string]*http.Cookie
	origin  string
	authr   virtualwebauthn.Authenticator
	cred    virtualwebauthn.Credential
}

func (a *app) client() *client {
	return &client{
		app: a, cookies: map[string]*http.Cookie{}, origin: testOrigin,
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
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = "203.0.113.7:4242"
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if c.origin != "" {
		req.Header.Set("Origin", c.origin)
	}
	for _, ck := range c.cookies {
		req.AddCookie(&http.Cookie{Name: ck.Name, Value: ck.Value})
	}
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
