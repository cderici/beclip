package items_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cderici/beclip/internal/items"
	"pgregory.net/rapid"
)

// model is the simplest statement of the item rules: a slice, newest
// first, keyed by kind and content (dedup makes them unique per user).
type model struct {
	cfg         items.Config
	list        []mItem
	lastCreated time.Time
}

type mItem struct {
	key       string // the content; files get a "\x00" prefix
	name      string // file name; "" for text
	text      string
	created   time.Time
	pinned    bool
	sensitive bool
	expires   time.Time
	note      string
}

func (m *model) live(now time.Time) []mItem {
	var out []mItem
	for _, it := range m.list {
		if it.expires.IsZero() || it.expires.After(now) {
			out = append(out, it)
		}
	}
	return out
}

func (m *model) index(key string) int {
	return slices.IndexFunc(m.list, func(it mItem) bool { return it.key == key })
}

func (m *model) create(text, note string, now time.Time) {
	m.add(mItem{key: text, text: text, note: note}, now)
}

func (m *model) createFile(content, name, note string, now time.Time) {
	m.add(mItem{key: "\x00" + content, name: name, note: note}, now)
}

// add puts it on top; an item with the same key moves up instead, taking
// the new name, and the new note unless that is empty.
func (m *model) add(it mItem, now time.Time) {
	created := now
	if created.Before(m.lastCreated) {
		created = m.lastCreated
	}
	m.lastCreated = created
	it.created = created
	if i := m.index(it.key); i >= 0 {
		name, note := it.name, it.note
		it = m.list[i]
		it.name = name
		if note != "" {
			it.note = note
		}
		it.created = created
		if it.sensitive {
			it.expires = now.Add(m.cfg.SensitiveTTL)
		}
		m.list = slices.Delete(m.list, i, i+1)
	}
	m.list = append([]mItem{it}, m.list...)
	m.sweep(now)
}

func (m *model) sweep(now time.Time) {
	cutoff := now.AddDate(0, 0, -m.cfg.RetentionDays)
	var kept []mItem
	unpinned := 0
	for _, it := range m.list {
		switch {
		case !it.expires.IsZero() && !it.expires.After(now):
		case !it.pinned && it.created.Before(cutoff):
		case !it.pinned && unpinned >= m.cfg.RetentionItems:
		default:
			if !it.pinned {
				unpinned++
			}
			kept = append(kept, it)
		}
	}
	m.list = kept
}

func describe(text string, pinned, sensitive bool, expires time.Time, note string) string {
	return fmt.Sprintf("%s/p=%v/s=%v/e=%d/n=%s", text, pinned, sensitive, expires.UnixMilli(), note)
}

// ordered returns live items in list order: pinned first, then newest
// first. m.list is newest first, so a stable partition gives that order.
func (m *model) ordered(now time.Time) []mItem {
	out := m.live(now)
	slices.SortStableFunc(out, func(a, b mItem) int {
		switch {
		case a.pinned == b.pinned:
			return 0
		case a.pinned:
			return -1
		default:
			return 1
		}
	})
	return out
}

// label is what the list shows of an item: the text, or "file:" and the
// file name.
func (it mItem) label() string {
	if it.name != "" {
		return "file:" + it.name
	}
	return it.text
}

func (m *model) visible(now time.Time) []string {
	var out []string
	for _, it := range m.ordered(now) {
		out = append(out, describe(it.label(), it.pinned, it.sensitive, it.expires, it.note))
	}
	return out
}

func describeViews(vs []items.View) []string {
	var out []string
	for _, v := range vs {
		label := v.Text
		if v.Kind != items.KindText {
			label = "file:" + v.Name
		}
		out = append(out, describe(label, v.Pinned, v.Sensitive, v.ExpiresAt, v.Note))
	}
	return out
}

