package auth_test

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/descope/virtualwebauthn"

	"github.com/cderici/beclip/internal/auth"
	"github.com/cderici/beclip/internal/clock"
	"github.com/cderici/beclip/internal/store"
)

var t0 = time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)

const origin = "https://clip.example.com"

var rp = virtualwebauthn.RelyingParty{ID: "clip.example.com", Name: "BeClip", Origin: origin}

type env struct {
	db    *store.DB
	raw   *sql.DB // a second connection for checks the API doesn't offer
	clock *clock.Fake
	cfg   auth.Config
	svc   *auth.Service
}

func newEnv(t *testing.T, mod ...func(*auth.Config)) *env {
	t.Helper()
	path := filepath.Join(t.TempDir(), "beclip.db")
	db, err := store.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	cfg := auth.DefaultConfig("clip.example.com", origin)
	for _, m := range mod {
		m(&cfg)
	}
	clk := clock.NewFake(t0)
	svc, err := auth.New(db.Auth(), clk, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return &env{db: db, raw: raw, clock: clk, cfg: cfg, svc: svc}
}

// device is a software passkey holder: one authenticator with the
// credentials it registered.
type device struct {
	authr virtualwebauthn.Authenticator
	cred  virtualwebauthn.Credential
}

// begin unpacks a ceremony into its ID and options.
func begin(c auth.Ceremony, err error) (string, []byte, error) { return c.ID, c.Options, err }

func newDevice() *device {
	return &device{
		authr: virtualwebauthn.NewAuthenticator(),
		cred:  virtualwebauthn.NewCredential(virtualwebauthn.KeyTypeEC2),
	}
}

// register runs a whole registration with an enrollment token.
func (e *env) register(t *testing.T, d *device, token, label string) (auth.NewSession, error) {
	t.Helper()
	id, opts, err := begin(e.svc.BeginRegistration(context.Background(), token, label))
	if err != nil {
		return auth.NewSession{}, err
	}
	return e.finishRegistration(t, d, id, opts)
}

func (e *env) finishRegistration(t *testing.T, d *device, id string, opts []byte) (auth.NewSession, error) {
	t.Helper()
	ao, err := virtualwebauthn.ParseAttestationOptions(string(opts))
	if err != nil {
		t.Fatal(err)
	}
	resp := virtualwebauthn.CreateAttestationResponse(rp, d.authr, d.cred, *ao)
	sess, err := e.svc.FinishRegistration(context.Background(), id, strings.NewReader(resp), "test-agent", "203.0.113.5")
	if err == nil {
		d.authr.Options.UserHandle = []byte(ao.UserID)
		d.authr.AddCredential(d.cred)
	}
	return sess, err
}

// login runs a whole usernameless login.
func (e *env) login(t *testing.T, d *device) (auth.NewSession, error) {
	t.Helper()
	id, opts, err := begin(e.svc.BeginLogin(context.Background()))
	if err != nil {
		return auth.NewSession{}, err
	}
	return e.finishLogin(t, d, id, opts, rp)
}

func (e *env) finishLogin(t *testing.T, d *device, id string, opts []byte, rp virtualwebauthn.RelyingParty) (auth.NewSession, error) {
	t.Helper()
	ao, err := virtualwebauthn.ParseAssertionOptions(string(opts))
	if err != nil {
		t.Fatal(err)
	}
	resp := virtualwebauthn.CreateAssertionResponse(rp, d.authr, d.cred, *ao)
	return e.svc.FinishLogin(context.Background(), id, strings.NewReader(resp), "test-agent", "203.0.113.5")
}

func (e *env) enroll(t *testing.T) string {
	t.Helper()
	token, _, err := e.svc.CreateEnrollment(context.Background(), "owner", "local")
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func (e *env) audit(t *testing.T) []string {
	t.Helper()
	rows, err := e.raw.Query("SELECT event FROM audit_log ORDER BY rowid")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var events []string
	for rows.Next() {
		var ev string
		rows.Scan(&ev)
		events = append(events, ev)
	}
	return events
}

func TestEnrollThenLogin(t *testing.T) {
	e := newEnv(t)
	token, expires, err := e.svc.CreateEnrollment(context.Background(), "owner", "local")
	if err != nil || !expires.Equal(t0.Add(15*time.Minute)) || len(token) != 43 {
		t.Fatalf("enrollment: %q %v %v", token, expires, err)
	}
	d := newDevice()
	sess, err := e.register(t, d, token, "laptop")
	if err != nil {
		t.Fatal(err)
	}
	if sess.UserID == 0 || !sess.ExpiresAt.Equal(t0.Add(30*24*time.Hour)) || sess.TTL != 30*24*time.Hour {
		t.Fatalf("registration session %+v", sess)
	}
	got, err := e.svc.ValidateSession(context.Background(), sess.Token)
	if err != nil || got.UserID != sess.UserID || got.UserAgent != "test-agent" {
		t.Fatalf("registration session not valid: %+v %v", got, err)
	}

	e.clock.Advance(time.Hour)
	login, err := e.login(t, d)
	if err != nil {
		t.Fatal(err)
	}
	if login.UserID != sess.UserID || login.Token == sess.Token {
		t.Fatalf("login session %+v", login)
	}
	pks, err := e.db.Auth().PasskeysOfUser(context.Background(), sess.UserID)
	if err != nil || len(pks) != 1 || pks[0].Label != "laptop" || !pks[0].LastUsedAt.Equal(t0.Add(time.Hour)) {
		t.Fatalf("passkeys %+v %v", pks, err)
	}
	want := "enroll.created,enroll.used,passkey.added,login.ok"
	if got := strings.Join(e.audit(t), ","); got != want {
		t.Fatalf("audit %s, want %s", got, want)
	}
}

func TestLoginWritesBackSignCount(t *testing.T) {
	e := newEnv(t)
	d := newDevice()
	sess, err := e.register(t, d, e.enroll(t), "key")
	if err != nil {
		t.Fatal(err)
	}
	d.cred.Counter = 7
	if _, err := e.login(t, d); err != nil {
		t.Fatal(err)
	}
	pks, _ := e.db.Auth().PasskeysOfUser(context.Background(), sess.UserID)
	if !strings.Contains(string(pks[0].Credential), `"signCount":7`) {
		t.Fatalf("stored credential %s", pks[0].Credential)
	}
}

func TestCloneWarningFailsAndIsNotStored(t *testing.T) {
	e := newEnv(t)
	d := newDevice()
	sess, _ := e.register(t, d, e.enroll(t), "key")
	d.cred.Counter = 7
	if _, err := e.login(t, d); err != nil {
		t.Fatal(err)
	}
	d.cred.Counter = 3
	if _, err := e.login(t, d); !errors.Is(err, auth.ErrCloneWarning) {
		t.Fatalf("login with lower counter: %v", err)
	}
	pks, _ := e.db.Auth().PasskeysOfUser(context.Background(), sess.UserID)
	if strings.Contains(string(pks[0].Credential), "cloneWarning") || !strings.Contains(string(pks[0].Credential), `"signCount":7`) {
		t.Fatalf("stored credential changed: %s", pks[0].Credential)
	}
	d.cred.Counter = 8
	if _, err := e.login(t, d); err != nil {
		t.Fatalf("passkey locked out after a clone warning: %v", err)
	}
	if got := strings.Join(e.audit(t), ","); !strings.Contains(got, "login.ok,clone.warning,login.ok") {
		t.Fatalf("audit %s", got)
	}
}

func TestEnrollmentTokenWorksOnce(t *testing.T) {
	e := newEnv(t)
	token := e.enroll(t)
	if _, err := e.register(t, newDevice(), token, "one"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.register(t, newDevice(), token, "two"); !errors.Is(err, auth.ErrInvalidToken) {
		t.Fatalf("second use: %v", err)
	}
	if _, err := e.register(t, newDevice(), "bogus", "x"); !errors.Is(err, auth.ErrInvalidToken) {
		t.Fatalf("unknown token: %v", err)
	}
}

func TestTwoCeremoniesFromOneTokenOnlyOneFinishes(t *testing.T) {
	e := newEnv(t)
	token := e.enroll(t)
	id1, opts1, err := begin(e.svc.BeginRegistration(context.Background(), token, "one"))
	if err != nil {
		t.Fatal(err)
	}
	id2, opts2, err := begin(e.svc.BeginRegistration(context.Background(), token, "two"))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, c := range []struct {
		id   string
		opts []byte
	}{{id1, opts1}, {id2, opts2}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = e.finishRegistration(t, newDevice(), c.id, c.opts)
		}()
	}
	wg.Wait()
	ok := 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, auth.ErrInvalidToken):
		default:
			t.Fatalf("unexpected error %v", err)
		}
	}
	if ok != 1 {
		t.Fatalf("%d finishes succeeded, want 1 (%v)", ok, errs)
	}
}

