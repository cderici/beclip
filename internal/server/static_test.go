package server

import (
	"strings"
	"testing"
	"testing/fstest"
)

var testAssets = fstest.MapFS{
	"index.html":  {Data: []byte("<!doctype html><title>BeClip</title>")},
	"style.css":   {Data: []byte("body{}")},
	"dist/app.js": {Data: []byte("console.log(1)")},
}

func TestWebPageFiles(t *testing.T) {
	a := newApp(t)
	c := a.client()
	cases := []struct{ path, ctype, body string }{
		{"/", "text/html; charset=utf-8", "<!doctype html><title>BeClip</title>"},
		{"/enroll", "text/html; charset=utf-8", "<!doctype html><title>BeClip</title>"},
		{"/app.js", "text/javascript; charset=utf-8", "console.log(1)"},
		{"/style.css", "text/css; charset=utf-8", "body{}"},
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
