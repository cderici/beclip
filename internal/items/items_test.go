package items_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cderici/beclip/internal/clock"
	"github.com/cderici/beclip/internal/events"
	"github.com/cderici/beclip/internal/items"
	"github.com/cderici/beclip/internal/seal"
	"github.com/cderici/beclip/internal/store"
)

var t0 = time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)

// hubPublisher adapts the real hub to items.Publisher, as cmd does.
type hubPublisher struct{ hub *events.Hub }

func (p hubPublisher) Publish(userID int64, ev items.Event) {
	p.hub.Publish(userID, events.Event{Type: ev.Type, Data: ev})
}

// tb is what the helpers need from *testing.T and *rapid.T.
type tb interface {
	Fatal(args ...any)
	Cleanup(func())
}

type env struct {
	path  string // the database file
	db    *store.DB
	clock *clock.Fake
	hub   *events.Hub
	seal  *seal.Sealer
	cfg   items.Config
	svc   *items.Service
	user  int64
	other int64
}

func defaultConfig() items.Config {
	return items.Config{RetentionItems: 500, RetentionDays: 30, SensitiveTTL: 15 * time.Minute, MaxTextBytes: 1 << 20, MaxFileBytes: 1 << 20}
}

func newEnv(t testing.TB, cfg items.Config) *env {
	t.Helper()
	dir := t.TempDir()
	return newEnvAt(t, filepath.Join(dir, "beclip.db"), cfg)
}

