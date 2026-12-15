package server

import (
	"bufio"
	"context"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/cderici/beclip/internal/clock"
	"github.com/cderici/beclip/internal/events"
	"github.com/cderici/beclip/internal/items"
)

// sse is an open event stream read line by line in the background.
type sse struct {
	events chan string // "type data" for each event, ": comment" for comments
	closed chan struct{}
	cancel context.CancelFunc
}

// openStream connects to /api/events over real HTTP, as the browser does,
// and returns once the response headers have arrived.
func (c *client) openStream(t *testing.T, srv *httptest.Server) *sse {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/events", nil)
	req.Header.Set("X-Forwarded-For", c.ip)
	req.Header.Set("X-Forwarded-Proto", "https")
	for _, ck := range c.cookies {
		req.AddCookie(&http.Cookie{Name: ck.Name, Value: ck.Value})
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" ||
		resp.Header.Get("Cache-Control") != "no-store" || resp.Header.Get("X-Accel-Buffering") != "no" {
		cancel()
		t.Fatalf("stream: %d %v", resp.StatusCode, resp.Header)
	}
	s := &sse{events: make(chan string, 100), closed: make(chan struct{}), cancel: cancel}
	t.Cleanup(cancel)
	go func() {
		defer close(s.closed)
		defer resp.Body.Close()
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		var typ string
		for sc.Scan() {
			line := sc.Text()
			switch {
			case strings.HasPrefix(line, ": "):
				s.events <- line
			case strings.HasPrefix(line, "event: "):
				typ = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				s.events <- typ + " " + strings.TrimPrefix(line, "data: ")
			}
		}
	}()
	return s
}

func (s *sse) next(t *testing.T) string {
	t.Helper()
	select {
	case ev := <-s.events:
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("no event within 5 s")
		return ""
	}
}

// nextEvent skips comments.
func (s *sse) nextEvent(t *testing.T) string {
	t.Helper()
	for {
		if ev := s.next(t); !strings.HasPrefix(ev, ":") {
			return ev
		}
	}
}

func (s *sse) waitClosed(t *testing.T) {
	t.Helper()
	select {
	case <-s.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("stream did not close")
	}
}

// liveServer serves the app over real TCP; 127.0.0.1 counts as the proxy.
func liveServer(t *testing.T, mod ...func(*Deps)) (*app, *httptest.Server) {
	a := newApp(t, append([]func(*Deps){func(d *Deps) {
		d.TrustedProxies = append(d.TrustedProxies, netip.MustParsePrefix("127.0.0.1/32"))
	}}, mod...)...)
	srv := httptest.NewServer(a.handler)
	t.Cleanup(func() { a.handler.CloseStreams(); srv.Close() })
	return a, srv
}

func TestStreamCarriesChangesToOtherSessions(t *testing.T) {
	a, srv := liveServer(t)
	writer := a.loggedIn()
	reader := a.client()
	reader.authr, reader.cred = writer.authr, writer.cred
	if res := reader.login(); res.code != 204 {
		t.Fatalf("login: %d", res.code)
	}
	s := reader.openStream(t, srv)
	if got := s.next(t); got != ": open" {
		t.Fatalf("first line %q", got)
	}
	item := decode[itemJSON](t, writer.push("hello").body)
	want := `item.created {"id":"` + item.ID + `","kind":"text","mime":"text/plain; charset=utf-8","size":5,` +
		`"created_at":"2026-11-23T12:00:00.000Z","pinned":false,"sensitive":false,"expires_at":null,"text":"hello"}`
	if got := s.nextEvent(t); got != want {
		t.Fatalf("created event\n got %s\nwant %s", got, want)
	}
	patched := writer.do("PATCH", "/api/items/"+item.ID, "application/json", `{"pinned":true}`)
	if got, want := s.nextEvent(t), "item.updated "+strings.TrimSuffix(patched.body, "\n"); got != want {
		t.Fatalf("updated event\n got %s\nwant %s", got, want)
	}
	noted := writer.do("PATCH", "/api/items/"+item.ID, "application/json", `{"note":"for later"}`)
	if got, want := s.nextEvent(t), "item.updated "+strings.TrimSuffix(noted.body, "\n"); got != want || !strings.Contains(got, `"note":"for later"`) {
		t.Fatalf("note event\n got %s\nwant %s", got, want)
	}
	writer.do("DELETE", "/api/items/"+item.ID, "", "")
	if got := s.nextEvent(t); got != `item.deleted {"ids":["`+item.ID+`"]}` {
		t.Fatalf("deleted event %s", got)
	}
}

func TestStreamHeartbeatAndSessionRecheck(t *testing.T) {
	a, srv := liveServer(t)
	c := a.loggedIn()
	s := c.openStream(t, srv)
	s.next(t) // ": open"
	waitForTickers(t, a)
	a.clock.Advance(25 * time.Second)
	if got := s.next(t); got != ": ping" {
		t.Fatalf("heartbeat %q", got)
	}
	// A deleted session (as "beclip admin" revocation does, from another
	// process that can't reach the hub) closes at the next heartbeat.
	if _, err := a.raw.Exec("DELETE FROM sessions"); err != nil {
		t.Fatal(err)
	}
	a.clock.Advance(25 * time.Second)
	s.waitClosed(t)
}

func TestLogoutClosesOnlyItsOwnStreams(t *testing.T) {
	a, srv := liveServer(t)
	c := a.loggedIn()
	other := a.client()
	other.authr, other.cred = c.authr, c.cred
	if res := other.login(); res.code != 204 {
		t.Fatalf("second login: %d", res.code)
	}
	mine, theirs := c.openStream(t, srv), other.openStream(t, srv)
	mine.next(t)
	theirs.next(t)
	if res := c.postJSON("/auth/logout", ""); res.code != 204 {
		t.Fatalf("logout: %d", res.code)
	}
	mine.waitClosed(t)
	other.push("still here")
	if got := theirs.nextEvent(t); !strings.HasPrefix(got, "item.created ") {
		t.Fatalf("other session's stream: %s", got)
	}
}

// TestEachWriteExtendsTheDeadline shortens the per-write deadline and
// checks that a stream idle for longer than it still delivers an event and
// a heartbeat: every write sets a fresh deadline.
func TestEachWriteExtendsTheDeadline(t *testing.T) {
	a, srv := liveServer(t)
	a.handler.s.writeTimeout = 300 * time.Millisecond
	c := a.loggedIn()
	s := c.openStream(t, srv)
	s.next(t)
	waitForTickers(t, a)
	time.Sleep(time.Second)
	c.push("late")
	if got := s.nextEvent(t); !strings.HasPrefix(got, "item.created ") {
		t.Fatalf("event after idle time: %s", got)
	}
	time.Sleep(time.Second)
	a.clock.Advance(25 * time.Second)
	if got := s.next(t); got != ": ping" {
		t.Fatalf("heartbeat after idle time: %q", got)
	}
}

// gatedHub pauses Subscribe until the test releases it, so a test can act
// between the session check and the subscription.
type gatedHub struct {
	Hub
	entered, release chan struct{}
}

func (g *gatedHub) Subscribe(userID int64, session string, buffer int) *events.Subscription {
	close(g.entered)
	<-g.release
	return g.Hub.Subscribe(userID, session, buffer)
}

func gated() (*gatedHub, func(*Deps)) {
	g := &gatedHub{entered: make(chan struct{}), release: make(chan struct{})}
	return g, func(d *Deps) { g.Hub = d.Hub; d.Hub = g }
}

// open releases a paused Subscribe (once).
func (g *gatedHub) open() {
	select {
	case <-g.release:
	default:
		close(g.release)
	}
}

// gatedServer is liveServer with a gated hub. A failing test still
// releases the hub before the server shuts down, so it can't hang.
func gatedServer(t *testing.T) (*gatedHub, *app, *httptest.Server) {
	g, mod := gated()
	a, srv := liveServer(t, mod)
	t.Cleanup(g.open)
	return g, a, srv
}

func streamRequest(t *testing.T, srv *httptest.Server, c *client) <-chan *http.Response {
	t.Helper()
	req, _ := http.NewRequest("GET", srv.URL+"/api/events", nil)
	req.Header.Set("X-Forwarded-For", c.ip)
	req.Header.Set("X-Forwarded-Proto", "https")
	req.AddCookie(&http.Cookie{Name: "__Host-beclip_session", Value: c.cookies["__Host-beclip_session"].Value})
	got := make(chan *http.Response, 1)
	go func() {
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Error(err)
			close(got)
			return
		}
		t.Cleanup(func() { resp.Body.Close() })
		got <- resp
	}()
	return got
}

