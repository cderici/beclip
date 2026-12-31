// Package server is BeClip's HTTP adapter: it routes requests and
// translates them into calls on the rest of the application.
package server

import (
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/cderici/beclip/internal/auth"
	"github.com/cderici/beclip/internal/clock"
	"github.com/cderici/beclip/internal/events"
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
	SessionStillValid(ctx context.Context, id []byte) (bool, error)
}

// Items is what the HTTP layer needs from the item service.
type Items interface {
	List(ctx context.Context, userID int64, after *items.Cursor, limit int) ([]items.View, *items.Cursor, error)
	Search(ctx context.Context, userID int64, q string, after *items.Cursor, limit int) ([]items.View, *items.Cursor, error)
	Create(ctx context.Context, userID int64, source string, content []byte, note string) (items.View, bool, error)
	Raw(ctx context.Context, userID int64, id string) (items.View, []byte, error)
	CreateFile(ctx context.Context, userID int64, source string, f items.File, note string) (items.View, bool, error)
	MaxFileBytes() int64
	Update(ctx context.Context, userID int64, id string, p items.Patch) (items.View, error)
	Delete(ctx context.Context, userID int64, id string) error
	Clear(ctx context.Context, userID int64) (int, error)
	MaxTextBytes() int64
}

// Hub is what the HTTP layer needs from the event hub.
type Hub interface {
	Subscribe(userID int64, session string, buffer int) *events.Subscription
	CloseSession(session string)
}

// Clock tells the time and makes tickers.
type Clock interface {
	Now() time.Time
	NewTicker(d time.Duration) clock.Ticker
}

// Deps are the parts and settings the HTTP layer uses.
type Deps struct {
	// Origin is the public origin, e.g. "https://clip.example.com".
	Origin string
	// TrustedProxies are the proxies whose X-Forwarded-* headers count.
	TrustedProxies []netip.Prefix
	// Assets holds the web page: index.html, style.css and dist/app.js.
	Assets fs.FS
	// Ready reports whether the service can serve requests.
	Ready func(context.Context) error
	Auth  Auth
	Items Items
	Hub   Hub
	Clock Clock
	Log   *slog.Logger
}

type access int

const (
	public    access = iota // no session needed
	session                 // a valid session cookie is needed
	anyOrigin               // no session and no Origin check: only for the share fallback, which changes nothing
)

type limit int

const (
	noLimit    limit = iota
	authLimit        // per client IP: login and registration attempts
	createItem       // per user: adding items
)

// route is one entry of the routing table. Changing routes (POST, PATCH,
// DELETE) also need a matching Origin header, except anyOrigin routes.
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
	{"GET", "/api/events", session, noLimit, (*srv).streamEvents},
	{"GET", "/{$}", public, noLimit, (*srv).page},
	{"GET", "/enroll", public, noLimit, (*srv).page},
	{"GET", "/app.js", public, noLimit, (*srv).script},
	{"GET", "/style.css", public, noLimit, (*srv).styles},
	{"GET", "/favicon.svg", public, noLimit, (*srv).favicon},
	{"GET", "/fonts/{name}", public, noLimit, (*srv).font},
	{"GET", "/manifest.webmanifest", public, noLimit, (*srv).manifest},
	{"GET", "/icons/{name}", public, noLimit, (*srv).icon},
	{"GET", "/sw.js", public, noLimit, (*srv).worker},
	{"POST", "/share", anyOrigin, noLimit, (*srv).shareFallback},
}

type srv struct {
	Deps
	scheme   string // scheme of Origin
	limiters map[limit]*limiter
	stop     chan struct{} // closed by CloseStreams
	stopOnce sync.Once
	// writeTimeout bounds each write to an event stream (tests shorten it).
	writeTimeout time.Duration
}

// Server is the HTTP handler for the whole service.
type Server struct {
	http.Handler
	s *srv
}

// CloseStreams tells every open event stream to end. Call it when the
// HTTP server shuts down (http.Server.RegisterOnShutdown), because streams
// never end on their own. A stream blocked writing to a client that
// stopped reading ends only when its write deadline passes or its
// connection is closed (http.Server.Close).
func (h *Server) CloseStreams() {
	h.s.stopOnce.Do(func() { close(h.s.stop) })
}

// New returns the HTTP handler for the whole service.
func New(d Deps) *Server {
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
		stop:         make(chan struct{}),
		writeTimeout: streamWriteTimeout,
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
		if rt.changing() && rt.access != anyOrigin {
			h = s.requireOrigin(h)
		}
		inner := h
		mux.Handle(name, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			info(r).route = name
			inner.ServeHTTP(w, r)
		}))
	}
	return &Server{Handler: s.outer(mux), s: s}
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
