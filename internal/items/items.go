// Package items holds the rules of the clipboard history: validation,
// dedup, retention, expiry, search, and the order in which changes are
// committed and announced.
package items

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// Kinds and the MIME type of text items.
const (
	KindText = "text"
	TextMIME = "text/plain; charset=utf-8"
)

// InlineMax is the largest text that a View carries in full. Larger text
// carries a Preview of at most PreviewMax bytes.
const (
	InlineMax  = 64 << 10
	PreviewMax = 1 << 10
)

// Event types.
const (
	EventCreated = "item.created"
	EventUpdated = "item.updated"
	EventDeleted = "item.deleted"
)

var (
	ErrEmpty       = errors.New("items: empty content")
	ErrInvalidUTF8 = errors.New("items: content is not valid UTF-8")
	ErrTooLarge    = errors.New("items: content too large")
	ErrNotFound    = errors.New("items: not found")
	ErrBadLimit    = errors.New("items: limit must be at least 1")
)

// Record is an item as stored: the content is sealed.
type Record struct {
	ID        string
	UserID    int64
	Kind      string
	MIME      string
	Size      int64
	MAC       []byte
	Sealed    []byte
	Source    string
	CreatedAt time.Time
	Pinned    bool
	Sensitive bool
	ExpiresAt time.Time // zero: never
}

// Ref names one item of one user.
type Ref struct {
	UserID int64
	ID     string
}

// Repo is the storage the service needs. Reads outside a transaction
// skip items whose ExpiresAt is not after now.
type Repo interface {
	WithTx(ctx context.Context, fn func(TxRepo) error) error
	// List returns up to limit live items of userID that sort after the
	// cursor (all of them when after is nil), in list order: pinned
	// first, then newest first.
	List(ctx context.Context, userID int64, after *Cursor, limit int, now time.Time) ([]Record, error)
	// Scan calls fn for the live items of userID that sort after the
	// cursor, in list order, until fn returns false or an error.
	Scan(ctx context.Context, userID int64, after *Cursor, now time.Time, fn func(Record) (bool, error)) error
	Get(ctx context.Context, userID int64, id string, now time.Time) (Record, error)
	// MaxID returns the greatest item ID of any user, or "".
	MaxID(ctx context.Context) (string, error)
}

// TxRepo is the storage inside one write transaction.
type TxRepo interface {
	// FindByMAC finds the item of userID with this MAC, expired or not.
	FindByMAC(userID int64, mac []byte) (Record, bool, error)
	Insert(r Record) error
	// Rekey replaces the item oldID with r (new ID, time, seal and expiry).
	Rekey(oldID string, r Record) error
	Get(userID int64, id string, now time.Time) (Record, error)
	SetFlags(userID int64, id string, pinned, sensitive bool, expiresAt time.Time) error
	Delete(userID int64, id string, now time.Time) (bool, error)
	DeleteUnpinned(userID int64, now time.Time) ([]string, error)
	// DeleteExpired removes items with ExpiresAt <= now, pinned or not.
	DeleteExpired(now time.Time) ([]Ref, error)
	// DeleteUnpinnedBefore removes unpinned items created before cutoff.
	DeleteUnpinnedBefore(cutoff time.Time) ([]Ref, error)
	// DeleteUnpinnedBeyond keeps each user's newest n unpinned items
	// (by ID) and removes the rest.
	DeleteUnpinnedBeyond(n int) ([]Ref, error)
}

// Sealer encrypts contents and computes dedup MACs.
type Sealer interface {
	Seal(plaintext, aad []byte) []byte
	Open(blob, aad []byte) ([]byte, error)
	MAC(msg []byte) []byte
}

// Publisher announces committed changes.
type Publisher interface {
	Publish(userID int64, ev Event)
}

// Clock tells the time.
type Clock interface {
	Now() time.Time
}

// Event is a committed change. Created and Updated carry Item; Deleted
// carries IDs.
type Event struct {
	Type string
	Item View
	IDs  []string
}