func newEnvAt(t tb, path string, cfg items.Config) *env {
	ctx := context.Background()
	db, err := store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	s, err := seal.New(bytes.Repeat([]byte{3}, seal.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	e := &env{path: path, db: db, clock: clock.NewFake(t0), hub: events.New(), seal: s, cfg: cfg}
	// Users belong to auth; insert two directly through a second connection.
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`INSERT INTO users (id, name, created_at, webauthn_handle) VALUES (1, 'owner', 0, x'01'), (2, 'other', 0, x'02')`); err != nil {
		t.Fatal(err)
	}
	e.user, e.other = 1, 2
	e.restart(t)
	return e
}

// restart builds a new service over the same database, as a process
// restart does.
func (e *env) restart(t tb) {
	svc, err := items.New(context.Background(), e.db.Items(), e.seal, hubPublisher{e.hub}, e.clock, e.cfg)
	if err != nil {
		t.Fatal(err)
	}
	e.svc = svc
}

func (e *env) create(t tb, user int64, text string) items.View {
	v, _, err := e.svc.Create(context.Background(), user, "web", []byte(text), "")
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// all walks every page and returns the views in list order.
func (e *env) all(t tb, user int64, pageSize int) []items.View {
	var out []items.View
	var cursor *items.Cursor
	for {
		page, next, err := e.svc.List(context.Background(), user, cursor, pageSize)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, page...)
		if next == nil {
			return out
		}
		cursor = next
	}
}

func texts(vs []items.View) string {
	var s []string
	for _, v := range vs {
		s = append(s, v.Text)
	}
	return strings.Join(s, ",")
}

func received(sub *events.Subscription) []items.Event {
	var out []items.Event
	for {
		select {
		case ev := <-sub.C():
			out = append(out, ev.Data.(items.Event))
		default:
			return out
		}
	}
}

func TestCreateListAndRaw(t *testing.T) {
	e := newEnv(t, defaultConfig())
	a := e.create(t, e.user, "alpha")
	e.clock.Advance(time.Second)
	b := e.create(t, e.user, "beta\r\n\x00🙂")
	e.create(t, e.other, "not mine")

	if got := texts(e.all(t, e.user, 50)); got != "beta\r\n\x00🙂,alpha" {
		t.Fatalf("list = %q", got)
	}
	if !a.CreatedAt.Equal(t0) || !b.CreatedAt.Equal(t0.Add(time.Second)) {
		t.Fatalf("created_at %v %v", a.CreatedAt, b.CreatedAt)
	}
	if a.Kind != "text" || a.MIME != "text/plain; charset=utf-8" || a.Size != 5 || !a.Inline || a.Pinned || a.Sensitive {
		t.Fatalf("view %+v", a)
	}
	_, raw, err := e.svc.Raw(context.Background(), e.user, b.ID)
	if err != nil || string(raw) != "beta\r\n\x00🙂" {
		t.Fatalf("raw = %q, %v", raw, err)
	}
	if _, _, err := e.svc.Raw(context.Background(), e.other, b.ID); !errors.Is(err, items.ErrNotFound) {
		t.Fatalf("other user's raw: %v", err)
	}
}

func TestCreateValidation(t *testing.T) {
	cfg := defaultConfig()
	cfg.MaxTextBytes = 8
	e := newEnv(t, cfg)
	cases := map[string]error{
		"":          items.ErrEmpty,
		"123456789": items.ErrTooLarge,
		"\xff\xfe":  items.ErrInvalidUTF8,
	}
	for in, want := range cases {
		if _, _, err := e.svc.Create(context.Background(), e.user, "web", []byte(in), ""); !errors.Is(err, want) {
			t.Errorf("%q: %v, want %v", in, err, want)
		}
	}
	if v := e.create(t, e.user, "12345678"); v.Size != 8 {
		t.Fatalf("exact limit: %+v", v)
	}
}

func TestInlineThresholdAndPreview(t *testing.T) {
	e := newEnv(t, defaultConfig())
	exact := strings.Repeat("a", items.InlineMax)
	v := e.create(t, e.user, exact)
	if !v.Inline || v.Text != exact || v.Preview != "" {
		t.Fatalf("64 KiB item not inline: inline=%v len(text)=%d", v.Inline, len(v.Text))
	}
	// 1023 ASCII bytes, then a 3-byte rune that straddles the 1 KiB mark.
	big := strings.Repeat("b", 1023) + "€" + strings.Repeat("c", items.InlineMax)
	v = e.create(t, e.user, big)
	if v.Inline || v.Text != "" || v.Preview != strings.Repeat("b", 1023) {
		t.Fatalf("large item: inline=%v text=%d preview=%d bytes", v.Inline, len(v.Text), len(v.Preview))
	}
	list := e.all(t, e.user, 50)
	if list[0].Preview != v.Preview || list[1].Text != exact {
		t.Fatal("list views differ from create views")
	}
}

func TestDedupBump(t *testing.T) {
	e := newEnv(t, defaultConfig())
	first := e.create(t, e.user, "same")
	e.create(t, e.user, "other")
	pinned := true
	if _, err := e.svc.Update(context.Background(), e.user, first.ID, items.Patch{Pinned: &pinned}); err != nil {
		t.Fatal(err)
	}
	sub := e.hub.Subscribe(e.user, "s", 64)
	e.clock.Advance(time.Second)
	v, bumped, err := e.svc.Create(context.Background(), e.user, "web", []byte("same"), "")
	if err != nil || !bumped {
		t.Fatalf("bumped=%v err=%v", bumped, err)
	}
	if v.ID <= first.ID || !v.Pinned || !v.CreatedAt.Equal(t0.Add(time.Second)) {
		t.Fatalf("bumped view %+v (old id %s)", v, first.ID)
	}
	if got := texts(e.all(t, e.user, 50)); got != "same,other" {
		t.Fatalf("list = %q", got)
	}
	if _, raw, err := e.svc.Raw(context.Background(), e.user, v.ID); err != nil || string(raw) != "same" {
		t.Fatalf("raw after bump = %q, %v", raw, err)
	}
	if _, _, err := e.svc.Raw(context.Background(), e.user, first.ID); !errors.Is(err, items.ErrNotFound) {
		t.Fatalf("old id still readable: %v", err)
	}
	evs := received(sub)
	if len(evs) != 2 || evs[0].Type != items.EventDeleted || evs[0].IDs[0] != first.ID ||
		evs[1].Type != items.EventCreated || evs[1].Item.ID != v.ID {
		t.Fatalf("events %+v", evs)
	}
	// Different users may store the same content independently.
	if _, bumped, _ := e.svc.Create(context.Background(), e.other, "web", []byte("same"), ""); bumped {
		t.Fatal("another user's identical content counted as a bump")
	}
}

func TestIDsStayAboveMaxWhenClockGoesBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "beclip.db")
	e := newEnvAt(t, path, defaultConfig())
	a := e.create(t, e.user, "a")
	e.clock.Set(t0.Add(-time.Hour))
	b := e.create(t, e.user, "b")
	if b.ID <= a.ID || b.CreatedAt.Before(a.CreatedAt) {
		t.Fatalf("after clock went back: a=%s %v b=%s %v", a.ID, a.CreatedAt, b.ID, b.CreatedAt)
	}
	e.clock.Set(t0.Add(-2 * time.Hour))
	e.restart(t)
	c := e.create(t, e.user, "c")
	if c.ID <= b.ID {
		t.Fatalf("after restart: b=%s c=%s", b.ID, c.ID)
	}
	if got := texts(e.all(t, e.user, 50)); got != "c,b,a" {
		t.Fatalf("list = %q", got)
	}
}

