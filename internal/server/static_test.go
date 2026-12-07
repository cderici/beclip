package server

import (
	"strings"
	"testing"
	"testing/fstest"
)

var testAssets = fstest.MapFS{
	"index.html":              {Data: []byte("<!doctype html><title>BeClip</title>")},
	"style.css":               {Data: []byte("body{}")},
	"favicon.svg":             {Data: []byte("<svg/>")},
	"manifest.webmanifest":    {Data: []byte(`{"name":"BeClip"}`)},
	"icons/icon-192.png":      {Data: []byte("PNG192")},
	"fonts/geist-latin.woff2": {Data: []byte("wOF2")},
	"fonts/OFL-Geist.txt":     {Data: []byte("license")},
	"dist/app.js":             {Data: []byte("console.log(1)")},
	"dist/sw.js":              {Data: []byte("self.onfetch=null")},
}

func TestWebPageFiles(t *testing.T) {
	a := newApp(t)
	c := a.client()
	cases := []struct{ path, ctype, body string }{
		{"/", "text/html; charset=utf-8", "<!doctype html><title>BeClip</title>"},
		{"/enroll", "text/html; charset=utf-8", "<!doctype html><title>BeClip</title>"},
		{"/app.js", "text/javascript; charset=utf-8", "console.log(1)"},
		{"/style.css", "text/css; charset=utf-8", "body{}"},
		{"/favicon.svg", "image/svg+xml", "<svg/>"},
		{"/sw.js", "text/javascript; charset=utf-8", "self.onfetch=null"},
		{"/manifest.webmanifest", "application/manifest+json", `{"name":"BeClip"}`},
		{"/icons/icon-192.png", "image/png", "PNG192"},
	}
	for _, tc := range cases {
		res := c.do("GET", tc.path, "", "")
		if res.code != 200 || res.body != tc.body || res.header.Get("Content-Type") != tc.ctype ||
			res.header.Get("Cache-Control") != "no-cache" || res.header.Get("Content-Security-Policy") != wantCSP {
			t.Errorf("%s: %d %q %v", tc.path, res.code, res.body, res.header)
		}
	}
	// Only the exact root serves the page; other paths are 404.
	if res := c.do("GET", "/index.html", "", ""); res.code != 404 {
		t.Errorf("/index.html: %d", res.code)
	}
}

func TestMissingBundleIs500(t *testing.T) {
	a := newApp(t, func(d *Deps) { d.Assets = fstest.MapFS{"index.html": {Data: []byte("x")}} })
	res := a.client().do("GET", "/app.js", "", "")
	if res.code != 500 || !strings.Contains(a.logs.String(), `"msg":"web page file missing","file":"dist/app.js"`) {
		t.Fatalf("%d, logs %s", res.code, a.logs.String())
	}
}

func TestFonts(t *testing.T) {
	c := newApp(t).client()
	res := c.do("GET", "/fonts/geist-latin.woff2", "", "")
	if res.code != 200 || res.body != "wOF2" || res.header.Get("Content-Type") != "font/woff2" ||
		res.header.Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Fatalf("font: %d %q %v", res.code, res.body, res.header)
	}
	// Only existing .woff2 files under fonts/ are served.
	for _, path := range []string{
		"/fonts/missing.woff2",
		"/fonts/OFL-Geist.txt",
		"/fonts/%2e%2e%2fstyle.css",
		"/fonts/..%2findex.html",
		"/fonts/Geist-Latin.woff2",
	} {
		if res := c.do("GET", path, "", ""); res.code != 404 || strings.Contains(res.body, "body{}") || strings.Contains(res.body, "doctype") {
			t.Errorf("%s: %d %q", path, res.code, res.body)
		}
	}
}

func TestOnlyListedIconsAreServed(t *testing.T) {
	c := newApp(t).client()
	for _, path := range []string{"/icons/icon-64.png", "/icons/%2e%2e%2findex.html", "/icons/favicon.svg"} {
		if res := c.do("GET", path, "", ""); res.code != 404 || strings.Contains(res.body, "doctype") {
			t.Errorf("%s: %d %q", path, res.code, res.body)
		}
	}
}

// TestShareFallback checks the answer to a share no service worker caught:
// with no Origin and no session, any body is read and dropped, and the app
// is sent to its page with a message.
func TestShareFallback(t *testing.T) {
	a := newApp(t)
	anon := a.client()
	anon.origin = ""
	// The test app's drain limit is 1 MiB + 64 KiB; 2 MiB is past it.
	for _, body := range []string{"", strings.Repeat("x", 2<<20)} {
		res := anon.do("POST", "/share", "multipart/form-data; boundary=B", body)
		if res.code != 303 || res.header.Get("Location") != "/?share=failed" {
			t.Errorf("%d-byte body: %d %v", len(body), res.code, res.header)
		}
	}
	if list := decode[listResp](t, a.loggedIn().do("GET", "/api/items", "", "").body); len(list.Items) != 0 {
		t.Fatalf("the fallback stored something: %+v", list.Items)
	}
}
