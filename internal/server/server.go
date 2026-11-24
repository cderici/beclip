// Package server is BeClip's HTTP adapter: it routes requests and
// translates them into calls on the rest of the application.
package server

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/cderici/beclip/internal/auth"
	"github.com/cderici/beclip/internal/items"
)

// Auth is what the HTTP layer needs from the auth service.
type Auth interface {
	BeginRegistration(ctx context.Context, token, label string) (auth.Ceremony, error)
	FinishRegistration(ctx context.Context, ceremonyID string, body io.Reader, userAgent, ip string) (auth.NewSession, error)
	BeginLogin(ctx context.Context) (auth.Ceremony, error)
	FinishLogin(ctx context.Context, ceremonyID string, body io.Reader, userAgent, ip string) (auth.NewSession, error)
	ValidateSession(ctx context.Context, token string) (auth.Session, error)
	Logout(ctx context.Context, token, ip string) error
	CreateEnrollmentFor(ctx context.Context, userID int64, ip string) (string, time.Time, error)
}

// Items is what the HTTP layer needs from the item service.
type Items interface {
	List(ctx context.Context, userID int64, before string, limit int) ([]items.View, string, error)
	Search(ctx context.Context, userID int64, q, before string, limit int) ([]items.View, string, error)
	Create(ctx context.Context, userID int64, source string, content []byte) (items.View, bool, error)
	Raw(ctx context.Context, userID int64, id string) (items.View, []byte, error)
	Update(ctx context.Context, userID int64, id string, p items.Patch) (items.View, error)
	Delete(ctx context.Context, userID int64, id string) error
	Clear(ctx context.Context, userID int64) (int, error)
	MaxTextBytes() int64
}

// Clock tells the time.
type Clock interface {
	Now() time.Time
}

// Deps are the parts and settings the HTTP layer uses.
type Deps struct {
	// Origin is the public origin, e.g. "https://clip.example.com".
	Origin string
	// TrustedProxies are the proxies whose X-Forwarded-* headers count.
	TrustedProxies []netip.Prefix
	// Ready reports whether the service can serve requests.
	Ready func(context.Context) error
	Auth  Auth
	Items Items
	Clock Clock
	Log   *slog.Logger
}

type access int

const (
	public  access = iota // no session needed
	session               // a valid session cookie is needed
)

type limit int

const (
	noLimit    limit = iota
	authLimit        // per client IP: login and registration attempts
	createItem       // per user: adding items
)

// route is one entry of the routing table. Changing routes (POST, PATCH,
// DELETE) also need a matching Origin header.
type route struct {
	method  string
	pattern string
	access  access
	limit   limit
	handle  func(s *srv, w http.ResponseWriter, r *http.Request)
}

func (rt route) changing() bool {
	return rt.method != http.MethodGet && rt.method != http.MethodHead
}

// routes is the whole API. Tests walk it to check access rules.
var routes = []route{
	{"GET", "/healthz", public, noLimit, (*srv).healthz},
	{"GET", "/readyz", public, noLimit, (*srv).readyz},
	{"POST", "/auth/webauthn/register/begin", public, authLimit, (*srv).registerBegin},
	{"POST", "/auth/webauthn/register/finish", public, authLimit, (*srv).registerFinish},
	{"POST", "/auth/webauthn/login/begin", public, authLimit, (*srv).loginBegin},
	{"POST", "/auth/webauthn/login/finish", public, authLimit, (*srv).loginFinish},
	{"POST", "/auth/logout", session, noLimit, (*srv).logout},
	{"POST", "/api/enrollments", session, noLimit, (*srv).createEnrollment},
	{"GET", "/api/items", session, noLimit, (*srv).listItems},
	{"POST", "/api/items", session, createItem, (*srv).createItem},
	{"DELETE", "/api/items", session, noLimit, (*srv).clearItems},
	{"GET", "/api/items/{id}/raw", session, noLimit, (*srv).rawItem},
	{"PATCH", "/api/items/{id}", session, noLimit, (*srv).updateItem},
	{"DELETE", "/api/items/{id}", session, noLimit, (*srv).deleteItem},
}

type srv struct {
	Deps
	scheme   string // scheme of Origin
	limiters map[limit]*limiter
}

// New returns the HTTP handler for the whole service.
func New(d Deps) http.Handler {
	if d.Log == nil {
		d.Log = discardLogger
	}
	s := &srv{
		Deps:   d,
		scheme: strings.SplitN(d.Origin, "://", 2)[0],
		limiters: map[limit]*limiter{
			authLimit:  newLimiter(10, 10),
			createItem: newLimiter(120, 30),
		},
	}
	mux := http.NewServeMux()
	for _, rt := range routes {
		name := rt.method + " " + rt.pattern
		var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { rt.handle(s, w, r) })
		switch rt.limit {
		case authLimit:
			h = s.rateLimited(s.limiters[authLimit], func(r *http.Request) string { return ipKey(info(r).ip) }, h)
		case createItem:
			h = s.rateLimited(s.limiters[createItem], func(r *http.Request) string {
				return "user:" + itoa(sessionFrom(r.Context()).UserID)
			}, h)
		}
		if rt.access == session {
			h = s.requireSession(h)
		}
		if rt.changing() {
			h = s.requireOrigin(h)
		}
		inner := h
		mux.Handle(name, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			info(r).route = name
			inner.ServeHTTP(w, r)
		}))
	}
	return s.outer(mux)
}

func (s *srv) healthz(w http.ResponseWriter, r *http.Request) {
	writeText(w, http.StatusOK, "ok")
}

func (s *srv) readyz(w http.ResponseWriter, r *http.Request) {
	if err := s.Ready(r.Context()); err != nil {
		writeText(w, http.StatusServiceUnavailable, "not ready")
		return
	}
	writeText(w, http.StatusOK, "ready")
}

func writeText(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeRawJSON writes JSON that is already encoded.
func writeRawJSON(w http.ResponseWriter, status int, b []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