func TestExpiredEnrollmentFails(t *testing.T) {
	e := newEnv(t, func(c *auth.Config) { c.CeremonyTTL = time.Hour })
	token := e.enroll(t)
	e.clock.Advance(15 * time.Minute)
	if _, err := e.register(t, newDevice(), token, "late"); !errors.Is(err, auth.ErrInvalidToken) {
		t.Fatalf("expired token: %v", err)
	}
	// The link expiring between begin and finish also fails, even though
	// the ceremony itself is still valid.
	token = e.enroll(t)
	id, opts, err := begin(e.svc.BeginRegistration(context.Background(), token, "slow"))
	if err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(15 * time.Minute)
	if _, err := e.finishRegistration(t, newDevice(), id, opts); !errors.Is(err, auth.ErrInvalidToken) {
		t.Fatalf("token expired during ceremony: %v", err)
	}
}

func TestFirstUserEnrollmentFailsOnceUserExists(t *testing.T) {
	e := newEnv(t)
	first := e.enroll(t) // created while the database is empty: makes a user
	second := e.enroll(t)
	if _, err := e.register(t, newDevice(), second, "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.register(t, newDevice(), first, "b"); !errors.Is(err, auth.ErrUserExists) {
		t.Fatalf("first-user link after a user exists: %v", err)
	}
	// With a user present, a new admin link adds a passkey to that user.
	third := e.enroll(t)
	d := newDevice()
	s3, err := e.register(t, d, third, "c")
	if err != nil {
		t.Fatal(err)
	}
	if s3.UserID != 1 {
		t.Fatalf("passkey went to user %d", s3.UserID)
	}
}

