package server

import (
	"bytes"
	"mime/multipart"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"
	"time"
)

var pngBytes = "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"

// part is one part of a multipart body; an empty filename is left out.
type part struct{ field, filename, ctype, body string }

func multipartBody(t *testing.T, parts ...part) (ctype, body string) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for _, p := range parts {
		h := textproto.MIMEHeader{}
		cd := `form-data; name="` + p.field + `"`
		if p.filename != "" {
			cd += `; filename="` + p.filename + `"`
		}
		h.Set("Content-Disposition", cd)
		if p.ctype != "" {
			h.Set("Content-Type", p.ctype)
		}
		pw, err := w.CreatePart(h)
		if err != nil {
			t.Fatal(err)
		}
		pw.Write([]byte(p.body))
	}
	w.Close()
	return w.FormDataContentType(), buf.String()
}

func (c *client) upload(t *testing.T, parts ...part) response {
	t.Helper()
	ctype, body := multipartBody(t, parts...)
	return c.do("POST", "/api/items", ctype, body)
}

func TestCreateFileOverHTTP(t *testing.T) {
	a := newApp(t)
	c := a.loggedIn()
	res := c.upload(t, part{"file", "shot.png", "image/png", pngBytes})
	img := decode[itemJSON](t, res.body)
	if res.code != 201 || img.Kind != "image" || img.MIME != "image/png" || img.Name != "shot.png" || img.Size != int64(len(pngBytes)) ||
		strings.Contains(res.body, `"text"`) || strings.Contains(res.body, `"preview"`) {
		t.Fatalf("image: %d %s", res.code, res.body)
	}
	res = c.upload(t, part{"file", "a %22b%22.csv", "text/csv", "1,2\n"})
	file := decode[itemJSON](t, res.body)
	if res.code != 201 || file.Kind != "file" || file.MIME != "text/csv" || file.Name != `a "b".csv` {
		t.Fatalf("file: %d %s", res.code, res.body)
	}
	// The same bytes again: a bump, with the new name.
	res = c.upload(t, part{"file", "again.csv", "text/csv", "1,2\n"})
	if again := decode[itemJSON](t, res.body); res.code != 200 || again.Name != "again.csv" || again.ID == file.ID {
		t.Fatalf("bump: %d %s", res.code, res.body)
	}
	list := decode[listResp](t, c.do("GET", "/api/items", "", "").body)
	if len(list.Items) != 2 || list.Items[0].Name != "again.csv" || list.Items[1].ID != img.ID || list.Items[1].Text != nil {
		t.Fatalf("list %+v", list.Items)
	}
}

func TestCreateFileErrors(t *testing.T) {
	a := newApp(t)
	c := a.loggedIn()
	big := strings.Repeat("x", 1<<20+1)
	shape := "send one file in a part named file"
	cases := []struct {
		name  string
		parts []part
		code  int
		msg   string
	}{
		{"no part", nil, 400, shape},
		{"wrong field", []part{{"upload", "a.txt", "text/plain", "x"}}, 400, shape},
		{"no filename", []part{{"file", "", "text/plain", "x"}}, 400, shape},
		{"two parts", []part{{"file", "a.txt", "text/plain", "x"}, {"file", "b.txt", "text/plain", "y"}}, 400, shape},
		{"empty", []part{{"file", "a.txt", "text/plain", ""}}, 400, "the item is empty"},
		{"too large", []part{{"file", "big.txt", "text/plain", big}}, 413, "the item is too large"},
	}
	for _, tc := range cases {
		res := c.upload(t, tc.parts...)
		if res.code != tc.code || decode[map[string]string](t, res.body)["error"] != tc.msg {
			t.Errorf("%s: %d %s", tc.name, res.code, res.body)
		}
	}
	if res := c.do("POST", "/api/items", "multipart/form-data", "x"); res.code != 400 ||
		decode[map[string]string](t, res.body)["error"] != "malformed multipart body" {
		t.Errorf("no boundary: %d %s", res.code, res.body)
	}
	// Bodies past the limit plus framing, wherever the excess sits, and a
	// body cut off inside the file.
	ctype := "multipart/form-data; boundary=B"
	head := func(filename string) string {
		return "--B\r\nContent-Disposition: form-data; name=\"file\"; filename=\"" + filename + "\"\r\n\r\n"
	}
	raw := []struct {
		name, body string
		code       int
		msg        string
	}{
		{"huge file name", head(strings.Repeat("n", 1<<20+64<<10+10)) + "x\r\n--B--\r\n", 413, "the item is too large"},
		{"huge second part", head("a.txt") + strings.Repeat("x", 1<<20) + "\r\n--B\r\nX-Pad: " + strings.Repeat("p", 100<<10) + "\r\n\r\ny\r\n--B--\r\n", 413, "the item is too large"},
		{"cut off", head("a.txt") + "hello", 400, "could not read the request body"},
	}
	for _, tc := range raw {
		res := c.do("POST", "/api/items", ctype, tc.body)
		if res.code != tc.code || decode[map[string]string](t, res.body)["error"] != tc.msg {
			t.Errorf("%s: %d %s", tc.name, res.code, res.body)
		}
	}
	if list := decode[listResp](t, c.do("GET", "/api/items", "", "").body); len(list.Items) != 0 {
		t.Fatalf("a refused upload was stored: %+v", list.Items)
	}
}

