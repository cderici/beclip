package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
