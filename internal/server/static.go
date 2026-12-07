package server

import (
	"io"
	"io/fs"
	"net/http"
	"regexp"
	"strconv"
)

// asset serves one file of the web page from Deps.Assets.
func (s *srv) asset(w http.ResponseWriter, name, contentType string) {
	s.file(w, name, contentType, "no-cache")
}

func (s *srv) file(w http.ResponseWriter, name, contentType, cacheControl string) {
	b, err := fs.ReadFile(s.Assets, name)
	if err != nil {
		s.Log.Error("web page file missing", "file", name, "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", cacheControl)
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

func (s *srv) favicon(w http.ResponseWriter, r *http.Request) {
	s.asset(w, "favicon.svg", "image/svg+xml")
}

// fontName matches the names of the font files; it keeps any other path
// out of the embedded files.
var fontName = regexp.MustCompile(`^[a-z0-9-]+\.woff2$`)

// font serves fonts/{name}. A font file never changes in place (a new font
// gets a new name), so browsers may keep it for a year without asking.
func (s *srv) font(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !fontName.MatchString(name) {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	if _, err := fs.Stat(s.Assets, "fonts/"+name); err != nil {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	s.file(w, "fonts/"+name, "font/woff2", "public, max-age=31536000, immutable")
}

// manifest serves the web app manifest that lets browsers install BeClip.
func (s *srv) manifest(w http.ResponseWriter, r *http.Request) {
	s.asset(w, "manifest.webmanifest", "application/manifest+json")
}

// icons are the app icons the manifest lists.
var icons = map[string]bool{"icon-192.png": true, "icon-512.png": true, "icon-maskable-512.png": true}

func (s *srv) icon(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !icons[name] {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	s.asset(w, "icons/"+name, "image/png")
}

// worker serves the service worker that receives shares from other apps.
func (s *srv) worker(w http.ResponseWriter, r *http.Request) {
	s.asset(w, "dist/sw.js", "text/javascript; charset=utf-8")
}

// shareFallback answers a share that no service worker caught (its site
// data was cleared, or it never registered): it reads and drops the body,
// then sends the app to its page with a message. The share itself is
// handled by the service worker, which keeps it for the page to upload.
func (s *srv) shareFallback(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, http.MaxBytesReader(w, r.Body, s.Items.MaxFileBytes()+64<<10))
	http.Redirect(w, r, "/?share=failed", http.StatusSeeOther)
}
