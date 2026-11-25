// Package admin implements the "beclip admin" commands. They run in their
// own process and work on the database directly.
package admin

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"filippo.io/age"

	"github.com/cderici/beclip/internal/auth"
)

// EnrollmentCreator makes one-time enrollment tokens.
type EnrollmentCreator interface {
	CreateEnrollment(ctx context.Context, name, ip string) (string, time.Time, error)
}

// Enroll creates a one-time link that registers a passkey and prints it.
// link turns a token into the page URL.
func Enroll(ctx context.Context, c EnrollmentCreator, link func(token string) string, name string, out io.Writer) error {
	token, expires, err := c.CreateEnrollment(ctx, name, "local")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "Open this link on the device to register (one use, valid until %s):\n%s\n",
		expires.UTC().Format(time.RFC3339), link(token))
	return err
}

// PasskeyManager lists and revokes passkeys and sessions.
type PasskeyManager interface {
	ListPasskeys(ctx context.Context) ([]auth.Passkey, error)
	DeletePasskey(ctx context.Context, prefix, ip string) (auth.Passkey, int, error)
	RevokeAllSessions(ctx context.Context, ip string) (int, error)
}

// shortID is the first 12 hex digits of a passkey ID, enough to name it.
func shortID(id []byte) string {
	h := hex.EncodeToString(id)
	if len(h) > 12 {
		h = h[:12]
	}
	return h
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return t.UTC().Format("2006-01-02 15:04Z")
}

// PasskeyList prints one line per passkey: short ID, label, creation and
// last use.
func PasskeyList(ctx context.Context, m PasskeyManager, out io.Writer) error {
	pks, err := m.ListPasskeys(ctx)
	if err != nil {
		return err
	}
	if len(pks) == 0 {
		_, err := fmt.Fprintln(out, "No passkeys. Run \"beclip admin enroll\" to add one.")
		return err
	}
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tLABEL\tCREATED\tLAST USED")
	for _, p := range pks {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", shortID(p.ID), p.Label, formatTime(p.CreatedAt), formatTime(p.LastUsedAt))
	}
	return w.Flush()
}

// PasskeyDelete deletes the passkey whose ID starts with prefix; its
// sessions end with it.
func PasskeyDelete(ctx context.Context, m PasskeyManager, prefix string, out io.Writer) error {
	p, left, err := m.DeletePasskey(ctx, prefix, "local")
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "Deleted passkey %s (%s) and ended its sessions.\n", shortID(p.ID), p.Label); err != nil {
		return err
	}
	if left == 0 {
		_, err = fmt.Fprintln(out, "No passkeys are left. Run \"beclip admin enroll\" to add one.")
	}
	return err
}

// SessionsRevoke ends every session.
func SessionsRevoke(ctx context.Context, m PasskeyManager, out io.Writer) error {
	n, err := m.RevokeAllSessions(ctx, "local")
	if err != nil {
		return err
	}
	noun := "sessions"
	if n == 1 {
		noun = "session"
	}
	_, err = fmt.Fprintf(out, "Ended %d %s. Every device must sign in again.\n", n, noun)
	return err
}

// Snapshotter writes a consistent copy of the database to a file.
type Snapshotter interface {
	VacuumInto(ctx context.Context, path string) error
}

// ErrNoRecipient means no age recipient was given for a backup.
var ErrNoRecipient = errors.New("admin: give an age recipient with --recipient or BECLIP_BACKUP_RECIPIENT")

// ErrTargetExists means the backup target already exists; Backup never
// overwrites a file, so it can't replace the database by mistake.
var ErrTargetExists = errors.New("admin: the backup target already exists")

// Backup writes an age-encrypted snapshot of the database to target, a
// file that must not exist yet. The plaintext snapshot exists only as a
// 0600 temporary file in dataDir and is removed before Backup returns.
// target appears only when complete: it is written to a temporary file,
// synced, and then linked into place, which fails if target exists.
func Backup(ctx context.Context, db Snapshotter, dataDir, recipient, target string, out io.Writer) (err error) {
	if strings.TrimSpace(recipient) == "" {
		return ErrNoRecipient
	}
	recipients, err := age.ParseRecipients(strings.NewReader(recipient))
	if err != nil {
		return fmt.Errorf("admin: age recipient: %w", err)
	}

	plain, err := os.CreateTemp(dataDir, ".backup-*.db") // created with mode 0600
	if err != nil {
		return err
	}
	plainPath := plain.Name()
	defer os.Remove(plainPath)
	if err := plain.Close(); err != nil {
		return err
	}
	if err := db.VacuumInto(ctx, plainPath); err != nil {
		return fmt.Errorf("admin: snapshot: %w", err)
	}

	enc, err := os.CreateTemp(filepath.Dir(target), ".beclip-backup-*")
	if err != nil {
		return err
	}
	encPath := enc.Name()
	defer func() {
		if err != nil {
			os.Remove(encPath)
		}
	}()
	if err := encryptFile(plainPath, enc, recipients); err != nil {
		enc.Close()
		return err
	}
	if err := enc.Sync(); err != nil {
		enc.Close()
		return err
	}
	if err := enc.Close(); err != nil {
		return err
	}
	if err := os.Link(encPath, target); err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%w: %s", ErrTargetExists, target)
		}
		return err
	}
	if err := os.Remove(encPath); err != nil {
		return err
	}
	if err := syncDir(filepath.Dir(target)); err != nil {
		return err
	}
	fi, err := os.Stat(target)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "Wrote an encrypted backup to %s (%d bytes).\n"+
		"Restore with: age -d -i <identity file> %s > beclip.db\n"+
		"Items inside stay sealed with BECLIP_KEY_FILE: keep that key as well.\n",
		target, fi.Size(), target)
	return err
}

// syncDir makes a new directory entry durable.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func encryptFile(path string, dst io.Writer, recipients []age.Recipient) error {
	src, err := os.Open(path)
	if err != nil {
		return err
	}
	defer src.Close()
	w, err := age.Encrypt(dst, recipients...)
	if err != nil {
		return err
	}
	if _, err := io.Copy(w, src); err != nil {
		return err
	}
	return w.Close()
}
