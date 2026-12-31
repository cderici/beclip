// Package items holds the rules of the clipboard history: validation,
// dedup, retention, expiry, search, and the order in which changes are
// committed and announced.
package items

import (
	"bytes"
	"context"
	"errors"
	"mime"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// Kinds and the MIME type of text items.
const (
	KindText  = "text"
	KindImage = "image"
	KindFile  = "file"
	TextMIME  = "text/plain; charset=utf-8"
)

// imageTypes are the image types the page shows inline (see sniffImage).
var imageTypes = map[string]bool{"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true}

// InlineMax is the largest text that a View carries in full. Larger text
// carries a Preview of at most PreviewMax bytes.
const (
	InlineMax  = 64 << 10
	PreviewMax = 1 << 10
)

// MaxNoteRunes is the longest note of an item, in characters after
// normalization (see normalizeNote).
const MaxNoteRunes = 1000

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
	ErrNoteTooLong = errors.New("items: note too long")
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
	// Name is the sealed file name of an image or file, nil for text.
	Name []byte
	// Note is the sealed note, nil when the item has none.
	Note []byte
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
	// FileContent returns the sealed bytes of a live image or file.
	FileContent(ctx context.Context, userID int64, id string, now time.Time) ([]byte, error)
	// MaxID returns the greatest item ID of any user, or "".
	MaxID(ctx context.Context) (string, error)
}

// TxRepo is the storage inside one write transaction.
type TxRepo interface {
	// FindByMAC finds the item of userID with this MAC, expired or not.
	FindByMAC(userID int64, mac []byte) (Record, bool, error)
	// Insert adds r; file is the sealed bytes of an image or file, nil for text.
	Insert(r Record, file []byte) error
	// Rekey replaces the item oldID with r (new ID, time, seal, expiry,
	// name, note and MIME); file replaces the sealed bytes of an image or
	// file.
	Rekey(oldID string, r Record, file []byte) error
	Get(userID int64, id string, now time.Time) (Record, error)
	SetFlags(userID int64, id string, pinned, sensitive bool, expiresAt time.Time) error
	// SetNote replaces the sealed note of an item; nil removes it.
	SetNote(userID int64, id string, note []byte) error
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

// View is what callers see of an item. For text, Text holds the whole
// content when Size <= InlineMax; otherwise Preview holds its first bytes.
// Images and files carry Name and neither.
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
	Inline    bool   // Text is set
	Name      string // file name of an image or file
	Note      string // "" when the item has no note
}

// Config holds the retention and size rules.
type Config struct {
	RetentionItems int
	RetentionDays  int
	SensitiveTTL   time.Duration
	MaxTextBytes   int64
	MaxFileBytes   int64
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

// nameAAD binds a sealed file name to its item, apart from its content.
func nameAAD(id string, userID int64) []byte {
	return append(aad(id, userID), "|name"...)
}

// noteAAD binds a sealed note to its item, apart from its content and name.
func noteAAD(id string, userID int64) []byte {
	return append(aad(id, userID), "|note"...)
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

// Create adds a text item with a note ("" for none). If the same content
// exists for the user, that item moves to the top with a new ID instead,
// and bumped is true; it keeps its note when the new one is blank. An
// invalid note adds nothing.
func (s *Service) Create(ctx context.Context, userID int64, source string, content []byte, note string) (v View, bumped bool, err error) {
	switch {
	case len(content) == 0:
		return View{}, false, ErrEmpty
	case int64(len(content)) > s.cfg.MaxTextBytes:
		return View{}, false, ErrTooLarge
	case !utf8.Valid(content):
		return View{}, false, ErrInvalidUTF8
	}
	return s.add(ctx, userID, source, KindText, TextMIME, "", content, note)
}

// File is an uploaded image or file.
type File struct {
	Name    string // as the browser sent it
	MIME    string // declared media type
	Content []byte
}

// MaxFileBytes is the largest image or file CreateFile accepts.
func (s *Service) MaxFileBytes() int64 { return s.cfg.MaxFileBytes }

// CreateFile adds an image or a file. It is an image when the declared
// type is one the page shows inline and the bytes confirm it; otherwise a
// file. The same bytes again bump the existing item, which takes the new
// name and type. The note works as in Create.
func (s *Service) CreateFile(ctx context.Context, userID int64, source string, f File, note string) (v View, bumped bool, err error) {
	switch {
	case len(f.Content) == 0:
		return View{}, false, ErrEmpty
	case int64(len(f.Content)) > s.cfg.MaxFileBytes:
		return View{}, false, ErrTooLarge
	}
	kind, mt := classify(f.MIME, f.Content)
	return s.add(ctx, userID, source, kind, mt, cleanName(f.Name), f.Content, note)
}

// classify returns the kind and the bare media type of an upload.
func classify(declared string, content []byte) (kind, mediaType string) {
	mt, _, err := mime.ParseMediaType(declared)
	if err != nil || !strings.Contains(mt, "/") || strings.Contains(mt, "*") {
		mt = "application/octet-stream"
	}
	if imageTypes[mt] && sniffImage(content) == mt {
		return KindImage, mt
	}
	return KindFile, mt
}

// sniffImage returns the image type that content starts like, or "".
func sniffImage(content []byte) string {
	switch {
	case bytes.HasPrefix(content, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png"
	case bytes.HasPrefix(content, []byte("\xff\xd8\xff")):
		return "image/jpeg"
	case bytes.HasPrefix(content, []byte("GIF87a")), bytes.HasPrefix(content, []byte("GIF89a")):
		return "image/gif"
	case len(content) >= 12 && bytes.Equal(content[:4], []byte("RIFF")) && bytes.Equal(content[8:12], []byte("WEBP")):
		return "image/webp"
	}
	return ""
}

// cleanName keeps the last path element of a file name, without control
// characters, at most 255 bytes; an empty result is "file".
func cleanName(name string) string {
	name = strings.ToValidUTF8(name, "")
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(string(truncateRunes([]byte(strings.TrimSpace(name)), 255)))
	if name == "" {
		return "file"
	}
	return name
}

// add stores content as a new item, or bumps the user's item with the same
// content: it gets a new ID and time, the new name and type, and a fresh
// seal; it keeps its flags, and takes the new note or, when that is blank,
// keeps its own. name is empty for text.
func (s *Service) add(ctx context.Context, userID int64, source, kind, mediaType, name string, content []byte, newNote string) (v View, bumped bool, err error) {
	newNote, err = normalizeNote(newNote)
	if err != nil {
		return View{}, false, err
	}
	mac := s.mac(kind, content)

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
		note := newNote
		if found {
			rec = old
			rec.ID, rec.CreatedAt, rec.MIME = id, created, mediaType
			if rec.Sensitive {
				rec.ExpiresAt = now.Add(s.cfg.SensitiveTTL)
			}
			if note == "" {
				if note, err = s.openNote(old); err != nil {
					return err
				}
			}
		} else {
			rec = Record{
				ID: id, UserID: userID, Kind: kind, MIME: mediaType,
				Size: int64(len(content)), MAC: mac, Source: source, CreatedAt: created,
			}
		}
		// A note is sealed under the item's ID, which a bump changes.
		rec.Note = s.sealNote(note, rec.ID, userID)
		var file []byte
		if kind == KindText {
			rec.Sealed = s.seal.Seal(content, aad(rec.ID, userID))
			v = textView(rec, content, note)
		} else {
			rec.Sealed = []byte{}
			rec.Name = s.seal.Seal([]byte(name), nameAAD(rec.ID, userID))
			file = s.seal.Seal(content, aad(rec.ID, userID))
			v = fileView(rec, name, note)
		}
		if found {
			if err := tx.Rekey(old.ID, rec, file); err != nil {
				return err
			}
			mine = append(mine, Event{Type: EventDeleted, IDs: []string{old.ID}})
		} else if err := tx.Insert(rec, file); err != nil {
			return err
		}
		bumped = found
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

// Patch changes flags and the note; nil fields stay as they are.
type Patch struct {
	Pinned    *bool
	Sensitive *bool
	// Note replaces the note. Empty after normalization, it removes it.
	Note *string
}

// normalizeNote makes a note one line: every control character (newlines
// and tabs too) and every line or paragraph separator becomes a space,
// then surrounding white space is trimmed. The limit applies to the result.
func normalizeNote(note string) (string, error) {
	if !utf8.ValidString(note) {
		return "", ErrInvalidUTF8
	}
	note = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return ' '
		}
		return r
	}, note))
	if utf8.RuneCountInString(note) > MaxNoteRunes {
		return "", ErrNoteTooLong
	}
	return note, nil
}

// Update applies p to a live item. Marking an item sensitive starts its
// expiry clock; unmarking it clears the expiry. A patch with an invalid
// note changes nothing.
func (s *Service) Update(ctx context.Context, userID int64, id string, p Patch) (View, error) {
	var newNote *string
	if p.Note != nil {
		n, err := normalizeNote(*p.Note)
		if err != nil {
			return View{}, err
		}
		newNote = &n
	}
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
		flags := false
		if p.Pinned != nil && *p.Pinned != rec.Pinned {
			rec.Pinned, flags = *p.Pinned, true
		}
		if p.Sensitive != nil && *p.Sensitive != rec.Sensitive {
			rec.Sensitive, flags = *p.Sensitive, true
			if rec.Sensitive {
				rec.ExpiresAt = now.Add(s.cfg.SensitiveTTL)
			} else {
				rec.ExpiresAt = time.Time{}
			}
		}
		if flags {
			if err := tx.SetFlags(userID, id, rec.Pinned, rec.Sensitive, rec.ExpiresAt); err != nil {
				return err
			}
		}
		changed = flags
		note, err := s.openNote(rec)
		if err != nil {
			return err
		}
		if newNote != nil && *newNote != note {
			note, rec.Note = *newNote, s.sealNote(*newNote, rec.ID, userID)
			if err := tx.SetNote(userID, id, rec.Note); err != nil {
				return err
			}
			changed = true
		}
		content, err := s.open(rec)
		if err != nil {
			return err
		}
		v = s.viewWith(rec, content, note)
		return nil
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
// whose text (for images and files: name) or note contains q under Unicode
// simple case folding, in list order, and the cursor for the next page
// (nil when there is none). Contents and notes are encrypted, so each
// candidate is opened and matched in memory.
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
		note, err := s.openNote(r)
		if err != nil {
			return false, err
		}
		if !strings.Contains(fold(string(content)), needle) && !strings.Contains(fold(note), needle) {
			return true, nil
		}
		if len(views) == limit {
			next = cursorOf(last)
			return false, nil
		}
		views = append(views, s.viewWith(r, content, note))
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
	now := s.now()
	r, err := s.repo.Get(ctx, userID, id, now)
	if err != nil {
		return View{}, nil, err
	}
	if r.Kind == KindText {
		content, err := s.seal.Open(r.Sealed, aad(r.ID, r.UserID))
		if err != nil {
			return View{}, nil, err
		}
		note, err := s.openNote(r)
		if err != nil {
			return View{}, nil, err
		}
		return textView(r, content, note), content, nil
	}
	v, err := s.view(r)
	if err != nil {
		return View{}, nil, err
	}
	sealed, err := s.repo.FileContent(ctx, userID, id, now)
	if err != nil {
		return View{}, nil, err
	}
	content, err := s.seal.Open(sealed, aad(r.ID, r.UserID))
	if err != nil {
		return View{}, nil, err
	}
	return v, content, nil
}

// open returns what search matches besides the note: a text item's
// content, or the name of an image or file. It never reads file bytes.
func (s *Service) open(r Record) ([]byte, error) {
	if r.Kind == KindText {
		return s.seal.Open(r.Sealed, aad(r.ID, r.UserID))
	}
	return s.seal.Open(r.Name, nameAAD(r.ID, r.UserID))
}

// openNote returns the note of an item, "" when it has none.
func (s *Service) openNote(r Record) (string, error) {
	if r.Note == nil {
		return "", nil
	}
	b, err := s.seal.Open(r.Note, noteAAD(r.ID, r.UserID))
	return string(b), err
}

// sealNote seals the note of the item id; no note is nil.
func (s *Service) sealNote(note, id string, userID int64) []byte {
	if note == "" {
		return nil
	}
	return s.seal.Seal([]byte(note), noteAAD(id, userID))
}

func (s *Service) view(r Record) (View, error) {
	b, err := s.open(r)
	if err != nil {
		return View{}, err
	}
	note, err := s.openNote(r)
	if err != nil {
		return View{}, err
	}
	return s.viewWith(r, b, note), nil
}

// viewWith builds the view from what open and openNote returned.
func (s *Service) viewWith(r Record, opened []byte, note string) View {
	if r.Kind == KindText {
		return textView(r, opened, note)
	}
	return fileView(r, string(opened), note)
}

func (s *Service) publish(userID int64, evs []Event) {
	for _, ev := range evs {
		s.pub.Publish(userID, ev)
	}
}

func baseView(r Record, note string) View {
	return View{
		ID: r.ID, Kind: r.Kind, MIME: r.MIME, Size: r.Size, CreatedAt: r.CreatedAt,
		Pinned: r.Pinned, Sensitive: r.Sensitive, ExpiresAt: r.ExpiresAt, Note: note,
	}
}

// fileView is the view of an image or file: its name, no text.
func fileView(r Record, name, note string) View {
	v := baseView(r, note)
	v.Name = name
	return v
}

func textView(r Record, content []byte, note string) View {
	v := baseView(r, note)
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
