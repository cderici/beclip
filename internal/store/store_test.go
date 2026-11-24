package store

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	if got := userVersion(t, d); got != 1 || SchemaVersion() != 1 {
		t.Fatalf("user_version %d, SchemaVersion %d, want 1", got, SchemaVersion())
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
	want := "audit_log,enrollments,items,passkeys,sessions,users"
	if got := strings.Join(names, ","); got != want {
		t.Fatalf("tables %s, want %s", got, want)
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
	if n != 1 || userVersion(t, d2) != 1 {
		t.Fatalf("users %d, user_version %d after reopen", n, userVersion(t, d2))
	}
}

func TestNewerSchemaIsRefused(t *testing.T) {
	d, path := openTemp(t)
	if _, err := d.sql.Exec("PRAGMA user_version = 2"); err != nil {
		t.Fatal(err)
	}
	d.Close()
	_, err := Open(context.Background(), path)
	want := "store: database schema version 2 is newer than this binary's 1"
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
