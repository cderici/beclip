package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image/png"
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
	if sw := read(t, "dist/sw.js"); !strings.Contains(sw, "/share") || !strings.Contains(sw, "beclip-share") {
		t.Error("dist/sw.js is not the share worker")
	}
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

// TestManifestIsInstallable checks the manifest against Chrome's install
// criteria (a name, start_url, a standalone display, 192 px and 512 px
// icons) and that every icon it lists is embedded, is a PNG and has the
// size it declares.
func TestManifestIsInstallable(t *testing.T) {
	if !strings.Contains(read(t, "index.html"), `<link rel="manifest" href="/manifest.webmanifest">`) {
		t.Error("index.html does not link the manifest")
	}
	var m struct {
		ID                        string `json:"id"`
		Name                      string `json:"name"`
		ShortName                 string `json:"short_name"`
		StartURL                  string `json:"start_url"`
		Scope                     string `json:"scope"`
		Display                   string `json:"display"`
		ThemeColor                string `json:"theme_color"`
		BackgroundColor           string `json:"background_color"`
		PreferRelatedApplications *bool  `json:"prefer_related_applications"`
		ShareTarget               struct {
			Action, Method, Enctype string
			Params                  struct {
				Title, Text, URL string
				Files            []struct {
					Name   string
					Accept []string
				}
			}
		} `json:"share_target"`
		Icons []struct {
			Src     string `json:"src"`
			Sizes   string `json:"sizes"`
			Type    string `json:"type"`
			Purpose string `json:"purpose"`
		} `json:"icons"`
	}
	if err := json.Unmarshal([]byte(read(t, "manifest.webmanifest")), &m); err != nil {
		t.Fatal(err)
	}
	if m.ID != "/" || m.Name != "BeClip" || m.ShortName != "BeClip" || m.StartURL != "/" || m.Scope != "/" || m.Display != "standalone" ||
		m.ThemeColor != "#0d1422" || m.BackgroundColor != "#0d1422" || m.PreferRelatedApplications != nil {
		t.Errorf("manifest fields %+v", m)
	}
	var got []string
	for _, ic := range m.Icons {
		got = append(got, ic.Sizes+" "+ic.Purpose)
		if ic.Type != "image/png" || !strings.HasPrefix(ic.Src, "/icons/") {
			t.Errorf("icon %+v", ic)
			continue
		}
		img, err := png.Decode(bytes.NewReader([]byte(read(t, strings.TrimPrefix(ic.Src, "/")))))
		if err != nil {
			t.Errorf("%s: %v", ic.Src, err)
			continue
		}
		if b := img.Bounds(); fmt.Sprintf("%dx%d", b.Dx(), b.Dy()) != ic.Sizes {
			t.Errorf("%s is %v, declared %s", ic.Src, b, ic.Sizes)
		}
	}
	if strings.Join(got, ",") != "192x192 any,512x512 any,512x512 maskable" {
		t.Errorf("icons %q", got)
	}
	// Android shares go to /share as a multipart POST: title, text, url and
	// any files in the part "file" (the service worker reads exactly these).
	st := m.ShareTarget
	if st.Action != "/share" || st.Method != "POST" || st.Enctype != "multipart/form-data" ||
		st.Params.Title != "title" || st.Params.Text != "text" || st.Params.URL != "url" ||
		len(st.Params.Files) != 1 || st.Params.Files[0].Name != "file" || strings.Join(st.Params.Files[0].Accept, ",") != "*/*" {
		t.Errorf("share_target %+v", st)
	}
}
