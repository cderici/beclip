package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/descope/virtualwebauthn"

	"github.com/cderici/beclip/internal/clock"
	"github.com/cderici/beclip/web"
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

// liveServe is "beclip serve" running on a free port with one signed-in
// session, made with a software passkey over real HTTP.
type liveServe struct {
	port    int
	base    string
	session string
	cancel  context.CancelFunc
	done    chan int
	logs    *syncBuffer
}

func startServe(t *testing.T) *liveServe {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	env := testEnv(t)
	base := fmt.Sprintf("http://localhost:%d", port)
	env["BECLIP_LISTEN"] = fmt.Sprintf("127.0.0.1:%d", port)
	env["BECLIP_PUBLIC_URL"] = base

	var out bytes.Buffer
	if code := run(context.Background(), []string{"admin", "enroll"}, getenv(env), &out, io.Discard); code != 0 {
		t.Fatalf("admin enroll: %d", code)
	}
	_, token, _ := strings.Cut(strings.TrimSpace(out.String()), "#t=")

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ls := &liveServe{port: port, base: base, cancel: cancel, done: make(chan int, 1), logs: &syncBuffer{}}
	go func() { ls.done <- run(ctx, []string{"serve"}, getenv(env), ls.logs, io.Discard) }()
	waitHTTP(t, fmt.Sprintf("http://127.0.0.1:%d/healthz", port))

	rp := virtualwebauthn.RelyingParty{ID: "localhost", Name: "BeClip", Origin: base}
	authr := virtualwebauthn.NewAuthenticator()
	cred := virtualwebauthn.NewCredential(virtualwebauthn.KeyTypeEC2)
	cookies := map[string]string{}
	post := func(path, body string) string {
		b, c := ls.post(t, path, "application/json", body, cookies)
		for k, v := range c {
			cookies[k] = v
		}
		return b
	}
	opts, err := virtualwebauthn.ParseAttestationOptions(post("/auth/webauthn/register/begin", `{"token":"`+token+`","label":"test"}`))
	if err != nil {
		t.Fatal(err)
	}
	post("/auth/webauthn/register/finish", virtualwebauthn.CreateAttestationResponse(rp, authr, cred, *opts))
	ls.session = cookies["__Host-beclip_session"]
	return ls
}

// post sends a same-origin POST and returns the body and the cookies set.
func (ls *liveServe) post(t *testing.T, path, ctype, body string, cookies map[string]string) (string, map[string]string) {
	t.Helper()
	req, _ := http.NewRequest("POST", fmt.Sprintf("http://127.0.0.1:%d%s", ls.port, path), strings.NewReader(body))
	req.Header.Set("Origin", ls.base)
	req.Header.Set("Content-Type", ctype)
	for k, v := range cookies {
		req.AddCookie(&http.Cookie{Name: k, Value: v})
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	set := map[string]string{}
	for _, c := range resp.Cookies() {
		set[c.Name] = c.Value
	}
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		t.Fatalf("%s: %d %s", path, resp.StatusCode, b)
	}
	return string(b), set
}

// waitExit cancels serve and checks that it shut down gracefully: exit
// code 0, no forced close of connections, and well within the shutdown
// budget.
func (ls *liveServe) waitExit(t *testing.T) {
	t.Helper()
	start := time.Now()
	ls.cancel()
	select {
	case code := <-ls.done:
		took := time.Since(start)
		if code != 0 || took > shutdownTimeout*8/10 || strings.Contains(ls.logs.String(), "graceful shutdown timed out") {
			t.Fatalf("exit %d after %v; logs:\n%s", code, took, ls.logs.String())
		}
	case <-time.After(30 * time.Second):
		t.Fatal("serve did not stop")
	}
}

// TestServeShutdownClosesStreams checks that cancelling the context stops
// the server promptly while a stream is open.
func TestServeShutdownClosesStreams(t *testing.T) {
	ls := startServe(t)
	req, _ := http.NewRequest("GET", fmt.Sprintf("http://127.0.0.1:%d/api/events", ls.port), nil)
	req.AddCookie(&http.Cookie{Name: "__Host-beclip_session", Value: ls.session})
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("stream: %v %v", resp, err)
	}
	defer resp.Body.Close()
	ls.waitExit(t)
}

// TestShutdownClosesStuckConnections runs shutdown against a server whose
// handler ignores the shutdown, as a stream blocked in a write does.
func TestShutdownClosesStuckConnections(t *testing.T) {
	entered := make(chan struct{})
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		close(entered)
		<-r.Context().Done() // Shutdown doesn't cancel this; closing the connection does
	})}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	resp, err := http.Get("http://" + ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	var logs syncBuffer
	start := time.Now()
	if err := shutdown(srv, 200*time.Millisecond, slog.New(slog.NewJSONHandler(&logs, nil))); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("shutdown took %v", d)
	}
	if _, err := io.ReadAll(resp.Body); err == nil {
		t.Fatal("the stuck connection was not closed")
	}
	if !strings.Contains(logs.String(), `"msg":"graceful shutdown timed out; closing connections"`) {
		t.Fatalf("log %s", logs.String())
	}
}

