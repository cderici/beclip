package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cderici/beclip/internal/items"
)

func countFiles(t *testing.T, d *DB) int {
	t.Helper()
	var n int
	if err := d.sql.QueryRow("SELECT COUNT(*) FROM item_files").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func fileRecord(id string, pinned bool) items.Record {
	return items.Record{
		ID: id, UserID: 1, Kind: items.KindFile, MIME: "application/pdf", Size: 3,
		MAC: []byte("mac-" + id), Sealed: []byte{}, Source: "web", CreatedAt: time.UnixMilli(1000),
		Pinned: pinned, Name: []byte("sealed-name-" + id),
	}
}

// TestFileBytesLiveApart checks that the bytes of a file go to item_files,
// that only FileContent returns them, and that removing or rekeying the
// item carries them along.
func TestFileBytesLiveApart(t *testing.T) {
	d, _ := openTemp(t)
	ctx := context.Background()
	if _, err := d.sql.Exec("INSERT INTO users (id, name, created_at, webauthn_handle) VALUES (1, 'u', 0, x'01')"); err != nil {
		t.Fatal(err)
	}
	repo := d.Items()
	now := time.UnixMilli(2000)
	tx := func(fn func(items.TxRepo) error) {
		t.Helper()
		if err := repo.WithTx(ctx, fn); err != nil {
			t.Fatal(err)
		}
	}
	tx(func(r items.TxRepo) error {
		if err := r.Insert(fileRecord("01JD0000000000000000000001", false), []byte("one")); err != nil {
			return err
		}
		return r.Insert(fileRecord("01JD0000000000000000000002", true), []byte("two"))
	})

	got, err := repo.FileContent(ctx, 1, "01JD0000000000000000000001", now)
	if err != nil || string(got) != "one" {
		t.Fatalf("FileContent = %q, %v", got, err)
	}
	if _, err := repo.FileContent(ctx, 2, "01JD0000000000000000000001", now); !errors.Is(err, items.ErrNotFound) {
		t.Fatalf("another user's file: %v", err)
	}
	list, err := repo.List(ctx, 1, nil, 10, now)
	if err != nil || len(list) != 2 {
		t.Fatalf("List = %v, %v", list, err)
	}
	for _, rec := range list {
		if len(rec.Sealed) != 0 || !bytes.HasPrefix(rec.Name, []byte("sealed-name-")) {
			t.Errorf("record %s: content %q, name %q", rec.ID, rec.Sealed, rec.Name)
		}
	}

	// A bump: new id, name and MIME, new bytes.
	bumped := fileRecord("01JD0000000000000000000003", false)
	bumped.MIME, bumped.Name = "text/csv", []byte("sealed-new")
	tx(func(r items.TxRepo) error { return r.Rekey("01JD0000000000000000000001", bumped, []byte("ONE")) })
	got, err = repo.FileContent(ctx, 1, "01JD0000000000000000000003", now)
	if err != nil || string(got) != "ONE" {
		t.Fatalf("after Rekey: %q, %v", got, err)
	}
	rec, err := repo.Get(ctx, 1, "01JD0000000000000000000003", now)
	if err != nil || rec.MIME != "text/csv" || string(rec.Name) != "sealed-new" {
		t.Fatalf("rekeyed record %+v, %v", rec, err)
	}
	if n := countFiles(t, d); n != 2 {
		t.Fatalf("%d file rows after Rekey, want 2", n)
	}

	// Clearing unpinned items removes their bytes; deleting the pinned one too.
	tx(func(r items.TxRepo) error {
		_, err := r.DeleteUnpinned(1, now)
		return err
	})
	if n := countFiles(t, d); n != 1 {
		t.Fatalf("%d file rows after clear, want 1", n)
	}
	tx(func(r items.TxRepo) error {
		_, err := r.Delete(1, "01JD0000000000000000000002", now)
		return err
	})
	if n := countFiles(t, d); n != 0 {
		t.Fatalf("%d file rows after delete, want 0", n)
	}

	// The sweep's three rules carry the bytes away too.
	expiring := fileRecord("01JD0000000000000000000004", false)
	expiring.ExpiresAt = time.UnixMilli(1500)
	old := fileRecord("01JD0000000000000000000005", false)
	extra := []items.Record{fileRecord("01JD0000000000000000000006", false), fileRecord("01JD0000000000000000000007", false)}
	tx(func(r items.TxRepo) error {
		for i, rec := range append([]items.Record{expiring, old}, extra...) {
			if err := r.Insert(rec, []byte{byte(i)}); err != nil {
				return err
			}
		}
		return nil
	})
	steps := []struct {
		name string
		run  func(items.TxRepo) ([]items.Ref, error)
		left int
	}{
		{"expired", func(r items.TxRepo) ([]items.Ref, error) { return r.DeleteExpired(now) }, 3},
		{"too old", func(r items.TxRepo) ([]items.Ref, error) { return r.DeleteUnpinnedBefore(time.UnixMilli(1001)) }, 0},
	}
	for _, st := range steps {
		tx(func(r items.TxRepo) error {
			_, err := st.run(r)
			return err
		})
		if n := countFiles(t, d); n != st.left {
			t.Fatalf("%s: %d file rows, want %d", st.name, n, st.left)
		}
	}
	tx(func(r items.TxRepo) error {
		for i, rec := range extra {
			rec.CreatedAt = time.UnixMilli(5000)
			if err := r.Insert(rec, []byte{byte(i)}); err != nil {
				return err
			}
		}
		_, err := r.DeleteUnpinnedBeyond(1)
		return err
	})
	if n := countFiles(t, d); n != 1 {
		t.Fatalf("beyond the count: %d file rows, want 1", n)
	}
}

// TestOnlyFileMethodsTouchFileBytes parses the package's Go files and
// checks that the table item_files appears only in the methods that must
// read or write it (never in a shared constant or another function), so
// listing, search, flags and the sweep stay O(rows).
func TestOnlyFileMethodsTouchFileBytes(t *testing.T) {
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var users []string
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			owner := "package level"
			if fn, ok := decl.(*ast.FuncDecl); ok {
				owner = fn.Name.Name
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING && strings.Contains(lit.Value, "item_files") {
					users = append(users, owner)
				}
				return true
			})
		}
	}
	slices.Sort(users)
	users = slices.Compact(users)
	if want := []string{"FileContent", "Insert", "Rekey"}; !slices.Equal(users, want) {
		t.Fatalf("item_files is used by %v, want only %v", users, want)
	}
}

// TestMigrateFromVersion2 opens a database at schema version 2 with an
// item in it: the item stays, and the file table and name column appear.
func TestMigrateFromVersion2(t *testing.T) {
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
		ms[0].sql, ms[1].sql,
		"PRAGMA user_version = 2",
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
	var id string
	var name []byte
	if err := d.sql.QueryRow("SELECT id, name FROM items").Scan(&id, &name); err != nil || id != "01JD0000000000000000000000" || name != nil {
		t.Fatalf("item %q name %q: %v", id, name, err)
	}
	if n := countFiles(t, d); n != 0 {
		t.Fatalf("item_files has %d rows", n)
	}
}