func TestConcurrentCreatesPublishInCommitOrder(t *testing.T) {
	e := newEnv(t, defaultConfig())
	sub := e.hub.Subscribe(e.user, "s", 1000)
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, _, err := e.svc.Create(context.Background(), e.user, "web", []byte{byte('A' + i%26), byte('a' + i/26)}, ""); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	evs := received(sub)
	if len(evs) != 50 {
		t.Fatalf("%d events", len(evs))
	}
	for i := 1; i < len(evs); i++ {
		if evs[i].Item.ID <= evs[i-1].Item.ID {
			t.Fatalf("event %d id %s not above %s", i, evs[i].Item.ID, evs[i-1].Item.ID)
		}
	}
}

func TestConcurrentPatchesLastEventMatchesState(t *testing.T) {
	e := newEnv(t, defaultConfig())
	v := e.create(t, e.user, "x")
	for round := range 20 {
		sub := e.hub.Subscribe(e.user, "s", 1000)
		var wg sync.WaitGroup
		for i := range 10 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				p := (i+round)%2 == 0
				if _, err := e.svc.Update(context.Background(), e.user, v.ID, items.Patch{Pinned: &p}); err != nil {
					t.Error(err)
				}
			}()
		}
		wg.Wait()
		evs := received(sub)
		sub.Close()
		state := e.all(t, e.user, 50)[0].Pinned
		for i := 1; i < len(evs); i++ {
			if evs[i].Item.Pinned == evs[i-1].Item.Pinned {
				t.Fatalf("round %d: consecutive events with the same value: an update was reordered", round)
			}
		}
		if len(evs) > 0 && evs[len(evs)-1].Item.Pinned != state {
			t.Fatalf("round %d: last event pinned=%v, stored %v", round, evs[len(evs)-1].Item.Pinned, state)
		}
	}
}

// TestListPinnedFirst checks the list order (pinned first, each group
// newest first) and that each page's cursor names its last item.
func TestListPinnedFirst(t *testing.T) {
	e := newEnv(t, defaultConfig())
	ids := map[string]string{}
	for _, s := range []string{"a", "b", "c", "d", "e"} {
		e.clock.Advance(time.Second)
		ids[s] = e.create(t, e.user, s).ID
	}
	yes := true
	for _, s := range []string{"b", "d"} {
		if _, err := e.svc.Update(context.Background(), e.user, ids[s], items.Patch{Pinned: &yes}); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	var cursors []string
	var got []string
	var after *items.Cursor
	for {
		page, next, err := e.svc.List(ctx, e.user, after, 2)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, texts(page))
		if next == nil {
			break
		}
		cursors = append(cursors, next.String())
		after = next
	}
	if strings.Join(got, "|") != "d,b|e,c|a" {
		t.Fatalf("pages %q", got)
	}
	if want := []string{"p." + ids["b"], "u." + ids["c"]}; !slices.Equal(cursors, want) {
		t.Fatalf("cursors %q, want %q", cursors, want)
	}
	if got := texts(e.all(t, e.user, 1)); got != "d,b,e,c,a" {
		t.Fatalf("one per page: %q", got)
	}
	found, _, err := e.svc.Search(ctx, e.user, "", nil, 10)
	if err != nil || texts(found) != "d,b,e,c,a" {
		t.Fatalf("search order: %q %v", texts(found), err)
	}
}

