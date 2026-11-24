package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cderici/beclip/internal/clock"
)

// testEnv returns a valid environment with a key file and data dir under t.TempDir.
func testEnv(t *testing.T) map[string]string {
	t.Helper()
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "key")
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32))
	if err := os.WriteFile(keyFile, []byte(key), 0o600); err != nil {
		t.Fatal(err)
	}
	return map[string]string{
		"BECLIP_PUBLIC_URL": "http://localhost:8080",
		"BECLIP_LISTEN":     "127.0.0.1:0",
		"BECLIP_DATA_DIR":   filepath.Join(dir, "data"),
		"BECLIP_KEY_FILE":   keyFile,
	}
}

func getenv(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestUsageErrors(t *testing.T) {
	for _, args := range [][]string{nil, {"bogus"}} {
		var out, errOut bytes.Buffer
		code := run(context.Background(), args, getenv(nil), &out, &errOut)
		if code != 2 || !strings.Contains(errOut.String(), "usage: beclip <command>") {
			t.Errorf("args %q: code %d, stderr %q", args, code, errOut.String())
		}
	}
	var errOut bytes.Buffer
	run(context.Background(), []string{"bogus"}, getenv(nil), io.Discard, &errOut)
	if !strings.HasPrefix(errOut.String(), `beclip: unknown command "bogus"`) {
		t.Errorf("stderr %q", errOut.String())
	}
}

func TestServeConfigErrors(t *testing.T) {
	env := testEnv(t)
	env["BECLIP_RETENTION_DAYS"] = "0"
	var errOut bytes.Buffer
	if code := run(context.Background(), []string{"serve"}, getenv(env), io.Discard, &errOut); code != 1 {
		t.Fatalf("code %d", code)
	}
	if got := errOut.String(); got != "beclip: BECLIP_RETENTION_DAYS: must be positive\n" {
		t.Fatalf("stderr %q", got)
	}

	env = testEnv(t)
	env["BECLIP_LISTEN"] = "192.0.2.1:0" // TEST-NET-1: not a local address, so bind fails without DNS
	errOut.Reset()
	if code := run(context.Background(), []string{"serve"}, getenv(env), io.Discard, &errOut); code != 1 ||
		!strings.HasPrefix(errOut.String(), "beclip: BECLIP_LISTEN: listen tcp") {
		t.Fatalf("bad listen host: code %d, stderr %q", code, errOut.String())
	}

	env = testEnv(t)
	link := filepath.Join(t.TempDir(), "datalink")
	if err := os.Symlink(filepath.Dir(env["BECLIP_KEY_FILE"]), link); err != nil {
		t.Fatal(err)
	}
	env["BECLIP_DATA_DIR"] = link
	errOut.Reset()
	if code := run(context.Background(), []string{"serve"}, getenv(env), io.Discard, &errOut); code != 1 ||
		errOut.String() != "beclip: BECLIP_KEY_FILE: must not be inside BECLIP_DATA_DIR (after resolving symbolic links)\n" {
		t.Fatalf("key under symlinked data dir: code %d, stderr %q", code, errOut.String())
	}

	env = testEnv(t)
	env["BECLIP_KEY_FILE"] = filepath.Join(t.TempDir(), "missing")
	errOut.Reset()
	if code := run(context.Background(), []string{"serve"}, getenv(env), io.Discard, &errOut); code != 1 ||
		!strings.Contains(errOut.String(), "no such file or directory") {
		t.Fatalf("missing key: code %d, stderr %q", code, errOut.String())
	}
}

// TestServeLifecycle starts the real server, calls the health endpoints
// over TCP, and stops it by cancelling the context.
func TestServeLifecycle(t *testing.T) {
	env := testEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	pr, pw := io.Pipe()
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, []string{"serve"}, getenv(env), pw, io.Discard)
		pw.Close()
	}()

	lines := bufio.NewScanner(pr)
	var addr string
	for addr == "" && lines.Scan() {
		var rec struct{ Msg, Addr string }
		if err := json.Unmarshal(lines.Bytes(), &rec); err != nil {
			t.Fatalf("log line %q: %v", lines.Text(), err)
		}
		if rec.Msg == "listening" {
			addr = rec.Addr
		}
	}
	go io.Copy(io.Discard, pr)

	for path, want := range map[string]string{"/healthz": "ok", "/readyz": "ready"} {
		resp, err := http.Get("http://" + addr + path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || string(body) != want {
			t.Errorf("%s = %d %q, want 200 %q", path, resp.StatusCode, body, want)
		}
	}

	// The whole stack is wired: the API refuses a request without a
	// session and sets the security headers. The peer is not a trusted
	// proxy, so the scheme comes from the connection (http), which matches
	// the public URL http://localhost:8080.
	resp, err := http.Get("http://" + addr + "/api/items")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 || !strings.HasPrefix(resp.Header.Get("Content-Security-Policy"), "default-src 'self'; script-src 'self';") {
		t.Errorf("/api/items without session = %d, CSP %q", resp.StatusCode, resp.Header.Get("Content-Security-Policy"))
	}

	if fi, err := os.Stat(filepath.Join(env["BECLIP_DATA_DIR"], "beclip.db")); err != nil || fi.Size() == 0 {
		t.Errorf("database file: %v", err)
	}
	if fi, err := os.Stat(env["BECLIP_DATA_DIR"]); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("data dir mode: %v %v", fi.Mode().Perm(), err)
	}

	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("exit code %d", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not stop")
	}
}