func TestSubscribeHappensBeforeHeaders(t *testing.T) {
	g, a, srv := gatedServer(t)
	c := a.loggedIn()
	got := streamRequest(t, srv, c)
	select {
	case <-g.entered:
	case resp := <-got:
		t.Fatalf("response %v before the stream subscribed", resp)
	case <-time.After(5 * time.Second):
		t.Fatal("the stream never subscribed")
	}
	select {
	case <-got:
		t.Fatal("headers were sent before the stream subscribed")
	case <-time.After(200 * time.Millisecond):
	}
	g.open()
	select {
	case resp := <-got:
		if resp.StatusCode != 200 {
			t.Fatalf("stream: %d", resp.StatusCode)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no response after subscribing")
	}
}

func TestLogoutBeforeSubscribeRefusesTheStream(t *testing.T) {
	g, a, srv := gatedServer(t)
	c := a.loggedIn()
	got := streamRequest(t, srv, c)
	<-g.entered
	if _, err := a.raw.Exec("DELETE FROM sessions"); err != nil {
		t.Fatal(err)
	}
	g.open()
	if resp := <-got; resp == nil || resp.StatusCode != 401 {
		t.Fatalf("stream after its session ended: %v", resp)
	}
}

func TestUnexpectedPayloadClosesTheStream(t *testing.T) {
	a, srv := liveServer(t)
	s := a.loggedIn().openStream(t, srv)
	s.next(t)
	a.hub.Publish(1, events.Event{Type: "x", Data: "y"})
	s.waitClosed(t)
	if !strings.Contains(a.logs.String(), `"msg":"stream: unexpected event payload","type":"x"`) {
		t.Fatalf("logs %s", a.logs.String())
	}
}

func TestCloseStreamsEndsStreams(t *testing.T) {
	a, srv := liveServer(t)
	s := a.loggedIn().openStream(t, srv)
	s.next(t)
	a.handler.CloseStreams()
	s.waitClosed(t)
}

// TestStuckClientIsCut opens a stream over a raw connection that never
// reads, floods it, and checks that the handler gives up (its heartbeat
// ticker stops) once a write times out.
func TestStuckClientIsCut(t *testing.T) {
	a, srv := liveServer(t)
	a.handler.s.writeTimeout = 100 * time.Millisecond
	c := a.loggedIn()
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "GET /api/events HTTP/1.1\r\nHost: x\r\nX-Forwarded-For: %s\r\nX-Forwarded-Proto: https\r\nCookie: __Host-beclip_session=%s\r\n\r\n",
		c.ip, c.cookies["__Host-beclip_session"].Value)
	waitForTickers(t, a)
	big := items.Event{Type: items.EventDeleted, IDs: []string{strings.Repeat("x", 64<<10)}}
	deadline := time.Now().Add(10 * time.Second)
	for a.clock.HasTickers() {
		if time.Now().After(deadline) {
			t.Fatal("handler still running after its writes should have timed out")
		}
		a.hub.Publish(1, events.Event{Type: big.Type, Data: big})
		time.Sleep(time.Millisecond)
	}
}

