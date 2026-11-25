package admin_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"filippo.io/age"

	"github.com/cderici/beclip/internal/admin"
	"github.com/cderici/beclip/internal/auth"
	"github.com/cderici/beclip/internal/clock"
	"github.com/cderici/beclip/internal/store"
)

func TestEnrollPrintsWorkingLink(t *testing.T) {
	db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "beclip.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	clk := clock.NewFake(time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC))
	svc, err := auth.New(db.Auth(), clk, auth.DefaultConfig("clip.example.com", "https://clip.example.com"))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	link := func(tok string) string { return "https://clip.example.com/enroll#t=" + tok }
	if err := admin.Enroll(context.Background(), svc, link, "owner", &out); err != nil {
		t.Fatal(err)
	}
	head, url, ok := strings.Cut(strings.TrimSuffix(out.String(), "\n"), "\n")
	if !ok || head != "Open this link on the device to register (one use, valid until 2026-11-23T12:15:00Z):" {
		t.Fatalf("output %q", out.String())
	}
	token, ok := strings.CutPrefix(url, "https://clip.example.com/enroll#t=")
	if !ok || len(token) != 43 {
		t.Fatalf("link %q", url)
	}
	if _, err := svc.BeginRegistration(context.Background(), token, "laptop"); err != nil {
		t.Fatalf("printed token does not work: %v", err)
	}

	db.Close()
	out.Reset()
	if err := admin.Enroll(context.Background(), svc, link, "owner", &out); err == nil || out.Len() != 0 {
		t.Fatalf("closed database: err %v, printed %q", err, out.String())
	}
}

// adminEnv is a real database with the auth service on it.
type adminEnv struct {
	db   *store.DB
	auth *auth.Service
	path string
	dir  string
}

func newAdminEnv(t *testing.T) *adminEnv {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "beclip.db")
	db, err := store.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	svc, err := auth.New(db.Auth(), clock.NewFake(time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)), auth.DefaultConfig("clip.example.com", "https://clip.example.com"))
	if err != nil {
		t.Fatal(err)
	}
	return &adminEnv{db: db, auth: svc, path: path, dir: dir}
}

// exec runs SQL on a second connection to the same database.
func (e *adminEnv) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	raw, err := sql.Open("sqlite", "file:"+e.path+"?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(q, args...); err != nil {
		t.Fatal(err)
	}
}

