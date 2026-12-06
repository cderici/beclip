package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cderici/beclip/internal/items"
)

func openTemp(t *testing.T) (*DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "beclip.db")
	d, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d, path
}

func userVersion(t *testing.T, d *DB) int {
	t.Helper()
	var v int
	if err := d.sql.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestMigrateFromEmpty(t *testing.T) {
	d, _ := openTemp(t)
	if got := userVersion(t, d); got != 3 || SchemaVersion() != 3 {
		t.Fatalf("user_version %d, SchemaVersion %d, want 3", got, SchemaVersion())
	}
	rows, err := d.sql.Query("SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var n string
		rows.Scan(&n)
		names = append(names, n)
	}
	want := "audit_log,enrollments,item_files,items,passkeys,sessions,users"
	if got := strings.Join(names, ","); got != want {
		t.Fatalf("tables %s, want %s", got, want)
	}
	if got := itemIndexes(t, d); got != "items_expires,items_user_mac,items_user_pinned_id" {
		t.Fatalf("item indexes %s", got)
	}
}

// itemIndexes lists the named indexes of the items table.
func itemIndexes(t *testing.T, d *DB) string {
	t.Helper()
	rows, err := d.sql.Query("SELECT name FROM sqlite_master WHERE type = 'index' AND tbl_name = 'items' AND sql IS NOT NULL ORDER BY name")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	return strings.Join(names, ",")
}

// TestMigrateFromVersion1 opens a database that has only the first
// migration, with an item in it: the item survives and the list index is
// replaced.
func TestMigrateFromVersion1(t *testing.T) {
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
		ms[0].sql,
		"PRAGMA user_version = 1",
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
	if got := userVersion(t, d); got != SchemaVersion() {
		t.Fatalf("user_version %d", got)
	}
	if got := itemIndexes(t, d); got != "items_expires,items_user_mac,items_user_pinned_id" {
		t.Fatalf("item indexes %s", got)
	}
	var id string
	if err := d.sql.QueryRow("SELECT id FROM items").Scan(&id); err != nil || id != "01JD0000000000000000000000" {
		t.Fatalf("item %q %v", id, err)
	}
}

// TestListWalksTheIndex checks that the list query reads the items after a
// cursor straight from items_user_pinned_id, without sorting.
func TestListWalksTheIndex(t *testing.T) {
	d, _ := openTemp(t)
	args := append(cursorArgs(&items.Cursor{ID: "01JD0000000000000000000000"}), sql.Named("user", 1), sql.Named("now", 0), sql.Named("limit", 50))
	rows, err := d.sql.Query("EXPLAIN QUERY PLAN SELECT "+itemCols+" FROM items WHERE "+listOrder+" LIMIT :limit", args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	want := "SEARCH items USING INDEX items_user_pinned_id (user_id=? AND (pinned,id)<(?,?))"
	if strings.Join(plan, "|") != want {
		t.Fatalf("plan %q, want %q", plan, want)
	}
}

func TestPragmasAreSet(t *testing.T) {
	d, _ := openTemp(t)
	checks := map[string]string{
		"journal_mode": "wal", "foreign_keys": "1", "busy_timeout": "5000",
		"synchronous": "1", "temp_store": "2",
	}
	for pragma, want := range checks {
		var got string
		if err := d.sql.QueryRow("PRAGMA " + pragma).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("%s = %s, want %s", pragma, got, want)
		}
	}
}

func TestReopenIsNoOp(t *testing.T) {
	d, path := openTemp(t)
	if _, err := d.sql.Exec("INSERT INTO users (name, created_at, webauthn_handle) VALUES ('owner', 1, x'01')"); err != nil {
		t.Fatal(err)
	}
	d.Close()
	d2, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer d2.Close()
	var n int
	d2.sql.QueryRow("SELECT COUNT(*) FROM users").Scan(&n)
	if n != 1 || userVersion(t, d2) != SchemaVersion() {
		t.Fatalf("users %d, user_version %d after reopen", n, userVersion(t, d2))
	}
}

func TestNewerSchemaIsRefused(t *testing.T) {
	d, path := openTemp(t)
	if _, err := d.sql.Exec(fmt.Sprintf("PRAGMA user_version = %d", SchemaVersion()+1)); err != nil {
		t.Fatal(err)
	}
	d.Close()
	_, err := Open(context.Background(), path)
	want := fmt.Sprintf("store: database schema version %d is newer than this binary's %d", SchemaVersion()+1, SchemaVersion())
	if err == nil || err.Error() != want {
		t.Fatalf("Open = %v, want %q", err, want)
	}
}

func TestPasskeyDeleteCascadesToSessions(t *testing.T) {
	d, _ := openTemp(t)
	res, err := d.sql.Exec("INSERT INTO users (name, created_at, webauthn_handle) VALUES ('owner', 1, x'01')")
	if err != nil {
		t.Fatal(err)
	}
	uid, _ := res.LastInsertId()
	for _, q := range []string{
		"INSERT INTO passkeys (id, user_id, credential, label, created_at) VALUES (x'01', ?, x'00', 'laptop', 1)",
		"INSERT INTO passkeys (id, user_id, credential, label, created_at) VALUES (x'02', ?, x'00', 'phone', 1)",
		"INSERT INTO sessions (id, user_id, passkey_id, created_at, expires_at, user_agent) VALUES (x'a1', ?, x'01', 1, 2, 'ua')",
		"INSERT INTO sessions (id, user_id, passkey_id, created_at, expires_at, user_agent) VALUES (x'a2', ?, x'02', 1, 2, 'ua')",
	} {
		if _, err := d.sql.Exec(q, uid); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.sql.Exec("DELETE FROM passkeys WHERE id = x'01'"); err != nil {
		t.Fatal(err)
	}
	var left []byte
	var n int
	d.sql.QueryRow("SELECT COUNT(*), MAX(id) FROM sessions").Scan(&n, &left)
	if n != 1 || string(left) != "\xa2" {
		t.Fatalf("sessions left: %d, %x; want only a2", n, left)
	}
}

func TestOpenEscapesPath(t *testing.T) {
	for _, name := range []string{"q?x", "h#x", "p%41x", "sp ace"} {
		dir := filepath.Join(t.TempDir(), name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "beclip.db")
		d, err := Open(context.Background(), path)
		if err != nil {
			t.Fatalf("%q: %v", name, err)
		}
		var mode string
		d.sql.QueryRow("PRAGMA journal_mode").Scan(&mode)
		d.Close()
		if _, err := os.Stat(path); err != nil || mode != "wal" {
			t.Errorf("%q: file %v, journal_mode %q", name, err, mode)
		}
	}
}

func TestEnrollmentHandleMatchesUser(t *testing.T) {
	d, _ := openTemp(t)
	_, err := d.sql.Exec("INSERT INTO enrollments (id, created_at, expires_at) VALUES (x'01', 1, 2)")
	if err == nil || !strings.Contains(err.Error(), "CHECK constraint failed") {
		t.Fatalf("enrollment without user and handle: %v", err)
	}
	if _, err := d.sql.Exec("INSERT INTO enrollments (id, webauthn_handle, user_name, created_at, expires_at) VALUES (x'02', x'aa', 'owner', 1, 2)"); err != nil {
		t.Fatalf("first-user enrollment: %v", err)
	}
}