// View is what callers see of an item. Text holds the whole content when
// Size <= InlineMax; otherwise Preview holds its first bytes.
type View struct {
	ID        string
	Kind      string
	MIME      string
	Size      int64
	CreatedAt time.Time
	Pinned    bool
	Sensitive bool
	ExpiresAt time.Time
	Text      string
	Preview   string
	Inline    bool // Text is set
}

// Config holds the retention and size rules.
type Config struct {
	RetentionItems int
	RetentionDays  int
	SensitiveTTL   time.Duration
	MaxTextBytes   int64
}

// Service applies the rules. Every write goes through one mutex that is
// held from the start of its transaction until its events are published,
// so events leave only after commit and in commit order.
type Service struct {
	repo  Repo
	seal  Sealer
	pub   Publisher
	clock Clock
	cfg   Config

	mu  sync.Mutex
	ids *idGen
}

// New returns a service. It reads the greatest stored ID so new IDs
// always sort above existing ones.
func New(ctx context.Context, repo Repo, seal Sealer, pub Publisher, clock Clock, cfg Config) (*Service, error) {
	maxID, err := repo.MaxID(ctx)
	if err != nil {
		return nil, err
	}
	ids, err := newIDGen(maxID)
	if err != nil {
		return nil, err
	}
	return &Service{repo: repo, seal: seal, pub: pub, clock: clock, cfg: cfg, ids: ids}, nil
}

// now returns the clock's time at the millisecond precision the database
// stores, so returned views and events equal what a later read returns.
func (s *Service) now() time.Time {
	return time.UnixMilli(s.clock.Now().UnixMilli()).UTC()
}

func aad(id string, userID int64) []byte {
	return []byte(id + "|" + strconv.FormatInt(userID, 10))
}

func (s *Service) mac(kind string, content []byte) []byte {
	msg := make([]byte, 0, len(kind)+1+len(content))
	msg = append(msg, kind...)
	msg = append(msg, 0)
	msg = append(msg, content...)
	return s.seal.MAC(msg)
}

// MaxTextBytes is the largest text item Create accepts.
func (s *Service) MaxTextBytes() int64 { return s.cfg.MaxTextBytes }

// Create adds a text item. If the same content exists for the user, that
// item moves to the top with a new ID instead, and bumped is true.
func (s *Service) Create(ctx context.Context, userID int64, source string, content []byte) (v View, bumped bool, err error) {
	switch {
	case len(content) == 0:
		return View{}, false, ErrEmpty
	case int64(len(content)) > s.cfg.MaxTextBytes:
		return View{}, false, ErrTooLarge
	case !utf8.Valid(content):
		return View{}, false, ErrInvalidUTF8
	}
	mac := s.mac(KindText, content)

	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	var out map[int64][]Event
	err = s.repo.WithTx(ctx, func(tx TxRepo) error {
		old, found, err := tx.FindByMAC(userID, mac)
		if err != nil {
			return err
		}
		id, created := s.ids.next(now)
		var mine []Event
		var rec Record
		if found {
			rec = old
			rec.ID, rec.CreatedAt = id, created
			if rec.Sensitive {
				rec.ExpiresAt = now.Add(s.cfg.SensitiveTTL)
			}
			rec.Sealed = s.seal.Seal(content, aad(rec.ID, userID))
			if err := tx.Rekey(old.ID, rec); err != nil {
				return err
			}
			mine = append(mine, Event{Type: EventDeleted, IDs: []string{old.ID}})
		} else {
			rec = Record{
				ID: id, UserID: userID, Kind: KindText, MIME: TextMIME,
				Size: int64(len(content)), MAC: mac, Source: source, CreatedAt: created,
			}
			rec.Sealed = s.seal.Seal(content, aad(rec.ID, userID))
			if err := tx.Insert(rec); err != nil {
				return err
			}
		}
		bumped = found
		v = viewOf(rec, content)
		mine = append(mine, Event{Type: EventCreated, Item: v})
		out, err = s.sweepTx(tx, now)
		if err != nil {
			return err
		}
		out[userID] = append(mine, out[userID]...)
		return nil
	})
	if err != nil {
		return View{}, false, err
	}
	for uid, evs := range out {
		s.publish(uid, evs)
	}
	return v, bumped, nil
}

