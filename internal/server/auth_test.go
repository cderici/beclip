package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/descope/virtualwebauthn"

	"github.com/cderici/beclip/internal/auth"
)

func TestRegisterAndLoginOverHTTP(t *testing.T) {
	a := newApp(t)
	c := a.client()
	res := c.register(a.enrollToken(), "laptop")
	if res.code != 204 {
		t.Fatalf("register: %d %s", res.code, res.body)
	}
	sess := findCookie(res.cookies, "__Host-beclip_session")
	if sess == nil || !sess.HttpOnly || !sess.Secure || sess.SameSite != http.SameSiteStrictMode ||
		sess.Path != "/" || sess.Domain != "" || sess.MaxAge != 30*24*3600 || !sess.Expires.Equal(t0.Add(30*24*time.Hour)) {
		t.Fatalf("session cookie %+v", sess)
	}
	if cer := findCookie(res.cookies, "__Host-beclip_ceremony"); cer == nil || cer.MaxAge != -1 {
		t.Fatalf("ceremony cookie not cleared: %+v", cer)
	}

	// A second browser with the same passkey logs in.
	other := a.client()
	other.authr, other.cred = c.authr, c.cred
	begin := other.postJSON("/auth/webauthn/login/begin", "")
	cer := findCookie(begin.cookies, "__Host-beclip_ceremony")
	if begin.code != 200 || cer == nil || cer.MaxAge != 300 || !cer.HttpOnly || !cer.Secure || cer.SameSite != http.SameSiteStrictMode {
		t.Fatalf("login begin: %d, cookie %+v", begin.code, cer)
	}
	if res := other.login(); res.code != 204 || findCookie(res.cookies, "__Host-beclip_session") == nil {
		t.Fatalf("login: %d %s", res.code, res.body)
	}
}

func TestAuthErrorsOverHTTP(t *testing.T) {
	a := newApp(t)
	c := a.client()
	cases := []struct {
		name, path, body string
		code             int
		msg              string
	}{
		{"bad token", "/auth/webauthn/register/begin", `{"token":"nope","label":"x"}`, 400, "this enrollment link is invalid, used or expired"},
		{"bad label", "/auth/webauthn/register/begin", `{"token":"nope","label":""}`, 400, "the device name must be 1 to 64 characters"},
		{"unknown field", "/auth/webauthn/register/begin", `{"token":"x","label":"y","admin":true}`, 400, "malformed JSON body"},
		{"null body", "/auth/webauthn/register/begin", `null`, 400, "malformed JSON body"},
		{"trailing data", "/auth/webauthn/register/begin", `{"token":"nope","label":"x"} x`, 400, "malformed JSON body"},
		{"two objects", "/auth/webauthn/register/begin", `{"token":"nope","label":"x"}{}`, 400, "malformed JSON body"},
		{"no ceremony", "/auth/webauthn/login/finish", `{}`, 400, "the sign-in attempt expired; please try again"},
	}
	for _, tc := range cases {
		res := c.postJSON(tc.path, tc.body)
		var got struct{ Error string }
		json.Unmarshal([]byte(res.body), &got)
		if res.code != tc.code || got.Error != tc.msg {
			t.Errorf("%s: %d %q, want %d %q", tc.name, res.code, got.Error, tc.code, tc.msg)
		}
	}
	// A garbage assertion with a real ceremony is a verification failure.
	c.postJSON("/auth/webauthn/login/begin", "")
	if res := c.postJSON("/auth/webauthn/login/finish", `{"id":"x"}`); res.code != 401 {
		t.Fatalf("garbage assertion: %d %s", res.code, res.body)
	}
}