func waitForTickers(t *testing.T, a *app) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !a.clock.HasTickers() {
		if time.Now().After(deadline) {
			t.Fatal("stream never started its heartbeat")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestSessionLookupFailureBeforeHeadersIs500(t *testing.T) {
	g, a, srv := gatedServer(t)
	c := a.loggedIn()
	got := streamRequest(t, srv, c)
	<-g.entered
	if _, err := a.raw.Exec("ALTER TABLE sessions RENAME TO sessions_gone"); err != nil {
		t.Fatal(err)
	}
	g.open()
	if resp := <-got; resp == nil || resp.StatusCode != 500 {
		t.Fatalf("stream when the session lookup fails: %v", resp)
	}
	if !strings.Contains(a.logs.String(), `"msg":"stream: session check failed"`) {
		t.Fatalf("logs %s", a.logs.String())
	}
}

// TestWriterWithoutDeadlinesIs500 uses a response writer that can't set
// deadlines (httptest.ResponseRecorder): the stream refuses to start
// rather than run without a write timeout.
func TestWriterWithoutDeadlinesIs500(t *testing.T) {
	a := newApp(t)
	res := a.loggedIn().do("GET", "/api/events", "", "")
	if res.code != 500 || !strings.Contains(a.logs.String(), `"msg":"stream: cannot set a write deadline"`) {
		t.Fatalf("%d, logs %s", res.code, a.logs.String())
	}
}

// headerProbe is a response writer that supports write deadlines, as a
// connection does. When the handler writes the headers, it records whether
// a ticker is running and ends the request.
type headerProbe struct {
	*httptest.ResponseRecorder
	clock          *clock.Fake
	cancel         context.CancelFunc
	tickerAtHeader bool
}

func (p *headerProbe) WriteHeader(code int) {
	p.tickerAtHeader = p.clock.HasTickers()
	p.cancel()
	p.ResponseRecorder.WriteHeader(code)
}

func (p *headerProbe) SetWriteDeadline(time.Time) error { return nil }

// TestHeartbeatStartsBeforeTheStreamOpens checks that the heartbeat ticker
// already runs when the stream's headers go out, so a client that sees the
// stream open can rely on its heartbeat schedule.
func TestHeartbeatStartsBeforeTheStreamOpens(t *testing.T) {
	a := newApp(t)
	c := a.loggedIn()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := &headerProbe{ResponseRecorder: httptest.NewRecorder(), clock: a.clock, cancel: cancel}
	a.handler.ServeHTTP(p, c.request("GET", "/api/events", "", "").WithContext(ctx))
	if p.Code != 200 || !p.tickerAtHeader {
		t.Fatalf("status %d, ticker running at the headers: %v", p.Code, p.tickerAtHeader)
	}
	if a.clock.HasTickers() {
		t.Fatal("the ticker still runs after the stream ended")
	}
}

// TestDeletedPasskeyStreamClosesAtHeartbeat deletes a passkey the way
// "beclip admin passkey delete" does, from outside the server process,
// and checks that only that passkey's stream ends, at the next heartbeat.
func TestDeletedPasskeyStreamClosesAtHeartbeat(t *testing.T) {
	a, srv := liveServer(t)
	laptop := a.loggedIn()
	phone := a.client()
	link := decode[map[string]string](t, laptop.postJSON("/api/enrollments", "").body)["link"]
	if res := phone.register(strings.TrimPrefix(link, testOrigin+"/enroll#t="), "phone"); res.code != 204 {
		t.Fatalf("phone: %d", res.code)
	}
	ls, ps := laptop.openStream(t, srv), phone.openStream(t, srv)
	ls.next(t)
	ps.next(t)
	pks, err := a.auth.ListPasskeys(context.Background())
	if err != nil || len(pks) != 2 {
		t.Fatalf("passkeys %v %v", pks, err)
	}
	phoneKey := pks[0]
	if phoneKey.Label != "phone" {
		phoneKey = pks[1]
	}
	if _, _, err := a.auth.DeletePasskey(context.Background(), hex.EncodeToString(phoneKey.ID), "local"); err != nil {
		t.Fatal(err)
	}
	a.clock.Advance(25 * time.Second)
	ps.waitClosed(t)
	if got := ls.next(t); got != ": ping" {
		t.Fatalf("laptop stream: %q", got)
	}
}