func TestPasskeyListDeleteAndRevoke(t *testing.T) {
	e := newAdminEnv(t)
	var out bytes.Buffer
	if err := admin.PasskeyList(context.Background(), e.auth, &out); err != nil ||
		out.String() != "No passkeys. Run \"beclip admin enroll\" to add one.\n" {
		t.Fatalf("empty list: %q %v", out.String(), err)
	}
	e.exec(t, `INSERT INTO users (id, name, created_at, webauthn_handle) VALUES (1, 'owner', 0, x'01')`)
	e.exec(t, `INSERT INTO passkeys (id, user_id, credential, label, created_at, last_used_at) VALUES
		(x'0102030405060708090a', 1, x'7b7d', 'laptop', 1795435200000, 1795438800000),
		(x'aabbccddeeff', 1, x'7b7d', 'phone', 1795435260000, NULL)`)
	e.exec(t, `INSERT INTO sessions (id, user_id, passkey_id, created_at, expires_at, user_agent) VALUES
		(x'01', 1, x'aabbccddeeff', 0, 9999999999999, 'ua'), (x'02', 1, x'0102030405060708090a', 0, 9999999999999, 'ua')`)
	out.Reset()
	if err := admin.PasskeyList(context.Background(), e.auth, &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "ID") ||
		strings.Join(strings.Fields(lines[1]), " ") != "010203040506 laptop 2026-11-23 12:00Z 2026-11-23 13:00Z" ||
		strings.Join(strings.Fields(lines[2]), " ") != "aabbccddeeff phone 2026-11-23 12:01Z never" {
		t.Fatalf("list:\n%s", out.String())
	}

	out.Reset()
	if err := admin.PasskeyDelete(context.Background(), e.auth, "aabb", &out); err != nil ||
		out.String() != "Deleted passkey aabbccddeeff (phone) and ended its sessions.\n" {
		t.Fatalf("delete: %q %v", out.String(), err)
	}
	out.Reset()
	if err := admin.PasskeyDelete(context.Background(), e.auth, "01", &out); err != nil ||
		out.String() != "Deleted passkey 010203040506 (laptop) and ended its sessions.\nNo passkeys are left. Run \"beclip admin enroll\" to add one.\n" {
		t.Fatalf("delete last: %q %v", out.String(), err)
	}
	out.Reset()
	if err := admin.PasskeyDelete(context.Background(), e.auth, "01", &out); !errors.Is(err, auth.ErrNotFound) ||
		err.Error() != "auth: not found: no passkey id starts with 01" || out.Len() != 0 {
		t.Fatalf("delete missing: %q %v", out.String(), err)
	}

	e.exec(t, `INSERT INTO passkeys (id, user_id, credential, label, created_at) VALUES (x'cc', 1, x'7b7d', 'k', 0)`)
	e.exec(t, `INSERT INTO sessions (id, user_id, passkey_id, created_at, expires_at, user_agent) VALUES
		(x'03', 1, x'cc', 0, 9999999999999, 'ua'), (x'04', 1, x'cc', 0, 9999999999999, 'ua')`)
	out.Reset()
	if err := admin.SessionsRevoke(context.Background(), e.auth, &out); err != nil ||
		out.String() != "Ended 2 sessions. Every device must sign in again.\n" {
		t.Fatalf("revoke: %q %v", out.String(), err)
	}
	// One live session and one already expired: only the live one counts.
	e.exec(t, `INSERT INTO sessions (id, user_id, passkey_id, created_at, expires_at, user_agent) VALUES
		(x'05', 1, x'cc', 0, 9999999999999, 'ua'), (x'06', 1, x'cc', 0, 1, 'ua')`)
	out.Reset()
	if err := admin.SessionsRevoke(context.Background(), e.auth, &out); err != nil ||
		out.String() != "Ended 1 session. Every device must sign in again.\n" {
		t.Fatalf("revoke one: %q %v", out.String(), err)
	}
}

func decryptBackup(t *testing.T, id *age.X25519Identity, file, outPath string) {
	t.Helper()
	f, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	r, err := age.Decrypt(f, id)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outPath, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func countRows(t *testing.T, path, table string) int {
	t.Helper()
	raw, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var ok string
	if err := raw.QueryRow("PRAGMA integrity_check").Scan(&ok); err != nil || ok != "ok" {
		t.Fatalf("integrity_check: %q %v", ok, err)
	}
	var n int
	if err := raw.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestBackupRoundTrip(t *testing.T) {
	e := newAdminEnv(t)
	e.exec(t, `INSERT INTO users (id, name, created_at, webauthn_handle) VALUES (1, 'owner', 0, x'01')`)
	for i := range 20 {
		e.exec(t, `INSERT INTO items (id, user_id, kind, mime, size, content_mac, content, source, created_at)
			VALUES (?, 1, 'text', 'text/plain', 1, ?, x'00', 'web', 0)`, fmt.Sprintf("01J%023d", i), []byte{byte(i)})
	}
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "backup.age")
	var out bytes.Buffer
	if err := admin.Backup(context.Background(), e.db, e.dir, id.Recipient().String(), target, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.String(), "Wrote an encrypted backup to "+target+" (") ||
		!strings.Contains(out.String(), "Restore with: age -d -i <identity file> "+target+" > beclip.db\n") ||
		!strings.HasSuffix(out.String(), "Items inside stay sealed with BECLIP_KEY_FILE: keep that key as well.\n") {
		t.Fatalf("output %q", out.String())
	}
	fi, _ := os.Stat(target)
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("backup mode %v", fi.Mode().Perm())
	}
	head, _ := os.ReadFile(target)
	if !bytes.HasPrefix(head, []byte("age-encryption.org/v1\n")) || bytes.Contains(head, []byte("SQLite format")) {
		t.Fatal("backup is not age-encrypted")
	}
	restored := filepath.Join(t.TempDir(), "restored.db")
	decryptBackup(t, id, target, restored)
	if n := countRows(t, restored, "items"); n != 20 {
		t.Fatalf("restored %d items, want 20", n)
	}
	leftovers, _ := filepath.Glob(filepath.Join(e.dir, ".backup-*"))
	if len(leftovers) != 0 {
		t.Fatalf("plaintext snapshot left behind: %v", leftovers)
	}
}

