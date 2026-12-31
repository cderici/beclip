package items_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cderici/beclip/internal/items"
)

func setNote(note string) items.Patch { return items.Patch{Note: &note} }

// notes returns the note of each item in list order.
func notes(vs []items.View) string {
	var s []string
	for _, v := range vs {
		s = append(s, v.Note)
	}
	return strings.Join(s, ",")
}

// TestNoteSetChangeRemove checks that a note is set, changed and removed,
// that views, the list and Raw carry it, and that only a real change is
// announced.
func TestNoteSetChangeRemove(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, defaultConfig())
	v := e.create(t, e.user, "https://example.com/x")
	sub := e.hub.Subscribe(e.user, "s", 64)

	got, err := e.svc.Update(ctx, e.user, v.ID, setNote("invoice for March"))
	if err != nil || got.Note != "invoice for March" || got.Text != "https://example.com/x" {
		t.Fatalf("set: %+v %v", got, err)
	}
	if got := notes(e.all(t, e.user, 50)); got != "invoice for March" {
		t.Fatalf("list notes %q", got)
	}
	if rv, _, err := e.svc.Raw(ctx, e.user, v.ID); err != nil || rv.Note != "invoice for March" {
		t.Fatalf("raw view %+v %v", rv, err)
	}
	// The same note after normalization changes nothing.
	if _, err := e.svc.Update(ctx, e.user, v.ID, setNote("  invoice for March\n")); err != nil {
		t.Fatal(err)
	}
	if got, err = e.svc.Update(ctx, e.user, v.ID, setNote("paid")); err != nil || got.Note != "paid" {
		t.Fatalf("change: %+v %v", got, err)
	}
	if got, err = e.svc.Update(ctx, e.user, v.ID, setNote("")); err != nil || got.Note != "" {
		t.Fatalf("remove: %+v %v", got, err)
	}
	// Removing a note that doesn't exist changes nothing.
	if _, err := e.svc.Update(ctx, e.user, v.ID, setNote(" \t ")); err != nil {
		t.Fatal(err)
	}
	if got := notes(e.all(t, e.user, 50)); got != "" {
		t.Fatalf("list notes after removal %q", got)
	}
	var evNotes []string
	for _, ev := range received(sub) {
		if ev.Type != items.EventUpdated || ev.Item.ID != v.ID {
			t.Fatalf("event %+v", ev)
		}
		evNotes = append(evNotes, ev.Item.Note)
	}
	if got := strings.Join(evNotes, "|"); got != "invoice for March|paid|" {
		t.Fatalf("update events carry notes %q, want three: set, change, remove", got)
	}
	if _, err := e.svc.Update(ctx, e.other, v.ID, setNote("x")); !errors.Is(err, items.ErrNotFound) {
		t.Fatalf("other user's item: %v", err)
	}
}

// TestNoteNormalization checks that control characters become spaces and
// that surrounding white space is trimmed; nothing left removes the note.
func TestNoteNormalization(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, defaultConfig())
	v := e.create(t, e.user, "item")
	for _, c := range []struct{ sent, stored string }{
		{"a\tb", "a b"},
		{"line one\r\nline two", "line one  line two"},
		{"a\x00b", "a b"},
		{"a\u0085b", "a b"},
		{"x\x7fy", "x y"},
		{"a\u2028b\u2029c", "a b c"},
		{"\u00a0padded\u00a0", "padded"},
		{"  keep inner  spaces ", "keep inner  spaces"},
		{"set", "set"},
		{" \t\n ", ""},
	} {
		got, err := e.svc.Update(ctx, e.user, v.ID, setNote(c.sent))
		if err != nil || got.Note != c.stored {
			t.Fatalf("%q: note %q %v, want %q", c.sent, got.Note, err, c.stored)
		}
		if listed := notes(e.all(t, e.user, 50)); listed != c.stored {
			t.Fatalf("%q: listed note %q, want %q", c.sent, listed, c.stored)
		}
	}
}