// TestServiceMatchesModel runs random operation sequences against the
// real service (real SQLite, sealing and hub, fake clock) and the model,
// and compares the full ordered list after every step. Listing walks the
// pages with a random page size, so it also checks cursor pagination; a
// random search checks Search against a plain filter of texts, file names
// and notes.
func TestServiceMatchesModel(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		cfg := items.Config{RetentionItems: 2, RetentionDays: 1, SensitiveTTL: 15 * time.Minute, MaxTextBytes: 1 << 20, MaxFileBytes: 1 << 20}
		dir, err := os.MkdirTemp("", "beclip-model-")
		if err != nil {
			rt.Fatal(err)
		}
		defer os.RemoveAll(dir)
		e := newEnvAt(rt, filepath.Join(dir, "beclip.db"), cfg)
		m := &model{cfg: cfg}
		ctx := context.Background()
		texts := []string{"a", "b", "c", "Ab", "d", "e"}
		// Notes as sent and as stored, so the model doesn't restate the
		// normalization. The queries below match some of them.
		noteCases := []struct{ sent, stored string }{
			{"", ""}, {" ab \n", "ab"}, {"x\tB", "x B"}, {"   ", ""}, {"zz", "zz"},
		}

		// idOf finds an item's ID by its place in the list, which the
		// check after every step keeps equal to the model's order.
		idOf := func(key string) string {
			i := slices.IndexFunc(m.ordered(e.clock.Now()), func(it mItem) bool { return it.key == key })
			return e.all(rt, e.user, 1000)[i].ID
		}
		pickLive := func(rt *rapid.T) (int, bool) {
			live := m.live(e.clock.Now())
			if len(live) == 0 {
				return 0, false
			}
			i := rapid.IntRange(0, len(live)-1).Draw(rt, "pick")
			return m.index(live[i].key), true
		}

		steps := rapid.IntRange(1, 40).Draw(rt, "steps")
		for range steps {
			now := e.clock.Now()
			switch op := rapid.IntRange(0, 10).Draw(rt, "op"); op {
			case 0, 1: // create
				text := rapid.SampledFrom(texts).Draw(rt, "text")
				n := rapid.SampledFrom(noteCases).Draw(rt, "note")
				if _, _, err := e.svc.Create(ctx, e.user, "web", []byte(text), n.sent); err != nil {
					rt.Fatal(err)
				}
				m.create(text, n.stored, now)
			case 9: // create a file: same bytes as another file bump it
				content := rapid.SampledFrom([]string{"a", "b"}).Draw(rt, "content")
				name := rapid.SampledFrom([]string{"x.txt", "y.txt", "A.txt"}).Draw(rt, "name")
				n := rapid.SampledFrom(noteCases).Draw(rt, "note")
				if _, _, err := e.svc.CreateFile(ctx, e.user, "web", items.File{Name: name, MIME: "text/plain", Content: []byte(content)}, n.sent); err != nil {
					rt.Fatal(err)
				}
				m.createFile(content, name, n.stored, now)
			case 2: // toggle pin
				if i, ok := pickLive(rt); ok {
					p := !m.list[i].pinned
					if _, err := e.svc.Update(ctx, e.user, idOf(m.list[i].key), items.Patch{Pinned: &p}); err != nil {
						rt.Fatal(err)
					}
					m.list[i].pinned = p
				}
			case 3: // toggle sensitive
				if i, ok := pickLive(rt); ok {
					s := !m.list[i].sensitive
					if _, err := e.svc.Update(ctx, e.user, idOf(m.list[i].key), items.Patch{Sensitive: &s}); err != nil {
						rt.Fatal(err)
					}
					m.list[i].sensitive = s
					m.list[i].expires = time.Time{}
					if s {
						m.list[i].expires = now.Add(cfg.SensitiveTTL)
					}
				}
			case 4: // delete
				if i, ok := pickLive(rt); ok {
					if err := e.svc.Delete(ctx, e.user, idOf(m.list[i].key)); err != nil {
						rt.Fatal(err)
					}
					m.list = slices.Delete(m.list, i, i+1)
				}
			case 5: // clear
				if _, err := e.svc.Clear(ctx, e.user); err != nil {
					rt.Fatal(err)
				}
				live := m.live(now)
				m.list = slices.DeleteFunc(m.list, func(it mItem) bool {
					return !it.pinned && slices.ContainsFunc(live, func(l mItem) bool { return l.key == it.key })
				})
			case 6: // time moves forward
				d := rapid.SampledFrom([]time.Duration{time.Second, 10 * time.Minute, 15 * time.Minute, time.Hour, 24 * time.Hour}).Draw(rt, "forward")
				e.clock.Advance(d)
			case 7: // the system clock jumps back
				d := rapid.SampledFrom([]time.Duration{time.Second, time.Hour}).Draw(rt, "back")
				e.clock.Set(now.Add(-d))
			case 8:
				if err := e.svc.Sweep(ctx); err != nil {
					rt.Fatal(err)
				}
				m.sweep(now)
			case 10: // set, change or remove a note
				if i, ok := pickLive(rt); ok {
					n := rapid.SampledFrom(noteCases).Draw(rt, "note")
					if _, err := e.svc.Update(ctx, e.user, idOf(m.list[i].key), items.Patch{Note: &n.sent}); err != nil {
						rt.Fatal(err)
					}
					m.list[i].note = n.stored
				}
			}

			now = e.clock.Now()
			page := rapid.IntRange(1, 4).Draw(rt, "page")
			got, want := describeViews(e.all(rt, e.user, page)), m.visible(now)
			if !slices.Equal(got, want) {
				rt.Fatalf("list mismatch\n got %v\nwant %v", got, want)
			}

			q := rapid.SampledFrom([]string{"a", "B", "x"}).Draw(rt, "q")
			var found []items.View
			var cursor *items.Cursor
			for {
				vs, next, err := e.svc.Search(ctx, e.user, q, cursor, page)
				if err != nil {
					rt.Fatal(err)
				}
				found = append(found, vs...)
				if next == nil {
					break
				}
				cursor = next
			}
			var wantFound []string
			for _, it := range m.ordered(now) {
				matched := it.text
				if it.name != "" {
					matched = it.name
				}
				if strings.Contains(strings.ToLower(matched), strings.ToLower(q)) || strings.Contains(strings.ToLower(it.note), strings.ToLower(q)) {
					wantFound = append(wantFound, describe(it.label(), it.pinned, it.sensitive, it.expires, it.note))
				}
			}
			if gotFound := describeViews(found); !slices.Equal(gotFound, wantFound) {
				rt.Fatalf("search %q mismatch\n got %v\nwant %v", q, gotFound, wantFound)
			}
		}
	})
}