func TestUpdateFlags(t *testing.T) {
	e := newEnv(t, defaultConfig())
	v := e.create(t, e.user, "secret")
	sub := e.hub.Subscribe(e.user, "s", 64)
	yes, no := true, false

	got, err := e.svc.Update(context.Background(), e.user, v.ID, items.Patch{Sensitive: &yes})
	if err != nil || !got.Sensitive || !got.ExpiresAt.Equal(t0.Add(15*time.Minute)) {
		t.Fatalf("mark sensitive: %+v %v", got, err)
	}
	e.clock.Advance(time.Minute)
	if got, err = e.svc.Update(context.Background(), e.user, v.ID, items.Patch{Sensitive: &yes}); err != nil {
		t.Fatal(err)
	}
	if !got.ExpiresAt.Equal(t0.Add(15 * time.Minute)) {
		t.Fatalf("re-marking restarted the expiry: %v", got.ExpiresAt)
	}
	if got, err = e.svc.Update(context.Background(), e.user, v.ID, items.Patch{Sensitive: &no}); err != nil {
		t.Fatal(err)
	}
	if got.Sensitive || !got.ExpiresAt.IsZero() {
		t.Fatalf("unmark: %+v", got)
	}
	if len(received(sub)) != 2 {
		t.Fatal("want exactly two update events (no event for a no-op patch)")
	}
	if _, err := e.svc.Update(context.Background(), e.user, "01J00000000000000000000000", items.Patch{Pinned: &yes}); !errors.Is(err, items.ErrNotFound) {
		t.Fatalf("missing item: %v", err)
	}
	if _, err := e.svc.Update(context.Background(), e.other, v.ID, items.Patch{Pinned: &yes}); !errors.Is(err, items.ErrNotFound) {
		t.Fatalf("other user's item: %v", err)
	}
}

func TestExpiredButUnsweptIsAbsent(t *testing.T) {
	e := newEnv(t, defaultConfig())
	v := e.create(t, e.user, "token")
	yes := true
	if _, err := e.svc.Update(context.Background(), e.user, v.ID, items.Patch{Sensitive: &yes}); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(15 * time.Minute) // expires_at == now: expired
	ctx := context.Background()
	if got := e.all(t, e.user, 50); len(got) != 0 {
		t.Fatalf("list shows %q", texts(got))
	}
	if got, _, _ := e.svc.Search(ctx, e.user, "tok", nil, 50); len(got) != 0 {
		t.Fatal("search shows the expired item")
	}
	if _, _, err := e.svc.Raw(ctx, e.user, v.ID); !errors.Is(err, items.ErrNotFound) {
		t.Fatalf("raw: %v", err)
	}
	no := false
	if _, err := e.svc.Update(ctx, e.user, v.ID, items.Patch{Sensitive: &no}); !errors.Is(err, items.ErrNotFound) {
		t.Fatalf("update rescued an expired item: %v", err)
	}
	if err := e.svc.Delete(ctx, e.user, v.ID); !errors.Is(err, items.ErrNotFound) {
		t.Fatalf("delete: %v", err)
	}
	if n, _ := e.svc.Clear(ctx, e.user); n != 0 {
		t.Fatalf("clear counted %d expired items", n)
	}
}

func TestReAddingExpiredSensitiveContentBumpsIt(t *testing.T) {
	e := newEnv(t, defaultConfig())
	v := e.create(t, e.user, "token")
	yes := true
	mustUpdate(t, e, v.ID, items.Patch{Sensitive: &yes})
	e.clock.Advance(20 * time.Minute)
	got, bumped, err := e.svc.Create(context.Background(), e.user, "web", []byte("token"), "")
	if err != nil {
		t.Fatalf("re-add: %v", err)
	}
	// The sweep inside Create runs after the bump, so the item survives
	// with a fresh TTL.
	if !bumped || !got.Sensitive || !got.ExpiresAt.Equal(t0.Add(35*time.Minute)) {
		t.Fatalf("re-added view %+v bumped=%v", got, bumped)
	}
	if got := texts(e.all(t, e.user, 50)); got != "token" {
		t.Fatalf("list = %q", got)
	}
}

func TestSensitiveExpiryBeatsPin(t *testing.T) {
	e := newEnv(t, defaultConfig())
	v := e.create(t, e.user, "pinned secret")
	yes := true
	mustUpdate(t, e, v.ID, items.Patch{Pinned: &yes, Sensitive: &yes})
	sub := e.hub.Subscribe(e.user, "s", 64)
	e.clock.Advance(15 * time.Minute)
	if err := e.svc.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	evs := received(sub)
	if len(evs) != 1 || evs[0].Type != items.EventDeleted || len(evs[0].IDs) != 1 || evs[0].IDs[0] != v.ID {
		t.Fatalf("events %+v", evs)
	}
}

