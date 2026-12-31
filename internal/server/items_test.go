package server

import (
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cderici/beclip/internal/items"
)

type listResp struct {
	Items []itemJSON `json:"items"`
	Next  *string    `json:"next"`
}

func decode[T any](t *testing.T, body string) T {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatalf("decode %q: %v", body, err)
	}
	return v
}

func (c *client) push(text string) response {
	return c.do("POST", "/api/items", "text/plain; charset=utf-8", text)
}

func TestCreateListAndRawOverHTTP(t *testing.T) {
	a := newApp(t)
	c := a.loggedIn()
	res := c.push("hello\r\nworld\x00🙂")
	if res.code != 201 {
		t.Fatalf("create: %d %s", res.code, res.body)
	}
	got := decode[itemJSON](t, res.body)
	text := "hello\r\nworld\x00🙂"
	if got.Kind != "text" || got.MIME != "text/plain; charset=utf-8" || got.Size != int64(len(text)) ||
		got.CreatedAt != "2026-11-23T12:00:00.000Z" || got.ExpiresAt != nil || got.Text == nil || *got.Text != text || got.Preview != nil {
		t.Fatalf("created item %+v", got)
	}
	// The same content again is a bump: 200 and a new id.
	a.clock.Advance(time.Second)
	res = c.push(text)
	bumped := decode[itemJSON](t, res.body)
	if res.code != 200 || bumped.ID == got.ID {
		t.Fatalf("bump: %d %+v", res.code, bumped)
	}

	list := decode[listResp](t, c.do("GET", "/api/items", "", "").body)
	if len(list.Items) != 1 || list.Items[0].ID != bumped.ID || list.Next != nil {
		t.Fatalf("list %+v", list)
	}
	raw := c.do("GET", "/api/items/"+bumped.ID+"/raw", "", "")
	if raw.code != 200 || raw.body != text || raw.header.Get("Content-Type") != "text/plain; charset=utf-8" ||
		raw.header.Get("Cache-Control") != "private, max-age=31536000, immutable" || raw.header.Get("X-Content-Type-Options") != "nosniff" ||
		raw.header.Get("Content-Disposition") != "" {
		t.Fatalf("raw: %d %q %v", raw.code, raw.body, raw.header)
	}
	if res := c.do("GET", "/api/items/"+got.ID+"/raw", "", ""); res.code != 404 {
		t.Fatalf("old id raw: %d", res.code)
	}
}

func TestInlineThresholdOverHTTP(t *testing.T) {
	a := newApp(t)
	c := a.loggedIn()
	exact := strings.Repeat("a", 64<<10)
	if got := decode[itemJSON](t, c.push(exact).body); got.Text == nil || len(*got.Text) != 64<<10 || got.Preview != nil {
		t.Fatal("64 KiB item not inlined")
	}
	over := strings.Repeat("b", 64<<10+1)
	got := decode[itemJSON](t, c.push(over).body)
	if got.Text != nil || got.Preview == nil || *got.Preview != strings.Repeat("b", 1024) {
		t.Fatalf("64 KiB + 1 item: text %v, preview %d bytes", got.Text != nil, len(*got.Preview))
	}
	if raw := c.do("GET", "/api/items/"+got.ID+"/raw", "", ""); raw.body != over {
		t.Fatal("raw of a large item differs")
	}
}

func TestCreateErrors(t *testing.T) {
	a := newAppWith(t, appOptions{items: func(c *items.Config) { c.MaxTextBytes = 10 }})
	c := a.loggedIn()
	cases := []struct {
		name, ctype, body string
		code              int
		msg               string
	}{
		{"empty", "text/plain", "", 400, "the item is empty"},
		{"invalid UTF-8", "text/plain", "\xff\xfe", 400, "the item is not valid UTF-8 text"},
		{"too large", "text/plain", "12345678901", 413, "the item is too large"},
		{"wrong type", "application/json", `"x"`, 415, "send the item as text/plain; charset=utf-8, or a file as multipart/form-data"},
		{"no type", "", "x", 415, "send the item as text/plain; charset=utf-8, or a file as multipart/form-data"},
		{"other charset", "text/plain; charset=latin1", "x", 415, "send the item as text/plain; charset=utf-8, or a file as multipart/form-data"},
	}
	for _, tc := range cases {
		res := c.do("POST", "/api/items", tc.ctype, tc.body)
		if res.code != tc.code || decode[map[string]string](t, res.body)["error"] != tc.msg {
			t.Errorf("%s: %d %s", tc.name, res.code, res.body)
		}
	}
	if res := c.do("POST", "/api/items", "text/plain; charset=UTF-8", "1234567890"); res.code != 201 {
		t.Fatalf("exact limit with upper-case charset: %d %s", res.code, res.body)
	}
}

