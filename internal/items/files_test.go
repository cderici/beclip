package items_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/cderici/beclip/internal/items"
)

var (
	pngBytes  = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	jpegBytes = []byte("\xff\xd8\xff\xe0\x00\x10JFIF")
	gifBytes  = []byte("GIF89a\x01\x00\x01\x00")
	webpBytes = []byte("RIFF\x24\x00\x00\x00WEBPVP8 ")
)

func (e *env) createFile(t tb, name, mt string, content []byte) items.View {
	v, _, err := e.svc.CreateFile(context.Background(), e.user, "web", items.File{Name: name, MIME: mt, Content: content}, "")
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestCreateFileKinds(t *testing.T) {
	cases := []struct {
		declared string
		content  []byte
		kind     string
		mime     string
	}{
		{"image/png", pngBytes, items.KindImage, "image/png"},
		{"image/jpeg", jpegBytes, items.KindImage, "image/jpeg"},
		{"image/gif", gifBytes, items.KindImage, "image/gif"},
		{"image/webp", webpBytes, items.KindImage, "image/webp"},
		{"IMAGE/PNG; foo=bar", pngBytes, items.KindImage, "image/png"},
		{"image/png", []byte("not a png at all"), items.KindFile, "image/png"},
		{"image/jpeg", pngBytes, items.KindFile, "image/jpeg"},
		{"image/svg+xml", []byte("<svg/>"), items.KindFile, "image/svg+xml"},
		{"text/csv", []byte("a,b\n"), items.KindFile, "text/csv"},
		{"", []byte("x"), items.KindFile, "application/octet-stream"},
		{"not a type;;", []byte("y"), items.KindFile, "application/octet-stream"},
		{"foo", []byte("z"), items.KindFile, "application/octet-stream"},
		{"*/*", []byte("w"), items.KindFile, "application/octet-stream"},
	}
	for _, tc := range cases {
		e := newEnv(t, defaultConfig())
		v := e.createFile(t, "f", tc.declared, tc.content)
		if v.Kind != tc.kind || v.MIME != tc.mime || v.Size != int64(len(tc.content)) || v.Text != "" || v.Preview != "" || v.Inline {
			t.Errorf("%q: kind %q mime %q size %d text %q preview %q", tc.declared, v.Kind, v.MIME, v.Size, v.Text, v.Preview)
		}
	}
}

func TestFileNamesAreCleaned(t *testing.T) {
	long := strings.Repeat("é", 150) // 300 bytes
	cases := map[string]string{
		"report.pdf":            "report.pdf",
		`C:\Users\me\notes.txt`: "notes.txt",
		"dir/sub/b.txt":         "b.txt",
		"a\x00b\nc\td.txt":      "abcd.txt",
		"a\xffb.txt":            "ab.txt",
		"  spaced name.txt  ":   "spaced name.txt",
		"   ":                   "file",
		"":                      "file",
		"dir/":                  "file",
		long:                    strings.Repeat("é", 127),
		"naïve résumé.pdf":      "naïve résumé.pdf",
	}
	i := 0
	for in, want := range cases {
		e := newEnv(t, defaultConfig())
		v := e.createFile(t, in, "application/pdf", []byte{byte(i)})
		i++
		if v.Name != want || !utf8.ValidString(v.Name) || len(v.Name) > 255 {
			t.Errorf("name %q: got %q, want %q", in, v.Name, want)
		}
	}
}

func TestCreateFileLimits(t *testing.T) {
	e := newEnv(t, defaultConfig())
	ctx := context.Background()
	if _, _, err := e.svc.CreateFile(ctx, e.user, "web", items.File{Name: "a", Content: nil}, ""); !errors.Is(err, items.ErrEmpty) {
		t.Fatalf("empty: %v", err)
	}
	max := make([]byte, e.svc.MaxFileBytes())
	if _, _, err := e.svc.CreateFile(ctx, e.user, "web", items.File{Name: "max", Content: max}, ""); err != nil {
		t.Fatalf("exactly the limit: %v", err)
	}
	if _, _, err := e.svc.CreateFile(ctx, e.user, "web", items.File{Name: "big", Content: append(max, 1)}, ""); !errors.Is(err, items.ErrTooLarge) {
		t.Fatalf("one byte over: %v", err)
	}
}

// TestFileBumpTakesNewNameAndType re-adds the same bytes under another name
// and type: one item remains, with the new name and type and its flags.
func TestFileBumpTakesNewNameAndType(t *testing.T) {
	e := newEnv(t, defaultConfig())
	ctx := context.Background()
	first := e.createFile(t, "data.csv", "text/csv", []byte("1,2,3\n"))
	yes := true
	if _, err := e.svc.Update(ctx, e.user, first.ID, items.Patch{Pinned: &yes}); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(time.Second)
	v, bumped, err := e.svc.CreateFile(ctx, e.user, "web", items.File{Name: "data.bin", MIME: "application/octet-stream", Content: []byte("1,2,3\n")}, "")
	if err != nil || !bumped || v.ID == first.ID || v.Name != "data.bin" || v.MIME != "application/octet-stream" || !v.Pinned {
		t.Fatalf("bump: %+v bumped=%v err=%v", v, bumped, err)
	}
	// The same bytes as text are a separate item.
	e.create(t, e.user, "1,2,3\n")
	list := e.all(t, e.user, 50)
	if len(list) != 2 || list[0].ID != v.ID || list[1].Kind != items.KindText {
		t.Fatalf("list %+v", list)
	}
	got, content, err := e.svc.Raw(ctx, e.user, v.ID)
	if err != nil || string(content) != "1,2,3\n" || got.Name != "data.bin" || got.MIME != "application/octet-stream" {
		t.Fatalf("raw %+v %q %v", got, content, err)
	}
	if _, _, err := e.svc.Raw(ctx, e.user, first.ID); !errors.Is(err, items.ErrNotFound) {
		t.Fatalf("old id: %v", err)
	}
}

func TestRawFileReturnsExactBytes(t *testing.T) {
	e := newEnv(t, defaultConfig())
	bin := []byte{0, 1, 2, 255, '\r', '\n', 0}
	v := e.createFile(t, "blob.bin", "application/octet-stream", bin)
	got, content, err := e.svc.Raw(context.Background(), e.user, v.ID)
	if err != nil || string(content) != string(bin) || got.Name != "blob.bin" || got.Kind != items.KindFile {
		t.Fatalf("raw %+v %q %v", got, content, err)
	}
	if _, _, err := e.svc.Raw(context.Background(), e.other, v.ID); !errors.Is(err, items.ErrNotFound) {
		t.Fatalf("other user: %v", err)
	}
}

func TestSearchMatchesFileNames(t *testing.T) {
	e := newEnv(t, defaultConfig())
	ctx := context.Background()
	e.createFile(t, "Report-Q4.pdf", "application/pdf", []byte("secret inside"))
	e.clock.Advance(time.Second)
	e.create(t, e.user, "q4 plans")
	got, _, err := e.svc.Search(ctx, e.user, "Q4", nil, 10)
	if err != nil || len(got) != 2 || got[0].Text != "q4 plans" || got[1].Name != "Report-Q4.pdf" {
		t.Fatalf("search q4: %+v %v", got, err)
	}
	if got, _, _ := e.svc.Search(ctx, e.user, "secret", nil, 10); len(got) != 0 {
		t.Fatalf("file bytes were searched: %+v", got)
	}
}

// guardRepo fails the test when anything but Raw reads file bytes.
type guardRepo struct {
	items.Repo
	t       *testing.T
	allowed *bool
}

func (g guardRepo) FileContent(ctx context.Context, userID int64, id string, now time.Time) ([]byte, error) {
	if !*g.allowed {
		g.t.Errorf("FileContent(%s) called outside Raw", id)
	}
	return g.Repo.FileContent(ctx, userID, id, now)
}

func TestOnlyRawReadsFileBytes(t *testing.T) {
	e := newEnv(t, defaultConfig())
	allowed := false
	svc, err := items.New(context.Background(), guardRepo{e.db.Items(), t, &allowed}, e.seal, hubPublisher{e.hub}, e.clock, e.cfg)
	if err != nil {
		t.Fatal(err)
	}
	e.svc = svc
	ctx := context.Background()
	v := e.createFile(t, "a.png", "image/png", pngBytes)
	e.createFile(t, "a.png", "image/png", pngBytes) // bump
	v = e.all(t, e.user, 50)[0]
	yes := true
	if _, err := e.svc.Update(ctx, e.user, v.ID, items.Patch{Pinned: &yes, Sensitive: &yes}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.svc.Search(ctx, e.user, "a.png", nil, 10); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	allowed = true
	if _, content, err := e.svc.Raw(ctx, e.user, v.ID); err != nil || string(content) != string(pngBytes) {
		t.Fatalf("raw: %q %v", content, err)
	}
	allowed = false
	if err := e.svc.Delete(ctx, e.user, v.ID); err != nil {
		t.Fatal(err)
	}
}