// Patch changes flags; nil fields stay as they are.
type Patch struct {
	Pinned    *bool
	Sensitive *bool
}

// Update applies p to a live item. Marking an item sensitive starts its
// expiry clock; unmarking it clears the expiry.
func (s *Service) Update(ctx context.Context, userID int64, id string, p Patch) (View, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	var v View
	changed := false
	err := s.repo.WithTx(ctx, func(tx TxRepo) error {
		rec, err := tx.Get(userID, id, now)
		if err != nil {
			return err
		}
		if p.Pinned != nil && *p.Pinned != rec.Pinned {
			rec.Pinned, changed = *p.Pinned, true
		}
		if p.Sensitive != nil && *p.Sensitive != rec.Sensitive {
			rec.Sensitive, changed = *p.Sensitive, true
			if rec.Sensitive {
				rec.ExpiresAt = now.Add(s.cfg.SensitiveTTL)
			} else {
				rec.ExpiresAt = time.Time{}
			}
		}
		if changed {
			if err := tx.SetFlags(userID, id, rec.Pinned, rec.Sensitive, rec.ExpiresAt); err != nil {
				return err
			}
		}
		v, err = s.view(rec)
		return err
	})
	if err != nil {
		return View{}, err
	}
	if changed {
		s.publish(userID, []Event{{Type: EventUpdated, Item: v}})
	}
	return v, nil
}

// Delete removes one live item.
func (s *Service) Delete(ctx context.Context, userID int64, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	var ok bool
	err := s.repo.WithTx(ctx, func(tx TxRepo) (err error) {
		ok, err = tx.Delete(userID, id, now)
		return err
	})
	if err != nil {
		return err
	}
	if !ok {
		return ErrNotFound
	}
	s.publish(userID, []Event{{Type: EventDeleted, IDs: []string{id}}})
	return nil
}

// Clear removes every unpinned item of the user and returns how many.
func (s *Service) Clear(ctx context.Context, userID int64) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	var ids []string
	err := s.repo.WithTx(ctx, func(tx TxRepo) (err error) {
		ids, err = tx.DeleteUnpinned(userID, now)
		return err
	})
	if err != nil {
		return 0, err
	}
	if len(ids) > 0 {
		s.publish(userID, []Event{{Type: EventDeleted, IDs: ids}})
	}
	return len(ids), nil
}

// Sweep applies expiry and retention to every user.
func (s *Service) Sweep(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	var swept map[int64][]Event
	err := s.repo.WithTx(ctx, func(tx TxRepo) (err error) {
		swept, err = s.sweepTx(tx, now)
		return err
	})
	if err != nil {
		return err
	}
	for uid, evs := range swept {
		s.publish(uid, evs)
	}
	return nil
}

// sweepTx applies, in order: sensitive expiry (pinned or not), the age
// limit, and the count limit. Pinned items count toward neither limit.
// It returns one deletion event per affected user.
func (s *Service) sweepTx(tx TxRepo, now time.Time) (map[int64][]Event, error) {
	var refs []Ref
	expired, err := tx.DeleteExpired(now)
	if err != nil {
		return nil, err
	}
	refs = append(refs, expired...)
	old, err := tx.DeleteUnpinnedBefore(now.AddDate(0, 0, -s.cfg.RetentionDays))
	if err != nil {
		return nil, err
	}
	refs = append(refs, old...)
	extra, err := tx.DeleteUnpinnedBeyond(s.cfg.RetentionItems)
	if err != nil {
		return nil, err
	}
	refs = append(refs, extra...)

	byUser := map[int64][]string{}
	for _, r := range refs {
		byUser[r.UserID] = append(byUser[r.UserID], r.ID)
	}
	out := map[int64][]Event{}
	for uid, ids := range byUser {
		out[uid] = []Event{{Type: EventDeleted, IDs: ids}}
	}
	return out, nil
}