func TestSweeperRunsOnEachTickAndLogsErrors(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 11, 23, 0, 0, 0, 0, time.UTC))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := make(chan string, 10)
	ok := func(context.Context) error { calls <- "ok"; return nil }
	bad := func(context.Context) error { calls <- "bad"; return errors.New("disk full") }
	var logBuf syncBuffer
	log := slog.New(slog.NewJSONHandler(&logBuf, nil))
	stopped := make(chan struct{})
	go func() { runSweeper(ctx, clk, 30*time.Second, log, ok, bad); close(stopped) }()

	waitTicker(t, clk)
	clk.Advance(29 * time.Second)
	select {
	case c := <-calls:
		t.Fatalf("sweep %q ran before the interval", c)
	case <-time.After(20 * time.Millisecond):
	}
	clk.Advance(time.Second)
	for _, want := range []string{"ok", "bad"} {
		select {
		case got := <-calls:
			if got != want {
				t.Fatalf("call %q, want %q", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("sweep %q did not run", want)
		}
	}
	cancel()
	<-stopped
	if !strings.Contains(logBuf.String(), `"msg":"sweep failed","err":"disk full"`) {
		t.Fatalf("log %q", logBuf.String())
	}
}

// waitTicker waits until the goroutine under test has created its ticker.
func waitTicker(t *testing.T, clk *clock.Fake) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !clk.HasTickers() {
		if time.Now().After(deadline) {
			t.Fatal("no ticker created")
		}
		time.Sleep(time.Millisecond)
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestAdminEnroll(t *testing.T) {
	env := testEnv(t)
	var out, errOut bytes.Buffer
	code := run(context.Background(), []string{"admin", "enroll", "--name", "caner"}, getenv(env), &out, &errOut)
	if code != 0 {
		t.Fatalf("code %d, stderr %q", code, errOut.String())
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "Open this link on the device to register (one use, valid until ") ||
		!strings.HasPrefix(lines[1], "http://localhost:8080/enroll#t=") || len(lines[1]) != len("http://localhost:8080/enroll#t=")+43 {
		t.Fatalf("output %q", out.String())
	}
	if _, err := os.Stat(filepath.Join(env["BECLIP_DATA_DIR"], "beclip.db")); err != nil {
		t.Fatalf("admin enroll on a fresh data dir did not create the database: %v", err)
	}

	for _, args := range [][]string{{"admin"}, {"admin", "bogus"}, {"admin", "enroll", "extra"}, {"admin", "enroll", "--bogus"}} {
		errOut.Reset()
		if code := run(context.Background(), args, getenv(env), io.Discard, &errOut); code != 2 ||
			!strings.Contains(errOut.String(), "usage: beclip <command>") {
			t.Errorf("args %q: code %d, stderr %q", args, code, errOut.String())
		}
	}

	errOut.Reset()
	if code := run(context.Background(), []string{"admin", "enroll", "--name", " "}, getenv(env), io.Discard, &errOut); code != 1 ||
		errOut.String() != "beclip: auth: user name must be 1 to 64 characters\n" {
		t.Fatalf("blank name: code %d, stderr %q", code, errOut.String())
	}

	env["BECLIP_PUBLIC_URL"] = ""
	errOut.Reset()
	if code := run(context.Background(), []string{"admin", "enroll"}, getenv(env), io.Discard, &errOut); code != 1 ||
		errOut.String() != "beclip: BECLIP_PUBLIC_URL: required\n" {
		t.Fatalf("missing config: code %d, stderr %q", code, errOut.String())
	}
}
