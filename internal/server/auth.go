package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/cderici/beclip/internal/auth"
)

const (
	sessionCookie  = "__Host-beclip_session"
	ceremonyCookie = "__Host-beclip_ceremony"
	maxJSONBody    = 64 << 10
)

type sessionKey struct{}

// sessionFrom returns the session that requireSession stored.
func sessionFrom(ctx context.Context) auth.Session {
	return ctx.Value(sessionKey{}).(auth.Session)
}

// cookie returns a host-only, HTTPS-only cookie that scripts can't read
// and that browsers send only on same-site requests.
func cookie(name, value string) *http.Cookie {
	return &http.Cookie{
		Name: name, Value: value, Path: "/",
		HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode,
	}
}

func clearCookie(w http.ResponseWriter, name string) {
	c := cookie(name, "")
	c.MaxAge = -1
	http.SetCookie(w, c)
}

// requireSession rejects a request without a valid session cookie with 401.
func (s *srv) requireSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(sessionCookie)
		if err != nil {
			writeError(w, http.StatusUnauthorized, "not logged in")
			return
		}
		sess, err := s.Auth.ValidateSession(r.Context(), c.Value)
		if err != nil {
			if !errors.Is(err, auth.ErrInvalidSession) {
				writeError(w, http.StatusInternalServerError, "internal error")
				return
			}
			clearCookie(w, sessionCookie)
			writeError(w, http.StatusUnauthorized, "not logged in")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), sessionKey{}, sess)))
	})
}

// requireOrigin rejects a changing request whose Origin header is missing
// or isn't the public origin, with 403.
func (s *srv) requireOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if o := r.Header.Get("Origin"); o == "" || o != s.Origin {
			writeError(w, http.StatusForbidden, "cross-origin request refused")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// authError maps auth errors to HTTP statuses and client messages.
func (s *srv) authError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, auth.ErrInvalidToken):
		writeError(w, http.StatusBadRequest, "this enrollment link is invalid, used or expired")
	case errors.Is(err, auth.ErrPasskeyExists):
		writeError(w, http.StatusConflict, "this passkey is already registered")
	case errors.Is(err, auth.ErrUserExists):
		writeError(w, http.StatusConflict, "this link was for the first account, which already exists")
	case errors.Is(err, auth.ErrInvalidLabel):
		writeError(w, http.StatusBadRequest, "the device name must be 1 to 64 characters")
	case errors.Is(err, auth.ErrNoCeremony):
		writeError(w, http.StatusBadRequest, "the sign-in attempt expired; please try again")
	case errors.Is(err, auth.ErrBusy):
		writeError(w, http.StatusServiceUnavailable, "too many sign-in attempts in progress; try again later")
	case errors.Is(err, auth.ErrVerification), errors.Is(err, auth.ErrCloneWarning):
		writeError(w, http.StatusUnauthorized, "the passkey could not be verified")
	case errors.Is(err, auth.ErrInvalidSession):
		writeError(w, http.StatusUnauthorized, "not logged in")
	default:
		s.Log.Error("auth request failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
	}
}

// decodeJSON reads a body that is exactly one JSON object with no fields
// beyond those of v. Any other body gets 400.
func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody))
	var raw json.RawMessage
	ok := dec.Decode(&raw) == nil && raw[0] == '{' && dec.Decode(new(json.RawMessage)) == io.EOF
	if ok {
		strict := json.NewDecoder(bytes.NewReader(raw))
		strict.DisallowUnknownFields()
		ok = strict.Decode(v) == nil
	}
	if !ok {
		writeError(w, http.StatusBadRequest, "malformed JSON body")
	}
	return ok
}

func (s *srv) registerBegin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token string `json:"token"`
		Label string `json:"label"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	c, err := s.Auth.BeginRegistration(r.Context(), req.Token, req.Label)
	if err != nil {
		s.authError(w, err)
		return
	}
	writeCeremony(w, c)
}

// writeCeremony sets the ceremony cookie for as long as the server keeps
// the ceremony and sends the options to the browser.
func writeCeremony(w http.ResponseWriter, c auth.Ceremony) {
	ck := cookie(ceremonyCookie, c.ID)
	ck.MaxAge = int(c.TTL / time.Second)
	http.SetCookie(w, ck)
	writeRawJSON(w, http.StatusOK, c.Options)
}

func (s *srv) registerFinish(w http.ResponseWriter, r *http.Request) {
	s.finish(w, r, s.Auth.FinishRegistration)
}

func (s *srv) loginBegin(w http.ResponseWriter, r *http.Request) {
	c, err := s.Auth.BeginLogin(r.Context())
	if err != nil {
		s.authError(w, err)
		return
	}
	writeCeremony(w, c)
}

func (s *srv) loginFinish(w http.ResponseWriter, r *http.Request) {
	s.finish(w, r, s.Auth.FinishLogin)
}

type finishFunc func(ctx context.Context, ceremonyID string, body io.Reader, userAgent, ip string) (auth.NewSession, error)

// finish completes a ceremony named by the ceremony cookie and, on
// success, sets the session cookie.
func (s *srv) finish(w http.ResponseWriter, r *http.Request, f finishFunc) {
	c, err := r.Cookie(ceremonyCookie)
	if err != nil {
		s.authError(w, auth.ErrNoCeremony)
		return
	}
	clearCookie(w, ceremonyCookie)
	body := http.MaxBytesReader(w, r.Body, maxJSONBody)
	sess, err := f(r.Context(), c.Value, body, r.UserAgent(), clientIP(r))
	if err != nil {
		s.authError(w, err)
		return
	}
	sc := cookie(sessionCookie, sess.Token)
	sc.MaxAge = int(sess.TTL / time.Second) // used by browsers; immune to a wrong device clock
	sc.Expires = sess.ExpiresAt             // for clients that only know Expires
	http.SetCookie(w, sc)
	w.WriteHeader(http.StatusNoContent)
}

func (s *srv) logout(w http.ResponseWriter, r *http.Request) {
	c, _ := r.Cookie(sessionCookie) // present: requireSession checked it
	if err := s.Auth.Logout(r.Context(), c.Value, clientIP(r)); err != nil {
		s.authError(w, err)
		return
	}
	s.Hub.CloseSession(sessionStreamKey(sessionFrom(r.Context()).ID))
	clearCookie(w, sessionCookie)
	w.WriteHeader(http.StatusNoContent)
}

func (s *srv) createEnrollment(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r.Context())
	token, expires, err := s.Auth.CreateEnrollmentFor(r.Context(), sess.UserID, clientIP(r))
	if err != nil {
		s.authError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"link":       EnrollLink(s.Origin, token),
		"expires_at": expires.UTC().Format(time.RFC3339),
	})
}

// EnrollLink returns the page URL for an enrollment token. The token is in
// the fragment, so browsers never send it to the server or in a Referer.
func EnrollLink(origin, token string) string {
	return origin + "/enroll#t=" + token
}
