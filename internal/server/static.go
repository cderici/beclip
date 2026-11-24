package server

import (
	"io/fs"
	"net/http"
	"strconv"
)

// asset serves one file of the web page from Deps.Assets.
func (s *srv) asset(w http.ResponseWriter, name, contentType string) {
	b, err := fs.ReadFile(s.Assets, name)
	if err != nil {
		s.Log.Error("web page file missing", "file", name, "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b)
}

func (s *srv) page(w http.ResponseWriter, r *http.Request) {
	s.asset(w, "index.html", "text/html; charset=utf-8")
}

func (s *srv) script(w http.ResponseWriter, r *http.Request) {
	s.asset(w, "dist/app.js", "text/javascript; charset=utf-8")
}

func (s *srv) styles(w http.ResponseWriter, r *http.Request) {
	s.asset(w, "style.css", "text/css; charset=utf-8")
}
