// Package server is BeClip's HTTP adapter: it routes requests and
// translates them into calls on the rest of the application.
package server

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/cderici/beclip/internal/auth"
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

// Deps are the parts the HTTP layer calls.
type Deps struct {
	// Origin is the public origin, e.g. "https://clip.example.com".
	Origin string
	// Ready reports whether the service can serve requests.
	Ready func(context.Context) error
	Auth  Auth
}

type access int

const (
	public  access = iota // no session needed
	session               // a valid session cookie is needed
)

// route is one entry of the routing table. Changing routes (POST, PATCH,
// DELETE) also need a matching Origin header.
type route struct {
	method  string
	pattern string
	access  access
	handle  func(s *srv, w http.ResponseWriter, r *http.Request)
}

func (rt route) changing() bool {
	return rt.method != http.MethodGet && rt.method != http.MethodHead
}

// routes is the whole API. Tests walk it to check access rules.
var routes = []route{
	{"GET", "/healthz", public, (*srv).healthz},
	{"GET", "/readyz", public, (*srv).readyz},
	{"POST", "/auth/webauthn/register/begin", public, (*srv).registerBegin},
	{"POST", "/auth/webauthn/register/finish", public, (*srv).registerFinish},
	{"POST", "/auth/webauthn/login/begin", public, (*srv).loginBegin},
	{"POST", "/auth/webauthn/login/finish", public, (*srv).loginFinish},
	{"POST", "/auth/logout", session, (*srv).logout},
	{"POST", "/api/enrollments", session, (*srv).createEnrollment},
}

type srv struct {
	Deps
}

// New returns the HTTP handler for the whole service.
func New(d Deps) http.Handler {
	s := &srv{Deps: d}
	mux := http.NewServeMux()
	for _, rt := range routes {
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { rt.handle(s, w, r) })
		var handler http.Handler = h
		if rt.access == session {
			handler = s.requireSession(handler)
		}
		if rt.changing() {
			handler = s.requireOrigin(handler)
		}
		mux.Handle(rt.method+" "+rt.pattern, handler)
	}
	return mux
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

// clientIP returns the address of the peer.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
