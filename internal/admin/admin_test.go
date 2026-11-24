package admin_test

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