func TestRawFileHeaders(t *testing.T) {
	a := newApp(t)
	c := a.loggedIn()
	img := decode[itemJSON](t, c.upload(t, part{"file", "shot.png", "image/png", pngBytes}).body)
	ascii := decode[itemJSON](t, c.upload(t, part{"file", "report.pdf", "application/pdf", "%PDF-1"}).body)
	intl := decode[itemJSON](t, c.upload(t, part{"file", "naïve résumé.pdf", "application/pdf", "%PDF-2"}).body)
	quoted := decode[itemJSON](t, c.upload(t, part{"file", "a %22b%22.csv", "text/csv", "q,r\n"}).body)
	cases := []struct {
		id, ctype, disposition, body string
	}{
		{img.ID, "image/png", "", pngBytes},
		{ascii.ID, "application/pdf", `attachment; filename=report.pdf`, "%PDF-1"},
		{intl.ID, "application/pdf", `attachment; filename*=utf-8''na%C3%AFve%20r%C3%A9sum%C3%A9.pdf`, "%PDF-2"},
		{quoted.ID, "text/csv", `attachment; filename="a \"b\".csv"`, "q,r\n"},
	}
	for _, tc := range cases {
		res := c.do("GET", "/api/items/"+tc.id+"/raw", "", "")
		if res.code != 200 || res.body != tc.body || res.header.Get("Content-Type") != tc.ctype ||
			res.header.Get("Content-Disposition") != tc.disposition ||
			res.header.Get("Cache-Control") != "private, max-age=31536000, immutable" {
			t.Errorf("%s: %d %q %v", tc.ctype, res.code, res.body, res.header)
		}
	}
	// Sensitive items stay out of caches.
	if res := c.do("PATCH", "/api/items/"+img.ID, "application/json", `{"sensitive":true}`); res.code != 200 {
		t.Fatalf("patch: %d", res.code)
	}
	if res := c.do("GET", "/api/items/"+img.ID+"/raw", "", ""); res.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("sensitive raw: %v", res.header)
	}
}

// deadlineProbe records the deadlines a handler sets, as a connection
// would accept them.
type deadlineProbe struct {
	*httptest.ResponseRecorder
	read, write time.Time
}

func (p *deadlineProbe) SetReadDeadline(t time.Time) error  { p.read = t; return nil }
func (p *deadlineProbe) SetWriteDeadline(t time.Time) error { p.write = t; return nil }

func near(got, want time.Time) bool {
	d := got.Sub(want)
	return d > -5*time.Second && d < 5*time.Second
}

// TestTransfersGetLongerDeadlines checks that an upload may take 30 s plus
// one second per 64 KiB of the limit, and a download the same for its size.
func TestTransfersGetLongerDeadlines(t *testing.T) {
	a := newApp(t)
	c := a.loggedIn()
	ctype, body := multipartBody(t, part{"file", "a.bin", "application/octet-stream", strings.Repeat("z", 256<<10)})
	up := &deadlineProbe{ResponseRecorder: httptest.NewRecorder()}
	a.handler.ServeHTTP(up, c.request("POST", "/api/items", ctype, body))
	limit := int64(1 << 20) // MaxFileBytes in the test app
	wantUp := time.Now().Add(30*time.Second + time.Duration(limit/(64<<10))*time.Second)
	if up.Code != 201 || !near(up.read, wantUp) || !near(up.write, wantUp) {
		t.Fatalf("upload: %d read %v write %v, want about %v", up.Code, up.read, up.write, wantUp)
	}
	id := decode[itemJSON](t, up.Body.String()).ID

	down := &deadlineProbe{ResponseRecorder: httptest.NewRecorder()}
	a.handler.ServeHTTP(down, c.request("GET", "/api/items/"+id+"/raw", "", ""))
	wantDown := time.Now().Add(30*time.Second + 4*time.Second) // 256 KiB
	if down.Code != 200 || !near(down.write, wantDown) || !down.read.IsZero() {
		t.Fatalf("download: %d read %v write %v, want write about %v", down.Code, down.read, down.write, wantDown)
	}
}

// TestReadPartNeverRegrows checks that the upload buffer is allocated once:
// its capacity stays what readPart gave it, at the limit too.
func TestReadPartNeverRegrows(t *testing.T) {
	const limit = 20 << 20
	for _, n := range []int64{1, 1000, 1 << 20, 3<<20 + 7, limit - 1000, limit - 1, limit} {
		size := n + 300 // a Content-Length with the multipart framing
		if size > limit+1 {
			size = limit + 1
		}
		buf, err := readPart(strings.NewReader(strings.Repeat("z", int(n))), size, limit)
		if err != nil || int64(buf.Len()) != n || int64(buf.Cap()) != size+bytes.MinRead {
			t.Errorf("n=%d: len %d cap %d, want cap %d (%v)", n, buf.Len(), buf.Cap(), size+bytes.MinRead, err)
		}
	}
}