func TestBackupWhileWriting(t *testing.T) {
	e := newAdminEnv(t)
	e.exec(t, `INSERT INTO users (id, name, created_at, webauthn_handle) VALUES (1, 'owner', 0, x'01')`)
	raw, err := sql.Open("sqlite", "file:"+e.path+"?_pragma=busy_timeout(5000)&_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	stop := make(chan struct{})
	written := make(chan int)
	go func() {
		n := 0
		for {
			select {
			case <-stop:
				written <- n
				return
			default:
			}
			if _, err := raw.Exec(`INSERT INTO items (id, user_id, kind, mime, size, content_mac, content, source, created_at)
				VALUES (?, 1, 'text', 'text/plain', 1, ?, x'00', 'web', 0)`, fmt.Sprintf("01J%023d", n), []byte(fmt.Sprint(n))); err != nil {
				t.Error(err)
			}
			n++
		}
	}()
	id, _ := age.GenerateX25519Identity()
	target := filepath.Join(t.TempDir(), "backup.age")
	time.Sleep(20 * time.Millisecond)
	err = admin.Backup(context.Background(), e.db, e.dir, id.Recipient().String(), target, io.Discard)
	close(stop)
	total := <-written
	if err != nil {
		t.Fatal(err)
	}
	restored := filepath.Join(t.TempDir(), "restored.db")
	decryptBackup(t, id, target, restored)
	if n := countRows(t, restored, "items"); n == 0 || n > total {
		t.Fatalf("snapshot holds %d items, writer wrote %d", n, total)
	}
}

func TestBackupErrors(t *testing.T) {
	e := newAdminEnv(t)
	id, _ := age.GenerateX25519Identity()
	dir := t.TempDir()
	if err := admin.Backup(context.Background(), e.db, e.dir, "  ", filepath.Join(dir, "b.age"), io.Discard); !errors.Is(err, admin.ErrNoRecipient) {
		t.Fatalf("no recipient: %v", err)
	}
	if err := admin.Backup(context.Background(), e.db, e.dir, "age1nope", filepath.Join(dir, "b.age"), io.Discard); err == nil ||
		!strings.HasPrefix(err.Error(), "admin: age recipient: ") {
		t.Fatalf("bad recipient: %v", err)
	}
	if err := admin.Backup(context.Background(), e.db, e.dir, id.Recipient().String(), filepath.Join(dir, "missing", "b.age"), io.Discard); err == nil {
		t.Fatal("unwritable target: no error")
	}
	// An existing target is never overwritten, the database least of all,
	// and the encrypted temporary file is removed.
	for _, existing := range []string{e.path, mustWrite(t, filepath.Join(dir, "old.age"), "keep me")} {
		err := admin.Backup(context.Background(), e.db, e.dir, id.Recipient().String(), existing, io.Discard)
		if !errors.Is(err, admin.ErrTargetExists) {
			t.Fatalf("existing target %s: %v", existing, err)
		}
	}
	if err := e.db.Ping(context.Background()); err != nil {
		t.Fatalf("database after a refused backup onto it: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "old.age")); string(b) != "keep me" {
		t.Fatalf("existing file changed: %q", b)
	}
	for _, pattern := range []string{filepath.Join(dir, ".beclip-backup-*"), filepath.Join(e.dir, ".beclip-backup-*"), filepath.Join(e.dir, ".backup-*")} {
		if m, _ := filepath.Glob(pattern); len(m) != 0 {
			t.Fatalf("temporary files left behind: %v", m)
		}
	}
	os.Remove(filepath.Join(dir, "old.age"))

	// A failed snapshot leaves no files behind.
	e.db.Close()
	if err := admin.Backup(context.Background(), e.db, e.dir, id.Recipient().String(), filepath.Join(dir, "c.age"), io.Discard); err == nil {
		t.Fatal("closed database: no error")
	}
	for _, pattern := range []string{filepath.Join(e.dir, ".backup-*"), filepath.Join(dir, "*")} {
		if m, _ := filepath.Glob(pattern); len(m) != 0 {
			t.Fatalf("files left behind: %v", m)
		}
	}
}

func mustWrite(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