func TestListPaginationAndSearch(t *testing.T) {
	a := newApp(t)
	c := a.loggedIn()
	ids := map[string]string{}
	for _, s := range []string{"one", "two", "three", "Thirty"} {
		a.clock.Advance(time.Second)
		ids[s] = decode[itemJSON](t, c.push(s).body).ID
	}
	if res := c.do("PATCH", "/api/items/"+ids["two"], "application/json", `{"pinned":true}`); res.code != 200 {
		t.Fatalf("pin: %d", res.code)
	}
	// Pinned first, then newest first; the cursor names the page's last item.
	p1 := decode[listResp](t, c.do("GET", "/api/items?limit=3", "", "").body)
	if got := texts(p1.Items); got != "two,Thirty,three" || p1.Next == nil || *p1.Next != "u."+ids["three"] {
		t.Fatalf("page 1 %s next %v", got, p1.Next)
	}
	p2 := decode[listResp](t, c.do("GET", "/api/items?limit=3&before="+*p1.Next, "", "").body)
	if got := texts(p2.Items); got != "one" || p2.Next != nil {
		t.Fatalf("page 2 %s next %v", got, p2.Next)
	}
	p1b := decode[listResp](t, c.do("GET", "/api/items?limit=1", "", "").body)
	if p1b.Next == nil || *p1b.Next != "p."+ids["two"] {
		t.Fatalf("pinned cursor %v", p1b.Next)
	}
	s := decode[listResp](t, c.do("GET", "/api/items?q=t", "", "").body)
	if got := texts(s.Items); got != "two,Thirty,three" {
		t.Fatalf("search %s", got)
	}
	for _, q := range []string{"limit=0", "limit=201", "limit=x"} {
		if res := c.do("GET", "/api/items?"+q, "", ""); res.code != 400 {
			t.Errorf("%s: %d", q, res.code)
		}
	}
	// A bare item id is not a cursor.
	for _, q := range []string{"before=nope", "before=" + ids["one"], "before=u.01J0000000000000000000000I"} {
		res := c.do("GET", "/api/items?"+q, "", "")
		if res.code != 400 || decode[map[string]string](t, res.body)["error"] != "before must be a cursor from a previous page" {
			t.Errorf("%s: %d %s", q, res.code, res.body)
		}
	}
	empty := c.do("GET", "/api/items?q=zzz", "", "")
	if empty.body != `{"items":[],"next":null}`+"\n" {
		t.Fatalf("empty result %q", empty.body)
	}
}