// TestNoteLimit checks the 1000-character limit, counted in characters
// after normalization, and that a refused patch changes nothing at all.
func TestNoteLimit(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, defaultConfig())
	v := e.create(t, e.user, "item")
	full := strings.Repeat("ş", items.MaxNoteRunes)
	if got, err := e.svc.Update(ctx, e.user, v.ID, setNote(full)); err != nil || got.Note != full {
		t.Fatalf("1000 characters: %d bytes, %v", len(got.Note), err)
	}
	sub := e.hub.Subscribe(e.user, "s", 64)
	over := full + "ş"
	yes := true
	if _, err := e.svc.Update(ctx, e.user, v.ID, items.Patch{Pinned: &yes, Note: &over}); !errors.Is(err, items.ErrNoteTooLong) {
		t.Fatalf("1001 characters: %v", err)
	}
	bad := "\xff"
	if _, err := e.svc.Update(ctx, e.user, v.ID, items.Patch{Pinned: &yes, Note: &bad}); !errors.Is(err, items.ErrInvalidUTF8) {
		t.Fatalf("invalid UTF-8: %v", err)
	}
	if all := e.all(t, e.user, 50); all[0].Pinned || all[0].Note != full {
		t.Fatalf("a refused patch changed the item: pinned %v, note of %d bytes", all[0].Pinned, len(all[0].Note))
	}
	if evs := received(sub); len(evs) != 0 {
		t.Fatalf("refused patches published %+v", evs)
	}
	padded := "  " + strings.Repeat("é", items.MaxNoteRunes) + "\n"
	if got, err := e.svc.Update(ctx, e.user, v.ID, setNote(padded)); err != nil || got.Note != strings.TrimSpace(padded) {
		t.Fatalf("1000 characters with surrounding white space: %v", err)
	}
}

// TestNoteSurvivesBump checks that adding the same content again keeps
// the note: in the returned view, in the created event and in the list.
func TestNoteSurvivesBump(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, defaultConfig())
	text := e.create(t, e.user, "same")
	file := e.createFile(t, "x.txt", "text/plain", []byte("bytes"))
	mustUpdate(t, e, text.ID, setNote("for the build"))
	mustUpdate(t, e, file.ID, setNote("the old report"))
	sub := e.hub.Subscribe(e.user, "s", 64)
	e.clock.Advance(time.Second)

	v, bumped, err := e.svc.Create(ctx, e.user, "web", []byte("same"), "")
	if err != nil || !bumped || v.Note != "for the build" {
		t.Fatalf("text bump: %+v %v %v", v, bumped, err)
	}
	f, bumped, err := e.svc.CreateFile(ctx, e.user, "web", items.File{Name: "y.txt", MIME: "text/plain", Content: []byte("bytes")}, "")
	if err != nil || !bumped || f.Note != "the old report" || f.Name != "y.txt" {
		t.Fatalf("file bump: %+v %v %v", f, bumped, err)
	}
	var created []string
	for _, ev := range received(sub) {
		if ev.Type == items.EventCreated {
			created = append(created, ev.Item.Note)
		}
	}
	if got := strings.Join(created, "|"); got != "for the build|the old report" {
		t.Fatalf("created events carry notes %q", got)
	}
	if got := notes(e.all(t, e.user, 50)); got != "the old report,for the build" {
		t.Fatalf("list notes %q", got)
	}
	if rv, _, err := e.svc.Raw(ctx, e.user, v.ID); err != nil || rv.Note != "for the build" {
		t.Fatalf("raw view after bump %+v %v", rv, err)
	}
}

// TestCreateWithNote checks that a new text or file item carries its note,
// normalized, from its first event on.
func TestCreateWithNote(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, defaultConfig())
	sub := e.hub.Subscribe(e.user, "s", 64)
	v, bumped, err := e.svc.Create(ctx, e.user, "web", []byte("https://example.com/x"), " for the\nMarch invoice ")
	if err != nil || bumped || v.Note != "for the March invoice" || v.Text != "https://example.com/x" {
		t.Fatalf("text: %+v %v %v", v, bumped, err)
	}
	f, bumped, err := e.svc.CreateFile(ctx, e.user, "web", items.File{Name: "x.txt", MIME: "text/plain", Content: []byte("bytes")}, "the old report")
	if err != nil || bumped || f.Note != "the old report" || f.Name != "x.txt" {
		t.Fatalf("file: %+v %v %v", f, bumped, err)
	}
	var evs []string
	for _, ev := range received(sub) {
		evs = append(evs, ev.Type+" "+ev.Item.Note)
	}
	if got := strings.Join(evs, "|"); got != "item.created for the March invoice|item.created the old report" {
		t.Fatalf("events %q", got)
	}
	if got := notes(e.all(t, e.user, 50)); got != "the old report,for the March invoice" {
		t.Fatalf("list notes %q", got)
	}
}

