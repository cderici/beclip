package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/cderici/beclip/internal/items"
)

// TestNotesAreStored checks that a sealed note goes in and out with its
// item, that SetNote changes and removes it, and that Rekey writes the
// note it is given.
func TestNotesAreStored(t *testing.T) {
	d, _ := openTemp(t)
	ctx := context.Background()
	if _, err := d.sql.Exec("INSERT INTO users (id, name, created_at, webauthn_handle) VALUES (1, 'u', 0, x'01')"); err != nil {
		t.Fatal(err)
	}
	repo := d.Items()
	now := time.UnixMilli(2000)
	tx := func(fn func(items.TxRepo) error) error {
		return repo.WithTx(ctx, fn)
	}
	note := func(id string) []byte {
		t.Helper()
		r, err := repo.Get(ctx, 1, id, now)
		if err != nil {
			t.Fatal(err)
		}
		return r.Note
	}
	const a, b, c = "01JD0000000000000000000001", "01JD0000000000000000000002", "01JD0000000000000000000003"
	withNote := fileRecord(a, false)
	withNote.Note = []byte("sealed-note")
	if err := tx(func(r items.TxRepo) error {
		if err := r.Insert(withNote, []byte("one")); err != nil {
			return err
		}
		return r.Insert(fileRecord(b, false), []byte("two"))
	}); err != nil {
		t.Fatal(err)
	}
	if got := note(a); !bytes.Equal(got, []byte("sealed-note")) {
		t.Fatalf("note of a = %q", got)
	}
	if got := note(b); got != nil {
		t.Fatalf("note of b = %q, want nil", got)
	}

	if err := tx(func(r items.TxRepo) error { return r.SetNote(1, b, []byte("added")) }); err != nil {
		t.Fatal(err)
	}
	if got := note(b); !bytes.Equal(got, []byte("added")) {
		t.Fatalf("note of b after SetNote = %q", got)
	}
	if err := tx(func(r items.TxRepo) error { return r.SetNote(1, a, nil) }); err != nil {
		t.Fatal(err)
	}
	var isNull bool
	if err := d.sql.QueryRow("SELECT note IS NULL FROM items WHERE id = ?", a).Scan(&isNull); err != nil || !isNull {
		t.Fatalf("removed note is NULL: %v, %v", isNull, err)
	}
	if err := tx(func(r items.TxRepo) error { return r.SetNote(1, "01JD0000000000000000000009", []byte("x")) }); !errors.Is(err, items.ErrNotFound) {
		t.Fatalf("SetNote on a missing item: %v", err)
	}
	if err := tx(func(r items.TxRepo) error { return r.SetNote(2, b, []byte("x")) }); !errors.Is(err, items.ErrNotFound) {
		t.Fatalf("SetNote on another user's item: %v", err)
	}

	moved := fileRecord(c, false)
	moved.Note = []byte("resealed")
	if err := tx(func(r items.TxRepo) error { return r.Rekey(b, moved, nil) }); err != nil {
		t.Fatal(err)
	}
	if got := note(c); !bytes.Equal(got, []byte("resealed")) {
		t.Fatalf("note after Rekey = %q", got)
	}
}

// TestMigrateFromVersion3 checks that an item stored before notes existed
// reads back with no note.
func TestMigrateFromVersion3(t *testing.T) {
	path := filepath.Join(t.TempDir(), "beclip.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	ms, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		ms[0].sql, ms[1].sql, ms[2].sql,
		"PRAGMA user_version = 3",
		"INSERT INTO users (id, name, created_at, webauthn_handle) VALUES (1, 'u', 0, x'01')",
		"INSERT INTO items (id, user_id, kind, mime, size, content_mac, content, source, created_at) VALUES ('01JD0000000000000000000000', 1, 'text', 'text/plain', 1, x'aa', x'bb', 'web', 0)",
	} {
		if _, err := raw.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	raw.Close()
	d, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if got := userVersion(t, d); got != 4 {
		t.Fatalf("user_version %d, want 4", got)
	}
	r, err := d.Items().Get(context.Background(), 1, "01JD0000000000000000000000", time.UnixMilli(0))
	if err != nil || r.Note != nil || !bytes.Equal(r.Sealed, []byte{0xbb}) {
		t.Fatalf("item %+v: %v", r, err)
	}
}