func TestLogoutInvalidatesCookie(t *testing.T) {
	a := newApp(t)
	c := a.loggedIn()
	token := c.cookies["__Host-beclip_session"].Value
	res := c.postJSON("/auth/logout", "")
	if res.code != 204 {
		t.Fatalf("logout: %d %s", res.code, res.body)
	}
	if ck := findCookie(res.cookies, "__Host-beclip_session"); ck == nil || ck.MaxAge != -1 {
		t.Fatalf("logout did not clear the cookie: %+v", ck)
	}
	// Replaying the old cookie fails.
	c.cookies["__Host-beclip_session"] = &http.Cookie{Name: "__Host-beclip_session", Value: token}
	if res := c.postJSON("/api/enrollments", ""); res.code != 401 {
		t.Fatalf("old cookie after logout: %d", res.code)
	}
}

func TestExpiredSessionGets401(t *testing.T) {
	a := newApp(t)
	c := a.loggedIn()
	a.clock.Advance(30 * 24 * time.Hour)
	res := c.postJSON("/api/enrollments", "")
	if res.code != 401 || !strings.Contains(res.body, "not logged in") {
		t.Fatalf("expired session: %d %s", res.code, res.body)
	}
	if ck := findCookie(res.cookies, "__Host-beclip_session"); ck == nil || ck.MaxAge != -1 {
		t.Fatalf("invalid session cookie not cleared: %+v", ck)
	}
}

func TestAddDeviceLink(t *testing.T) {
	a := newApp(t)
	c := a.loggedIn()
	res := c.postJSON("/api/enrollments", "")
	var got struct {
		Link      string `json:"link"`
		ExpiresAt string `json:"expires_at"`
	}
	if err := json.Unmarshal([]byte(res.body), &got); err != nil || res.code != 201 {
		t.Fatalf("%d %s", res.code, res.body)
	}
	token, ok := strings.CutPrefix(got.Link, testOrigin+"/enroll#t=")
	if !ok || got.ExpiresAt != "2026-11-23T12:15:00Z" {
		t.Fatalf("link %q expires %q", got.Link, got.ExpiresAt)
	}
	phone := a.client()
	if res := phone.register(token, "phone"); res.code != 204 {
		t.Fatalf("phone registration: %d %s", res.code, res.body)
	}
	var n int
	a.raw.QueryRow("SELECT COUNT(*) FROM passkeys").Scan(&n)
	if n != 2 {
		t.Fatalf("%d passkeys, want 2", n)
	}
}

// TestRouteAccessRules walks the routing table: every session route
// refuses a request without a session, and every changing route refuses a
// missing or foreign Origin, except the share fallback, which changes
// nothing and is the only route without the check.
func TestRouteAccessRules(t *testing.T) {
	a := newApp(t)
	logged := a.loggedIn()
	var exempt []string
	for _, rt := range routes {
		if rt.access == anyOrigin {
			exempt = append(exempt, rt.method+" "+rt.pattern)
			continue
		}
		path := strings.ReplaceAll(strings.ReplaceAll(rt.pattern, "{id}", "01J00000000000000000000000"), "{$}", "")
		if rt.access == session {
			anon := a.client()
			if res := anon.do(rt.method, path, "", ""); res.code != 401 {
				t.Errorf("%s %s without session: %d, want 401", rt.method, path, res.code)
			}
		}
		if rt.changing() {
			for _, origin := range []string{"", "https://evil.example.com", "http://clip.example.com", "https://clip.example.com:443"} {
				logged.origin = origin
				if res := logged.do(rt.method, path, "", ""); res.code != 403 {
					t.Errorf("%s %s with Origin %q: %d, want 403", rt.method, path, origin, res.code)
				}
			}
			logged.origin = testOrigin
		}
	}
	if len(exempt) != 1 || exempt[0] != "POST /share" {
		t.Fatalf("routes without the Origin check: %v, want only POST /share", exempt)
	}
}

func errorOf(t *testing.T, res response) string {
	t.Helper()
	var got struct{ Error string }
	if err := json.Unmarshal([]byte(res.body), &got); err != nil {
		t.Fatalf("body %q: %v", res.body, err)
	}
	return got.Error
}