// TestBumpWithNote checks that adding the same content again with a note
// replaces the old note, and that a blank note keeps it.
func TestBumpWithNote(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, defaultConfig())
	add := func(note string) items.View {
		t.Helper()
		v, _, err := e.svc.Create(ctx, e.user, "web", []byte("same"), note)
		if err != nil {
			t.Fatal(err)
		}
		if got := notes(e.all(t, e.user, 50)); got != v.Note {
			t.Fatalf("listed note %q, returned %q", got, v.Note)
		}
		return v
	}
	for _, c := range []struct{ sent, want string }{
		{"", ""}, {"first", "first"}, {" \t\n", "first"}, {"second", "second"}, {"", "second"},
	} {
		if v := add(c.sent); v.Note != c.want {
			t.Fatalf("added with %q: note %q, want %q", c.sent, v.Note, c.want)
		}
	}
}

// TestCreateWithBadNote checks that an add with a refused note adds
// nothing, bumps nothing and announces nothing.
func TestCreateWithBadNote(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, defaultConfig())
	old := e.create(t, e.user, "old")
	sub := e.hub.Subscribe(e.user, "s", 64)
	for note, want := range map[string]error{
		strings.Repeat("ş", items.MaxNoteRunes+1): items.ErrNoteTooLong,
		"\xff": items.ErrInvalidUTF8,
	} {
		for _, text := range []string{"old", "new"} {
			if _, _, err := e.svc.Create(ctx, e.user, "web", []byte(text), note); !errors.Is(err, want) {
				t.Fatalf("text %q: %v, want %v", text, err, want)
			}
		}
		if _, _, err := e.svc.CreateFile(ctx, e.user, "web", items.File{Name: "a", Content: []byte("x")}, note); !errors.Is(err, want) {
			t.Fatalf("file: %v, want %v", err, want)
		}
	}
	if all := e.all(t, e.user, 50); len(all) != 1 || all[0].ID != old.ID {
		t.Fatalf("list %+v", all)
	}
	if evs := received(sub); len(evs) != 0 {
		t.Fatalf("events %+v", evs)
	}
	full := strings.Repeat("ş", items.MaxNoteRunes)
	if v, _, err := e.svc.Create(ctx, e.user, "web", []byte("new"), full); err != nil || v.Note != full {
		t.Fatalf("1000 characters: %d bytes, %v", len(v.Note), err)
	}
}

// TestNoteIsBoundToItem checks that a sealed note opens only as the note
// of its own item: moved to another item, or the item's sealed file name
// or content put in its place, it fails to open.
func TestNoteIsBoundToItem(t *testing.T) {
	ctx := context.Background()
	for _, move := range []string{
		"UPDATE items SET note = (SELECT note FROM items WHERE id = :from) WHERE id = :to",
		"UPDATE items SET note = name WHERE id = :to",
		"UPDATE items SET note = content WHERE id = :from",
	} {
		e := newEnv(t, defaultConfig())
		one := e.create(t, e.user, "one")
		file := e.createFile(t, "x.txt", "text/plain", []byte("two"))
		mustUpdate(t, e, one.ID, setNote("note of one"))
		raw, err := sql.Open("sqlite", "file:"+e.path+"?_pragma=busy_timeout(5000)")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := raw.Exec(move, sql.Named("from", one.ID), sql.Named("to", file.ID)); err != nil {
			t.Fatal(err)
		}
		raw.Close()
		if _, _, err := e.svc.List(ctx, e.user, nil, 50); err == nil {
			t.Fatalf("%s: the list opened a note that isn't the item's own", move)
		}
	}
}

// TestSearchMatchesNotes checks that search matches a note under case
// folding, and still matches the content and the file name.
func TestSearchMatchesNotes(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, defaultConfig())
	link := e.create(t, e.user, "https://a.example/1")
	e.create(t, e.user, "plain")
	file := e.createFile(t, "report.pdf", "application/pdf", []byte("%PDF"))
	mustUpdate(t, e, link.ID, setNote("Invoice for MARCH"))
	mustUpdate(t, e, file.ID, setNote("tax"))
	for q, want := range map[string]string{
		"march":   link.ID,
		"TAX":     file.ID,
		"example": link.ID,
		"report":  file.ID,
	} {
		found, _, err := e.svc.Search(ctx, e.user, q, nil, 10)
		if err != nil || len(found) != 1 || found[0].ID != want {
			t.Fatalf("search %q: %+v %v", q, found, err)
		}
	}
	found, _, err := e.svc.Search(ctx, e.user, "march", nil, 10)
	if err != nil || found[0].Note != "Invoice for MARCH" || found[0].Text != "https://a.example/1" {
		t.Fatalf("search view %+v %v", found, err)
	}
}