func TestAddDeviceLinkAddsPasskeyToUser(t *testing.T) {
	e := newEnv(t)
	sess, _ := e.register(t, newDevice(), e.enroll(t), "laptop")
	token, _, err := e.svc.CreateEnrollmentFor(context.Background(), sess.UserID, "203.0.113.5")
	if err != nil {
		t.Fatal(err)
	}
	phone := newDevice()
	s2, err := e.register(t, phone, token, "phone")
	if err != nil || s2.UserID != sess.UserID {
		t.Fatalf("phone registration: %+v %v", s2, err)
	}
	if _, err := e.login(t, phone); err != nil {
		t.Fatalf("phone login: %v", err)
	}
	if _, _, err := e.svc.CreateEnrollmentFor(context.Background(), 99, "x"); !errors.Is(err, auth.ErrNotFound) {
		t.Fatalf("unknown user: %v", err)
	}
}

func TestWrongOriginFails(t *testing.T) {
	e := newEnv(t)
	d := newDevice()
	e.register(t, d, e.enroll(t), "key")
	id, opts, _ := begin(e.svc.BeginLogin(context.Background()))
	evil := virtualwebauthn.RelyingParty{ID: "clip.example.com", Name: "BeClip", Origin: "https://evil.example.com"}
	if _, err := e.finishLogin(t, d, id, opts, evil); !errors.Is(err, auth.ErrVerification) {
		t.Fatalf("wrong origin: %v", err)
	}
	if got := e.audit(t); got[len(got)-1] != "login.fail" {
		t.Fatalf("audit %v", got)
	}
}