// List returns up to limit live items that sort after the cursor (from
// the start when after is nil), pinned first and then newest first, and
// the cursor for the next page (nil when there is none).
func (s *Service) List(ctx context.Context, userID int64, after *Cursor, limit int) ([]View, *Cursor, error) {
	if limit < 1 {
		return nil, nil, ErrBadLimit
	}
	recs, err := s.repo.List(ctx, userID, after, limit+1, s.now())
	if err != nil {
		return nil, nil, err
	}
	var next *Cursor
	if len(recs) > limit {
		recs = recs[:limit]
		next = cursorOf(recs[limit-1])
	}
	views := make([]View, 0, len(recs))
	for _, r := range recs {
		v, err := s.view(r)
		if err != nil {
			return nil, nil, err
		}
		views = append(views, v)
	}
	return views, next, nil
}

// Search returns up to limit live items that sort after the cursor and
// whose text contains q under Unicode simple case folding, in list order,
// and the cursor for the next page (nil when there is none). Contents are
// encrypted, so each candidate is opened and matched in memory.
func (s *Service) Search(ctx context.Context, userID int64, q string, after *Cursor, limit int) ([]View, *Cursor, error) {
	if limit < 1 {
		return nil, nil, ErrBadLimit
	}
	needle := fold(q)
	views := []View{}
	var last Record
	var next *Cursor
	err := s.repo.Scan(ctx, userID, after, s.now(), func(r Record) (bool, error) {
		content, err := s.open(r)
		if err != nil {
			return false, err
		}
		if !strings.Contains(fold(string(content)), needle) {
			return true, nil
		}
		if len(views) == limit {
			next = cursorOf(last)
			return false, nil
		}
		views = append(views, viewOf(r, content))
		last = r
		return true, nil
	})
	if err != nil {
		return nil, nil, err
	}
	return views, next, nil
}

// Raw returns the exact content of a live item.
func (s *Service) Raw(ctx context.Context, userID int64, id string) (View, []byte, error) {
	r, err := s.repo.Get(ctx, userID, id, s.now())
	if err != nil {
		return View{}, nil, err
	}
	content, err := s.open(r)
	if err != nil {
		return View{}, nil, err
	}
	return viewOf(r, content), content, nil
}

func (s *Service) open(r Record) ([]byte, error) {
	return s.seal.Open(r.Sealed, aad(r.ID, r.UserID))
}

func (s *Service) view(r Record) (View, error) {
	content, err := s.open(r)
	if err != nil {
		return View{}, err
	}
	return viewOf(r, content), nil
}

func (s *Service) publish(userID int64, evs []Event) {
	for _, ev := range evs {
		s.pub.Publish(userID, ev)
	}
}

func viewOf(r Record, content []byte) View {
	v := View{
		ID: r.ID, Kind: r.Kind, MIME: r.MIME, Size: r.Size, CreatedAt: r.CreatedAt,
		Pinned: r.Pinned, Sensitive: r.Sensitive, ExpiresAt: r.ExpiresAt,
	}
	if len(content) <= InlineMax {
		v.Text, v.Inline = string(content), true
	} else {
		v.Preview = string(truncateRunes(content, PreviewMax))
	}
	return v
}

// truncateRunes returns the longest prefix of b of at most n bytes that
// does not cut a UTF-8 sequence.
func truncateRunes(b []byte, n int) []byte {
	if len(b) <= n {
		return b
	}
	for n > 0 && !utf8.RuneStart(b[n]) {
		n--
	}
	return b[:n]
}

// fold maps every rune to the smallest rune of its simple case folding
// orbit, so fold(a) == fold(b) exactly when strings.EqualFold(a, b).
func fold(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		b.WriteRune(foldRune(r))
	}
	return b.String()
}

func foldRune(r rune) rune {
	min := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		if f < min {
			min = f
		}
	}
	return min
}
