package web

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

func read(t *testing.T, name string) string {
	t.Helper()
	b, err := fs.ReadFile(Files, name)
	if err != nil {
		t.Fatalf("%s: %v (run \"make build\" to produce the bundle)", name, err)
	}
	return string(b)
}

// TestPageFitsTheCSP checks that the page needs nothing the
// Content-Security-Policy forbids: no inline scripts, inline styles or
// inline event handlers, and only same-origin resources.
func TestPageFitsTheCSP(t *testing.T) {
	html := read(t, "index.html")
	for _, m := range regexp.MustCompile(`(?s)<script\b([^>]*)>(.*?)</script>`).FindAllStringSubmatch(html, -1) {
		if !strings.Contains(m[1], `src="/`) || strings.TrimSpace(m[2]) != "" {
			t.Errorf("inline or foreign script: %q", m[0])
		}
	}
	for _, bad := range []string{"<style", " style=", " onclick=", " onload=", "javascript:", "http://", "https://"} {
		if strings.Contains(html, bad) {
			t.Errorf("index.html contains %q", bad)
		}
	}
	if !strings.Contains(html, `<script type="module" src="/app.js"></script>`) ||
		!strings.Contains(html, `<link rel="stylesheet" href="/style.css">`) {
		t.Error("index.html does not load /app.js and /style.css")
	}
}

// TestBundleIsBuilt checks that the embedded bundle exists and is the
// page script, so a binary never ships without it.
func TestBundleIsBuilt(t *testing.T) {
	js := read(t, "dist/app.js")
	for _, want := range []string{"/api/events", "/auth/webauthn/login/begin", "ClipboardItem"} {
		if !strings.Contains(js, want) {
			t.Errorf("dist/app.js lacks %q", want)
		}
	}
	if strings.Contains(js, "eval(") || strings.Contains(js, "new Function(") {
		t.Error("dist/app.js uses eval, which the CSP forbids")
	}
}

// TestFontsCarryTheirLicenses checks that every embedded font family ships
// with its SIL Open Font License text.
func TestFontsCarryTheirLicenses(t *testing.T) {
	fonts, err := fs.Glob(Files, "fonts/*.woff2")
	if err != nil || len(fonts) != 6 {
		t.Fatalf("fonts %q %v", fonts, err)
	}
	license := map[string]string{"inter": "OFL-Inter.txt", "geist": "OFL-Geist.txt", "jetbrains": "OFL-JetBrainsMono.txt"}
	for _, f := range fonts {
		family := strings.SplitN(strings.TrimPrefix(f, "fonts/"), "-", 2)[0]
		name, ok := license[family]
		if !ok {
			t.Errorf("%s: no license known for family %q", f, family)
			continue
		}
		if text := read(t, "fonts/"+name); !strings.Contains(text, "SIL Open Font License, Version 1.1") {
			t.Errorf("%s does not hold the OFL text", name)
		}
	}
}
