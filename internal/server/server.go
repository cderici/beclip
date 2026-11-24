// Package server is BeClip's HTTP adapter: it routes requests and
// translates them into calls on the rest of the application.
package server

import (
	"context"
	"net/http"
)

// Deps are the parts the HTTP layer calls.
type Deps struct {
	// Ready reports whether the service can serve requests.
	Ready func(context.Context) error
}

// New returns the HTTP handler for the whole service.
func New(d Deps) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeText(w, http.StatusOK, "ok")
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if err := d.Ready(r.Context()); err != nil {
			writeText(w, http.StatusServiceUnavailable, "not ready")
			return
		}
		writeText(w, http.StatusOK, "ready")
	})
	return mux
}

func writeText(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}