func TestUpdateDeleteAndClear(t *testing.T) {
	a := newApp(t)
	c := a.loggedIn()
	keep := decode[itemJSON](t, c.push("keep").body)
	drop := decode[itemJSON](t, c.push("drop").body)
	c.push("also drop")

	res := c.do("PATCH", "/api/items/"+keep.ID, "application/json", `{"pinned":true,"sensitive":true}`)
	got := decode[itemJSON](t, res.body)
	if res.code != 200 || !got.Pinned || !got.Sensitive || got.ExpiresAt == nil || *got.ExpiresAt != "2026-11-23T12:15:00.000Z" {
		t.Fatalf("patch: %d %s", res.code, res.body)
	}
	for _, body := range []string{`{"color":"red"}`, `null`, `{"pinned":false} x`, `{"pinned":false}{"pinned":true}`} {
		if res := c.do("PATCH", "/api/items/"+keep.ID, "application/json", body); res.code != 400 {
			t.Fatalf("%s: %d", body, res.code)
		}
	}
	after := decode[listResp](t, c.do("GET", "/api/items", "", "").body)
	if i := slices.IndexFunc(after.Items, func(it itemJSON) bool { return it.ID == keep.ID }); i < 0 || !after.Items[i].Pinned {
		t.Fatalf("a refused PATCH changed the item: %+v", after.Items)
	}
	if res := c.do("PATCH", "/api/items/01J00000000000000000000000", "application/json", `{"pinned":true}`); res.code != 404 {
		t.Fatalf("patch missing: %d", res.code)
	}
	if res := c.do("DELETE", "/api/items/"+drop.ID, "", ""); res.code != 204 {
		t.Fatalf("delete: %d", res.code)
	}
	if res := c.do("DELETE", "/api/items/"+drop.ID, "", ""); res.code != 404 {
		t.Fatalf("delete again: %d", res.code)
	}
	res = c.do("DELETE", "/api/items", "", "")
	if res.code != 200 || res.body != `{"deleted":1}`+"\n" {
		t.Fatalf("clear: %d %s", res.code, res.body)
	}
	list := decode[listResp](t, c.do("GET", "/api/items", "", "").body)
	if len(list.Items) != 1 || list.Items[0].ID != keep.ID {
		t.Fatalf("after clear %+v", list)
	}
}

// TestNotesOverHTTP checks that PATCH sets, changes and removes a note,
// that the list and a re-added item carry it, and that a note over the
// limit is refused without changing anything.
func TestNotesOverHTTP(t *testing.T) {
	a := newApp(t)
	c := a.loggedIn()
	item := decode[itemJSON](t, c.push("https://example.com/x").body)
	patch := func(body string) response {
		return c.do("PATCH", "/api/items/"+item.ID, "application/json", body)
	}
	listed := func() itemJSON {
		t.Helper()
		l := decode[listResp](t, c.do("GET", "/api/items", "", "").body)
		if len(l.Items) != 1 {
			t.Fatalf("list %+v", l)
		}
		return l.Items[0]
	}

	res := patch(`{"note":" invoice for March "}`)
	if got := decode[itemJSON](t, res.body); res.code != 200 || got.Note != "invoice for March" {
		t.Fatalf("set: %d %s", res.code, res.body)
	}
	if got := listed(); got.Note != "invoice for March" || got.Pinned {
		t.Fatalf("listed %+v", got)
	}
	res = patch(`{"pinned":true,"note":"paid"}`)
	if got := decode[itemJSON](t, res.body); res.code != 200 || got.Note != "paid" || !got.Pinned {
		t.Fatalf("change with pin: %d %s", res.code, res.body)
	}

	over := strings.Repeat("é", 1001)
	res = patch(`{"pinned":false,"note":"` + over + `"}`)
	if res.code != 400 || !strings.Contains(res.body, "the note is too long (at most 1000 characters)") {
		t.Fatalf("too long: %d %s", res.code, res.body)
	}
	if got := listed(); got.Note != "paid" || !got.Pinned {
		t.Fatalf("a refused PATCH changed the item: %+v", got)
	}

	// Adding the same content again keeps the note.
	res = c.push("https://example.com/x")
	if got := decode[itemJSON](t, res.body); res.code != 200 || got.Note != "paid" {
		t.Fatalf("bump: %d %s", res.code, res.body)
	}
	item = listed()

	res = patch(`{"note":""}`)
	if res.code != 200 || strings.Contains(res.body, `"note"`) {
		t.Fatalf("remove: %d %s", res.code, res.body)
	}
	if got := listed(); got.Note != "" {
		t.Fatalf("listed after removal %+v", got)
	}
	if res := patch(`{"note":5}`); res.code != 400 {
		t.Fatalf("a number as note: %d", res.code)
	}
}