func TestRetentionRules(t *testing.T) {
	cfg := defaultConfig()
	cfg.RetentionItems, cfg.RetentionDays = 2, 1
	e := newEnv(t, cfg)
	keep := e.create(t, e.user, "pinned old")
	yes := true
	mustUpdate(t, e, keep.ID, items.Patch{Pinned: &yes})
	for _, s := range []string{"a", "b", "c"} {
		e.clock.Advance(time.Second)
		e.create(t, e.user, s)
	}
	// Count rule: two unpinned items stay; the pinned one doesn't count.
	if got := texts(e.all(t, e.user, 50)); got != "pinned old,c,b" {
		t.Fatalf("after count rule: %q", got)
	}
	// Age rule: an unpinned item older than one day goes; the pinned one stays.
	e.clock.Advance(24*time.Hour - time.Second) // b is now exactly one day old: kept
	mustSweep(t, e)
	if got := texts(e.all(t, e.user, 50)); got != "pinned old,c,b" {
		t.Fatalf("at exactly one day: %q", got)
	}
	e.clock.Advance(time.Millisecond)
	mustSweep(t, e)
	if got := texts(e.all(t, e.user, 50)); got != "pinned old,c" {
		t.Fatalf("after one day: %q", got)
	}
}

func TestClearPublishesOneEvent(t *testing.T) {
	cfg := defaultConfig()
	cfg.RetentionItems = 1000
	e := newEnv(t, cfg)
	for i := range 500 {
		e.create(t, e.user, strings.Repeat("x", i+1))
	}
	p := e.create(t, e.user, "keep")
	yes := true
	mustUpdate(t, e, p.ID, items.Patch{Pinned: &yes})
	sub := e.hub.Subscribe(e.user, "s", 4)
	n, err := e.svc.Clear(context.Background(), e.user)
	if err != nil || n != 500 {
		t.Fatalf("clear = %d, %v", n, err)
	}
	evs := received(sub)
	if len(evs) != 1 || len(evs[0].IDs) != 500 {
		t.Fatalf("got %d events", len(evs))
	}
	if got := texts(e.all(t, e.user, 50)); got != "keep" {
		t.Fatalf("list = %q", got)
	}
}