func TestConflictsOverHTTP(t *testing.T) {
	a := newApp(t)
	firstUserLink := a.enrollToken() // made on an empty database
	c := a.loggedIn()
	other := a.client()
	if res := other.register(firstUserLink, "late"); res.code != 409 ||
		errorOf(t, res) != "this link was for the first account, which already exists" {
		t.Fatalf("first-user link after a user exists: %d %s", res.code, res.body)
	}
	// The same authenticator registering again: it ignores excludeCredentials.
	if res := c.register(a.enrollToken(), "again"); res.code != 409 || errorOf(t, res) != "this passkey is already registered" {
		t.Fatalf("same passkey twice: %d %s", res.code, res.body)
	}
}

func TestCeremonyCapOverHTTP(t *testing.T) {
	a := newAppWith(t, appOptions{auth: func(c *auth.Config) { c.MaxCeremonies = 2 }})
	c := a.loggedIn()
	first := a.client()
	first.authr, first.cred = c.authr, c.cred
	begin := first.postJSON("/auth/webauthn/login/begin", "")
	a.client().postJSON("/auth/webauthn/login/begin", "")
	res := a.client().postJSON("/auth/webauthn/login/begin", "")
	if res.code != 503 || errorOf(t, res) != "too many sign-in attempts in progress; try again later" {
		t.Fatalf("begin at cap: %d %s", res.code, res.body)
	}
	ao, err := virtualwebauthn.ParseAssertionOptions(begin.body)
	if err != nil {
		t.Fatal(err)
	}
	if res := first.postJSON("/auth/webauthn/login/finish", virtualwebauthn.CreateAssertionResponse(testRP, first.authr, first.cred, *ao)); res.code != 204 {
		t.Fatalf("finish of an existing ceremony at cap: %d %s", res.code, res.body)
	}
}

func TestCloneWarningOverHTTP(t *testing.T) {
	a := newApp(t)
	c := a.loggedIn()
	c.cred.Counter = 5
	if res := c.login(); res.code != 204 {
		t.Fatalf("login: %d", res.code)
	}
	c.cred.Counter = 2
	if res := c.login(); res.code != 401 || errorOf(t, res) != "the passkey could not be verified" {
		t.Fatalf("clone warning: %d %s", res.code, res.body)
	}
}

func TestInternalErrorsDontLeak(t *testing.T) {
	a := newApp(t)
	c := a.loggedIn()
	if _, err := a.raw.Exec("ALTER TABLE sessions RENAME TO sessions_gone"); err != nil {
		t.Fatal(err)
	}
	res := c.postJSON("/api/enrollments", "")
	if res.code != 500 || res.body != `{"error":"internal error"}`+"\n" {
		t.Fatalf("session lookup failure: %d %q", res.code, res.body)
	}
	if _, err := a.raw.Exec("ALTER TABLE enrollments RENAME TO enrollments_gone"); err != nil {
		t.Fatal(err)
	}
	res = a.client().postJSON("/auth/webauthn/register/begin", `{"token":"x","label":"y"}`)
	if res.code != 500 || res.body != `{"error":"internal error"}`+"\n" {
		t.Fatalf("enrollment lookup failure: %d %q", res.code, res.body)
	}
}

func TestEmptyOriginIsAlwaysRefused(t *testing.T) {
	a := newApp(t)
	h := New(Deps{Origin: "", Ready: a.db.Ping, Auth: a.auth, Clock: a.clock})
	req := httptest.NewRequest("POST", "/auth/webauthn/login/begin", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	// With no configured origin there is no scheme to match either, so the
	// scheme check refuses the request first.
	if rec.Code != 421 {
		t.Fatalf("header-less request with an empty configured origin: %d", rec.Code)
	}
	// The Origin check alone also refuses it.
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	rec = httptest.NewRecorder()
	(&srv{Deps: Deps{Origin: ""}}).requireOrigin(ok).ServeHTTP(rec, httptest.NewRequest("POST", "/x", nil))
	if rec.Code != 403 {
		t.Fatalf("requireOrigin with an empty configured origin: %d", rec.Code)
	}
}