func TestCeremonyCannotBeReplayedOrCrossed(t *testing.T) {
	e := newEnv(t)
	d := newDevice()
	e.register(t, d, e.enroll(t), "key")
	id, opts, _ := begin(e.svc.BeginLogin(context.Background()))
	if _, err := e.finishLogin(t, d, id, opts, rp); err != nil {
		t.Fatal(err)
	}
	if _, err := e.finishLogin(t, d, id, opts, rp); !errors.Is(err, auth.ErrNoCeremony) {
		t.Fatalf("replayed finish: %v", err)
	}
	// A login ceremony ID can't finish a registration.
	id, _, _ = begin(e.svc.BeginLogin(context.Background()))
	if _, err := e.svc.FinishRegistration(context.Background(), id, strings.NewReader("{}"), "ua", "ip"); !errors.Is(err, auth.ErrNoCeremony) {
		t.Fatalf("crossed ceremony: %v", err)
	}
	// An expired ceremony fails.
	id, opts, _ = begin(e.svc.BeginLogin(context.Background()))
	e.clock.Advance(5 * time.Minute)
	if _, err := e.finishLogin(t, d, id, opts, rp); !errors.Is(err, auth.ErrNoCeremony) {
		t.Fatalf("expired ceremony: %v", err)
	}
}

func TestCeremonyCap(t *testing.T) {
	e := newEnv(t, func(c *auth.Config) { c.MaxCeremonies = 3 })
	d := newDevice()
	if _, err := e.register(t, d, e.enroll(t), "key"); err != nil {
		t.Fatal(err)
	}
	var ids []string
	var opts [][]byte
	for range 3 {
		id, o, err := begin(e.svc.BeginLogin(context.Background()))
		if err != nil {
			t.Fatal(err)
		}
		ids, opts = append(ids, id), append(opts, o)
	}
	if _, _, err := begin(e.svc.BeginLogin(context.Background())); !errors.Is(err, auth.ErrBusy) {
		t.Fatalf("begin at cap: %v", err)
	}
	if _, err := e.finishLogin(t, d, ids[0], opts[0], rp); err != nil {
		t.Fatalf("finish of an existing ceremony at cap: %v", err)
	}
	if _, _, err := begin(e.svc.BeginLogin(context.Background())); err != nil {
		t.Fatalf("begin after a finish freed a slot: %v", err)
	}
	e.clock.Advance(5 * time.Minute)
	if _, _, err := begin(e.svc.BeginLogin(context.Background())); err != nil {
		t.Fatalf("begin after entries expired: %v", err)
	}
}