func TestDelete(t *testing.T) {
	e := newEnv(t, defaultConfig())
	v := e.create(t, e.user, "gone")
	if err := e.svc.Delete(context.Background(), e.other, v.ID); !errors.Is(err, items.ErrNotFound) {
		t.Fatalf("other user deleted: %v", err)
	}
	sub := e.hub.Subscribe(e.user, "s", 4)
	if err := e.svc.Delete(context.Background(), e.user, v.ID); err != nil {
		t.Fatal(err)
	}
	evs := received(sub)
	if len(evs) != 1 || evs[0].Type != items.EventDeleted || evs[0].IDs[0] != v.ID {
		t.Fatalf("events %+v", evs)
	}
	if err := e.svc.Delete(context.Background(), e.user, v.ID); !errors.Is(err, items.ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
}

func TestSearchFoldsCaseAndPaginates(t *testing.T) {
	e := newEnv(t, defaultConfig())
	for _, s := range []string{"Kelvin 5K", "no match", "ΣΙΣΥΦΟΣ", "kilo", "plain"} {
		e.clock.Advance(time.Second)
		e.create(t, e.user, s)
	}
	ctx := context.Background()
	// U+212A KELVIN SIGN folds together with k and K.
	got, next, err := e.svc.Search(ctx, e.user, "K", nil, 1)
	if err != nil || texts(got) != "kilo" || next == nil || *next != (items.Cursor{ID: got[0].ID}) {
		t.Fatalf("page 1 = %q next=%v err=%v", texts(got), next, err)
	}
	got, next, _ = e.svc.Search(ctx, e.user, "K", next, 1)
	if texts(got) != "Kelvin 5K" || next != nil {
		t.Fatalf("page 2 = %q next=%v", texts(got), next)
	}
	if got, _, _ := e.svc.Search(ctx, e.user, "σίσυφος", nil, 10); len(got) != 0 {
		t.Fatal("accented query matched unaccented text")
	}
	// ς (final sigma) folds with σ and Σ; strings.ToLower would not match it.
	if got, _, _ := e.svc.Search(ctx, e.user, "φος", nil, 10); texts(got) != "ΣΙΣΥΦΟΣ" {
		t.Fatalf("final sigma folding: %q", texts(got))
	}
	if got, _, _ := e.svc.Search(ctx, e.other, "kilo", nil, 10); len(got) != 0 {
		t.Fatal("search crossed users")
	}
}

func mustUpdate(t *testing.T, e *env, id string, p items.Patch) {
	t.Helper()
	if _, err := e.svc.Update(context.Background(), e.user, id, p); err != nil {
		t.Fatal(err)
	}
}

func mustSweep(t *testing.T, e *env) {
	t.Helper()
	if err := e.svc.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// TestExpiredItemsDoNotCountTowardRetention pins the sweep order: expiry
// runs before the count limit, so an expired item never pushes a live one
// out.
func TestExpiredItemsDoNotCountTowardRetention(t *testing.T) {
	cfg := defaultConfig()
	cfg.RetentionItems = 3
	e := newEnv(t, cfg)
	e.create(t, e.user, "a")
	b := e.create(t, e.user, "b")
	e.create(t, e.user, "c")
	yes := true
	mustUpdate(t, e, b.ID, items.Patch{Sensitive: &yes})
	e.clock.Advance(15 * time.Minute)
	e.create(t, e.user, "d")
	if got := texts(e.all(t, e.user, 50)); got != "d,c,a" {
		t.Fatalf("list = %q, want d,c,a", got)
	}
}

func TestRetentionAndEventsArePerUser(t *testing.T) {
	cfg := defaultConfig()
	cfg.RetentionItems = 2
	e := newEnv(t, cfg)
	e.create(t, e.other, "x1")
	e.create(t, e.other, "x2")
	mine := e.hub.Subscribe(e.user, "s1", 64)
	theirs := e.hub.Subscribe(e.other, "s2", 64)
	a := e.create(t, e.user, "a")
	e.create(t, e.user, "b")
	c := e.create(t, e.user, "c") // removes a: only my count is over
	if got := texts(e.all(t, e.other, 50)); got != "x2,x1" {
		t.Fatalf("other user's list = %q", got)
	}
	if got := texts(e.all(t, e.user, 50)); got != "c,b" {
		t.Fatalf("my list = %q", got)
	}
	if evs := received(theirs); len(evs) != 0 {
		t.Fatalf("other user got %+v", evs)
	}
	evs := received(mine)
	last := evs[len(evs)-1]
	if last.Type != items.EventDeleted || len(last.IDs) != 1 || last.IDs[0] != a.ID || evs[len(evs)-2].Item.ID != c.ID {
		t.Fatalf("my events %+v", evs)
	}
	// A sweep that removes items of both users sends each its own event.
	e.clock.Advance(31 * 24 * time.Hour)
	mustSweep(t, e)
	for name, sub := range map[string]*events.Subscription{"mine": mine, "theirs": theirs} {
		got := received(sub)
		if len(got) != 1 || got[0].Type != items.EventDeleted || len(got[0].IDs) != 2 {
			t.Fatalf("%s: %+v", name, got)
		}
	}
}

func TestBadLimit(t *testing.T) {
	e := newEnv(t, defaultConfig())
	for _, n := range []int{0, -1, -2} {
		if _, _, err := e.svc.List(context.Background(), e.user, nil, n); !errors.Is(err, items.ErrBadLimit) {
			t.Errorf("List limit %d: %v", n, err)
		}
		if _, _, err := e.svc.Search(context.Background(), e.user, "x", nil, n); !errors.Is(err, items.ErrBadLimit) {
			t.Errorf("Search limit %d: %v", n, err)
		}
	}
	got, next, err := e.svc.Search(context.Background(), e.user, "x", nil, 5)
	if err != nil || got == nil || len(got) != 0 || next != nil {
		t.Fatalf("empty search: %v %v %v (want an empty, non-nil slice)", got, next, err)
	}
}

func TestReturnedTimesMatchStoredPrecision(t *testing.T) {
	e := newEnv(t, defaultConfig())
	e.clock.Set(t0.Add(1234567 * time.Nanosecond))
	v := e.create(t, e.user, "x")
	yes := true
	u, err := e.svc.Update(context.Background(), e.user, v.ID, items.Patch{Sensitive: &yes})
	if err != nil {
		t.Fatal(err)
	}
	stored := e.all(t, e.user, 50)[0]
	if !u.ExpiresAt.Equal(stored.ExpiresAt) || !v.CreatedAt.Equal(stored.CreatedAt) || !u.ExpiresAt.Equal(t0.Add(15*time.Minute+time.Millisecond)) {
		t.Fatalf("returned %v/%v, stored %v/%v", v.CreatedAt, u.ExpiresAt, stored.CreatedAt, stored.ExpiresAt)
	}
}