func waitHTTP(t *testing.T, url string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		resp, err := http.Get(url)
		if err == nil {
			resp.Body.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s never answered: %v", url, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestAdminRevocationAndBackupCommands(t *testing.T) {
	env := testEnv(t)
	runAdmin := func(args ...string) (int, string, string) {
		var out, errOut bytes.Buffer
		code := run(context.Background(), append([]string{"admin"}, args...), getenv(env), &out, &errOut)
		return code, out.String(), errOut.String()
	}
	if code, out, _ := runAdmin("passkey", "list"); code != 0 || out != "No passkeys. Run \"beclip admin enroll\" to add one.\n" {
		t.Fatalf("passkey list: %d %q", code, out)
	}
	if code, _, errOut := runAdmin("passkey", "delete", "zz"); code != 1 || errOut != "beclip: auth: a passkey id prefix is one or more hex digits\n" {
		t.Fatalf("passkey delete: %d %q", code, errOut)
	}
	if code, out, _ := runAdmin("sessions", "revoke"); code != 0 || out != "Ended 0 sessions. Every device must sign in again.\n" {
		t.Fatalf("sessions revoke: %d %q", code, out)
	}
	target := filepath.Join(t.TempDir(), "b.age")
	if code, _, errOut := runAdmin("backup", target); code != 1 ||
		errOut != "beclip: admin: give an age recipient with --recipient or BECLIP_BACKUP_RECIPIENT\n" {
		t.Fatalf("backup without recipient: %d %q", code, errOut)
	}
	id, _ := age.GenerateX25519Identity()
	if code, out, errOut := runAdmin("backup", "--recipient", id.Recipient().String(), target); code != 0 ||
		!strings.HasPrefix(out, "Wrote an encrypted backup to "+target) {
		t.Fatalf("backup with flag: %d %q %q", code, out, errOut)
	}
	env["BECLIP_BACKUP_RECIPIENT"] = id.Recipient().String()
	target2 := filepath.Join(t.TempDir(), "b2.age")
	if code, _, errOut := runAdmin("backup", target2); code != 0 {
		t.Fatalf("backup with env recipient: %d %q", code, errOut)
	}
	if _, err := os.Stat(target2); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"passkey"}, {"passkey", "list", "x"}, {"passkey", "delete"}, {"passkey", "delete", "a", "b"},
		{"sessions"}, {"sessions", "revoke", "x"}, {"backup"}, {"backup", "a", "b"},
		{"passkey", "list", "--recipient", "r"}, {"backup", "--name", "x", "f"}, {"enroll", "--recipient", "r"},
		{"passkey", "list", "--name", "owner"}, {"sessions", "revoke", "--name", "owner"},
	} {
		if code, _, errOut := runAdmin(args...); code != 2 || !strings.Contains(errOut, "usage: beclip <command>") {
			t.Errorf("args %q: code %d, stderr %q", args, code, errOut)
		}
	}
}

// TestPageAssetsAreServed checks that every file the real page refers to
// (href and src in index.html, url() in style.css, the icons in the
// manifest) is served by "serve".
func TestPageAssetsAreServed(t *testing.T) {
	ls := startServe(t)
	defer ls.waitExit(t)
	html, err := fs.ReadFile(web.Files, "index.html")
	if err != nil {
		t.Fatal(err)
	}
	css, err := fs.ReadFile(web.Files, "style.css")
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, m := range regexp.MustCompile(`(?:href|src)="(/[^"]*)"`).FindAllStringSubmatch(string(html), -1) {
		paths = append(paths, m[1])
	}
	for _, m := range regexp.MustCompile(`url\("(/[^"]*)"\)`).FindAllStringSubmatch(string(css), -1) {
		paths = append(paths, m[1])
	}
	manifest, err := fs.ReadFile(web.Files, "manifest.webmanifest")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range regexp.MustCompile(`"src": "(/[^"]*)"`).FindAllStringSubmatch(string(manifest), -1) {
		paths = append(paths, m[1])
	}
	// The page registers the service worker from script, not from a link.
	paths = append(paths, "/sw.js")
	if len(paths) < 14 {
		t.Fatalf("found only %q; the patterns no longer match the page", paths)
	}
	for _, p := range paths {
		resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d%s", ls.port, p))
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || len(body) == 0 {
			t.Errorf("%s: %d, %d bytes", p, resp.StatusCode, len(body))
		}
	}
}