func TestLoginFailsWhenPasskeyDeletedDuringCeremony(t *testing.T) {
	e := newEnv(t)
	d := newDevice()
	e.register(t, d, e.enroll(t), "key")
	id, opts, _ := begin(e.svc.BeginLogin(context.Background()))
	if _, err := e.raw.Exec("DELETE FROM passkeys"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.finishLogin(t, d, id, opts, rp); !errors.Is(err, auth.ErrVerification) {
		t.Fatalf("login with deleted passkey: %v", err)
	}
}

func TestSessionsExpireAndLogout(t *testing.T) {
	e := newEnv(t)
	d := newDevice()
	sess, _ := e.register(t, d, e.enroll(t), "key")
	other, _ := e.login(t, d)

	if err := e.svc.Logout(context.Background(), sess.Token, "ip"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.ValidateSession(context.Background(), sess.Token); !errors.Is(err, auth.ErrInvalidSession) {
		t.Fatalf("after logout: %v", err)
	}
	if err := e.svc.Logout(context.Background(), sess.Token, "ip"); !errors.Is(err, auth.ErrInvalidSession) {
		t.Fatalf("second logout: %v", err)
	}
	if _, err := e.svc.ValidateSession(context.Background(), other.Token); err != nil {
		t.Fatalf("other session ended too: %v", err)
	}
	e.clock.Advance(30 * 24 * time.Hour)
	if _, err := e.svc.ValidateSession(context.Background(), other.Token); !errors.Is(err, auth.ErrInvalidSession) {
		t.Fatalf("expired session: %v", err)
	}
}

func TestPrune(t *testing.T) {
	e := newEnv(t)
	d := newDevice()
	e.register(t, d, e.enroll(t), "key")
	e.enroll(t) // unused link
	begin(e.svc.BeginLogin(context.Background()))
	e.clock.Advance(91 * 24 * time.Hour)
	if err := e.svc.Prune(context.Background()); err != nil {
		t.Fatal(err)
	}
	var counts []int
	for _, table := range []string{"sessions", "enrollments", "audit_log", "passkeys"} {
		var n int
		if err := e.raw.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		counts = append(counts, n)
	}
	if want := []int{0, 0, 0, 1}; !equalInts(counts, want) {
		t.Fatalf("rows %v, want %v", counts, want)
	}
}

func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestLabelValidation(t *testing.T) {
	e := newEnv(t)
	token := e.enroll(t)
	for _, label := range []string{"", "   ", strings.Repeat("é", 65)} {
		if _, _, err := begin(e.svc.BeginRegistration(context.Background(), token, label)); !errors.Is(err, auth.ErrInvalidLabel) {
			t.Errorf("label %q: %v", label, err)
		}
	}
	if _, _, err := begin(e.svc.BeginRegistration(context.Background(), token, strings.Repeat("é", 64))); err != nil {
		t.Fatalf("64-rune label: %v", err)
	}
}

func TestLongUserAgentIsCut(t *testing.T) {
	e := newEnv(t)
	d := newDevice()
	e.register(t, d, e.enroll(t), "key")
	id, opts, _ := begin(e.svc.BeginLogin(context.Background()))
	ao, _ := virtualwebauthn.ParseAssertionOptions(string(opts))
	resp := virtualwebauthn.CreateAssertionResponse(rp, d.authr, d.cred, *ao)
	ua := strings.Repeat("a", 255) + "é" + strings.Repeat("b", 100)
	sess, err := e.svc.FinishLogin(context.Background(), id, strings.NewReader(resp), ua, "ip")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := e.svc.ValidateSession(context.Background(), sess.Token)
	if got.UserAgent != strings.Repeat("a", 255) {
		t.Fatalf("user agent %d bytes: %q", len(got.UserAgent), got.UserAgent[250:])
	}
}

func TestSecurityOptionsArePinned(t *testing.T) {
	e := newEnv(t)
	c, err := e.svc.BeginRegistration(context.Background(), e.enroll(t), "laptop")
	if err != nil {
		t.Fatal(err)
	}
	if c.TTL != 5*time.Minute {
		t.Fatalf("ceremony TTL %v", c.TTL)
	}
	for _, want := range []string{`"residentKey":"required"`, `"requireResidentKey":true`, `"userVerification":"required"`, `"attestation":"none"`} {
		if !strings.Contains(string(c.Options), want) {
			t.Errorf("registration options lack %s: %s", want, c.Options)
		}
	}
	if strings.Contains(string(c.Options), "excludeCredentials") {
		t.Error("first registration excludes credentials")
	}
	d := newDevice()
	if _, err := e.finishRegistration(t, d, c.ID, c.Options); err != nil {
		t.Fatal(err)
	}
	c2, err := e.svc.BeginRegistration(context.Background(), e.enroll(t), "phone")
	if err != nil {
		t.Fatal(err)
	}
	if want := `"excludeCredentials":[{"type":"public-key","id":"` + base64.RawURLEncoding.EncodeToString(d.cred.ID) + `"`; !strings.Contains(string(c2.Options), want) {
		t.Errorf("second registration does not exclude the first passkey: %s", c2.Options)
	}
	l, err := e.svc.BeginLogin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(l.Options), `"userVerification":"required"`) || l.TTL != 5*time.Minute {
		t.Errorf("login options %s, TTL %v", l.Options, l.TTL)
	}
}

func TestUserVerificationIsRequired(t *testing.T) {
	e := newEnv(t)
	noUV := newDevice()
	noUV.authr.Options.UserNotVerified = true
	if _, err := e.register(t, noUV, e.enroll(t), "no uv"); !errors.Is(err, auth.ErrVerification) {
		t.Fatalf("registration without user verification: %v", err)
	}
	d := newDevice()
	if _, err := e.register(t, d, e.enroll(t), "uv"); err != nil {
		t.Fatal(err)
	}
	d.authr.Options.UserNotVerified = true
	if _, err := e.login(t, d); !errors.Is(err, auth.ErrVerification) {
		t.Fatalf("login without user verification: %v", err)
	}
}

func TestSamePasskeyTwiceIsRefused(t *testing.T) {
	e := newEnv(t)
	d := newDevice()
	if _, err := e.register(t, d, e.enroll(t), "laptop"); err != nil {
		t.Fatal(err)
	}
	// The software authenticator ignores excludeCredentials, like a buggy
	// or hostile one would.
	if _, err := e.register(t, d, e.enroll(t), "again"); !errors.Is(err, auth.ErrPasskeyExists) {
		t.Fatalf("second registration of the same passkey: %v", err)
	}
}

func TestLoginStorageFailureIsNotAVerificationError(t *testing.T) {
	e := newEnv(t)
	d := newDevice()
	e.register(t, d, e.enroll(t), "key")
	id, opts, _ := begin(e.svc.BeginLogin(context.Background()))
	if _, err := e.raw.Exec("ALTER TABLE passkeys RENAME TO passkeys_gone"); err != nil {
		t.Fatal(err)
	}
	_, err := e.finishLogin(t, d, id, opts, rp)
	if err == nil || errors.Is(err, auth.ErrVerification) || errors.Is(err, auth.ErrNotFound) {
		t.Fatalf("storage failure reported as %v", err)
	}
}

func TestUnknownCeremonyIsNotAudited(t *testing.T) {
	e := newEnv(t)
	before := len(e.audit(t))
	if _, err := e.svc.FinishLogin(context.Background(), "made-up", strings.NewReader("{}"), "ua", "ip"); !errors.Is(err, auth.ErrNoCeremony) {
		t.Fatalf("unknown ceremony: %v", err)
	}
	if after := len(e.audit(t)); after != before {
		t.Fatalf("audit rows %d -> %d", before, after)
	}
}

func TestEnrollmentNameValidation(t *testing.T) {
	e := newEnv(t)
	for _, name := range []string{"", "   ", strings.Repeat("é", 65)} {
		if _, _, err := e.svc.CreateEnrollment(context.Background(), name, "local"); !errors.Is(err, auth.ErrInvalidName) {
			t.Errorf("name %q: %v", name, err)
		}
	}
	if _, _, err := e.svc.CreateEnrollment(context.Background(), strings.Repeat("é", 64), "local"); err != nil {
		t.Fatalf("64-rune name: %v", err)
	}
}

func TestSessionStillValid(t *testing.T) {
	e := newEnv(t)
	sess, _ := e.register(t, newDevice(), e.enroll(t), "key")
	got, err := e.svc.ValidateSession(context.Background(), sess.Token)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := e.svc.SessionStillValid(context.Background(), got.ID); !ok || err != nil {
		t.Fatalf("live session: %v %v", ok, err)
	}
	e.clock.Advance(30 * 24 * time.Hour)
	if ok, err := e.svc.SessionStillValid(context.Background(), got.ID); ok || err != nil {
		t.Fatalf("expired session: %v %v", ok, err)
	}
	if ok, err := e.svc.SessionStillValid(context.Background(), []byte("missing")); ok || err != nil {
		t.Fatalf("missing session: %v %v", ok, err)
	}
	e.db.Close()
	if ok, err := e.svc.SessionStillValid(context.Background(), got.ID); ok || err == nil {
		t.Fatalf("closed database: %v %v", ok, err)
	}
}

func TestListAndDeletePasskeys(t *testing.T) {
	e := newEnv(t)
	laptop, phone := newDevice(), newDevice()
	lsess, _ := e.register(t, laptop, e.enroll(t), "laptop")
	e.clock.Advance(time.Minute)
	psess, _ := e.register(t, phone, e.enroll(t), "phone")
	pks, err := e.svc.ListPasskeys(context.Background())
	if err != nil || len(pks) != 2 || pks[0].Label != "laptop" || pks[1].Label != "phone" {
		t.Fatalf("list %+v %v", pks, err)
	}
	prefix := strings.ToUpper(hex.EncodeToString(pks[1].ID)[:8]) // case doesn't matter
	deleted, left, err := e.svc.DeletePasskey(context.Background(), prefix, "local")
	if err != nil || deleted.Label != "phone" || left != 1 {
		t.Fatalf("delete: %+v %d %v", deleted, left, err)
	}
	if _, err := e.svc.ValidateSession(context.Background(), psess.Token); !errors.Is(err, auth.ErrInvalidSession) {
		t.Fatalf("deleted passkey's session: %v", err)
	}
	if _, err := e.svc.ValidateSession(context.Background(), lsess.Token); err != nil {
		t.Fatalf("other passkey's session ended: %v", err)
	}
	if got := e.audit(t); got[len(got)-1] != "passkey.deleted" {
		t.Fatalf("audit %v", got)
	}
	if _, err := e.login(t, phone); !errors.Is(err, auth.ErrVerification) {
		t.Fatalf("login with deleted passkey: %v", err)
	}
	// Deleting the last passkey is allowed; the user stays, and an admin
	// link can add a new passkey for it.
	if _, left, err := e.svc.DeletePasskey(context.Background(), hex.EncodeToString(pks[0].ID), "local"); err != nil || left != 0 {
		t.Fatalf("delete last: %d %v", left, err)
	}
	s3, err := e.register(t, newDevice(), e.enroll(t), "new laptop")
	if err != nil || s3.UserID != lsess.UserID {
		t.Fatalf("recovery: %+v %v", s3, err)
	}
}

func TestDeletePasskeyPrefixRules(t *testing.T) {
	e := newEnv(t)
	sess, _ := e.register(t, newDevice(), e.enroll(t), "real")
	// Two passkeys whose IDs share the prefix "abcd".
	for _, id := range []string{"abcd01", "abcd02"} {
		if _, err := e.raw.Exec(`INSERT INTO passkeys (id, user_id, credential, label, created_at) VALUES (x'`+id+`', ?, x'7b7d', ?, 0)`, sess.UserID, id); err != nil {
			t.Fatal(err)
		}
	}
	cases := map[string]error{
		"":      auth.ErrBadPrefix,
		"xyz":   auth.ErrBadPrefix,
		"ab cd": auth.ErrBadPrefix,
		"ABCD":  auth.ErrAmbiguous,
		"ffff9": auth.ErrNotFound,
	}
	for prefix, want := range cases {
		if _, _, err := e.svc.DeletePasskey(context.Background(), prefix, "local"); !errors.Is(err, want) {
			t.Errorf("prefix %q: %v, want %v", prefix, err, want)
		}
	}
	pks, _ := e.svc.ListPasskeys(context.Background())
	if len(pks) != 3 {
		t.Fatalf("a refused delete removed something: %d passkeys", len(pks))
	}
	if _, _, err := e.svc.DeletePasskey(context.Background(), "abcd", "local"); err == nil ||
		err.Error() != "auth: the passkey id prefix matches more than one passkey: abcd01, abcd02" {
		t.Fatalf("ambiguity error should list the matches: %v", err)
	}
	// A full ID wins even when it is also a prefix of another ID.
	if _, err := e.raw.Exec(`INSERT INTO passkeys (id, user_id, credential, label, created_at) VALUES (x'abcd', ?, x'7b7d', 'short', 0)`, sess.UserID); err != nil {
		t.Fatal(err)
	}
	if p, _, err := e.svc.DeletePasskey(context.Background(), "abcd", "local"); err != nil || p.Label != "short" {
		t.Fatalf("exact short id: %+v %v", p, err)
	}
	if p, _, err := e.svc.DeletePasskey(context.Background(), "abcd02", "local"); err != nil || p.Label != "abcd02" {
		t.Fatalf("exact id: %+v %v", p, err)
	}
}

func TestRevokeAllSessions(t *testing.T) {
	e := newEnv(t)
	d := newDevice()
	s1, _ := e.register(t, d, e.enroll(t), "key")
	s2, _ := e.login(t, d)
	if _, err := e.raw.Exec(`INSERT INTO sessions (id, user_id, passkey_id, created_at, expires_at, user_agent)
		SELECT x'ee', user_id, id, 0, 1, 'expired' FROM passkeys LIMIT 1`); err != nil {
		t.Fatal(err)
	}
	n, err := e.svc.RevokeAllSessions(context.Background(), "local")
	if err != nil || n != 2 {
		t.Fatalf("revoke: %d %v", n, err)
	}
	for _, tok := range []string{s1.Token, s2.Token} {
		if _, err := e.svc.ValidateSession(context.Background(), tok); !errors.Is(err, auth.ErrInvalidSession) {
			t.Fatalf("session after revoke: %v", err)
		}
	}
	if got := e.audit(t); got[len(got)-1] != "sessions.revoked" {
		t.Fatalf("audit %v", got)
	}
	if _, err := e.login(t, d); err != nil {
		t.Fatalf("login after revoke: %v", err)
	}
}