// TestCreateWithNoteOverHTTP checks that the X-Note header puts a note on
// a new text and on a new file, and that a header the server can't use is
// refused and nothing is added.
func TestCreateWithNoteOverHTTP(t *testing.T) {
	a := newApp(t)
	c := a.loggedIn()
	fileType, fileBody := multipartBody(t, part{"file", "a.txt", "text/plain", "bytes"})
	text := func(header string) response {
		req := c.request("POST", "/api/items", "text/plain; charset=utf-8", "https://example.com/x")
		req.Header.Set("X-Note", header)
		return c.send(req)
	}
	file := func(header string) response {
		req := c.request("POST", "/api/items", fileType, fileBody)
		req.Header.Set("X-Note", header)
		return c.send(req)
	}
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

	const badHeader = "the X-Note header is not base64 of UTF-8 text"
	for _, tc := range []struct{ name, header, msg string }{
		{"not base64", "for March", badHeader},
		{"no padding", "YQ", badHeader},
		{"not UTF-8", b64("\xff"), badHeader},
		{"too long", b64(strings.Repeat("é", 1001)), "the note is too long (at most 1000 characters)"},
	} {
		for kind, post := range map[string]func(string) response{"text": text, "file": file} {
			if res := post(tc.header); res.code != 400 || decode[map[string]string](t, res.body)["error"] != tc.msg {
				t.Errorf("%s, %s: %d %s", kind, tc.name, res.code, res.body)
			}
		}
	}
	if l := decode[listResp](t, c.do("GET", "/api/items", "", "").body); len(l.Items) != 0 {
		t.Fatalf("a refused note added %+v", l.Items)
	}

	res := text("ZsO8ciBNw6Ryeg==")
	if got := decode[itemJSON](t, res.body); res.code != 201 || got.Note != "für März" || *got.Text != "https://example.com/x" {
		t.Fatalf("text: %d %s", res.code, res.body)
	}
	res = file(b64(" two\nlines "))
	if got := decode[itemJSON](t, res.body); res.code != 201 || got.Note != "two lines" || got.Name != "a.txt" {
		t.Fatalf("file: %d %s", res.code, res.body)
	}
	l := decode[listResp](t, c.do("GET", "/api/items", "", "").body)
	if len(l.Items) != 2 || l.Items[0].Note != "two lines" || l.Items[1].Note != "für März" {
		t.Fatalf("list %+v", l.Items)
	}
}

func TestOtherUsersItemsAreInvisible(t *testing.T) {
	a := newApp(t)
	owner := a.loggedIn()
	item := decode[itemJSON](t, owner.push("mine").body)
	// A second account can't exist in v1, so make the session's user differ
	// by inserting a second user and session directly.
	if _, err := a.raw.Exec(`INSERT INTO users (id, name, created_at, webauthn_handle) VALUES (2, 'x', 0, x'02')`); err != nil {
		t.Fatal(err)
	}
	if _, err := a.raw.Exec(`INSERT INTO sessions (id, user_id, passkey_id, created_at, expires_at, user_agent)
		SELECT ?, 2, id, 0, 9999999999999, 'ua' FROM passkeys LIMIT 1`, hashForTest("other-token")); err != nil {
		t.Fatal(err)
	}
	other := a.client()
	other.cookies["__Host-beclip_session"] = cookie("__Host-beclip_session", "other-token")
	if res := other.do("GET", "/api/items/"+item.ID+"/raw", "", ""); res.code != 404 {
		t.Fatalf("other user's raw: %d", res.code)
	}
	if list := decode[listResp](t, other.do("GET", "/api/items", "", "").body); len(list.Items) != 0 {
		t.Fatalf("other user sees %+v", list)
	}
	if res := other.do("DELETE", "/api/items/"+item.ID, "", ""); res.code != 404 {
		t.Fatalf("other user's delete: %d", res.code)
	}
	if res := other.do("PATCH", "/api/items/"+item.ID, "application/json", `{"note":"x"}`); res.code != 404 {
		t.Fatalf("other user's note: %d", res.code)
	}
}

func texts(list []itemJSON) string {
	var out []string
	for _, it := range list {
		out = append(out, *it.Text)
	}
	return strings.Join(out, ",")
}
