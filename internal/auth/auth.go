// Package auth handles passkey registration and login, one-time enrollment
// links, and login sessions. It knows nothing about HTTP: callers pass
// request bodies as readers and carry tokens in whatever way they like.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
)

// Errors returned to callers. ErrVerification wraps the library's reason.
var (
	ErrInvalidToken   = errors.New("auth: invalid, used or expired enrollment link")
	ErrUserExists     = errors.New("auth: a user already exists")
	ErrNoCeremony     = errors.New("auth: unknown or expired ceremony")
	ErrBusy           = errors.New("auth: too many ceremonies in progress")
	ErrVerification   = errors.New("auth: passkey verification failed")
	ErrCloneWarning   = errors.New("auth: passkey signature counter went backwards")
	ErrInvalidSession = errors.New("auth: invalid or expired session")
	ErrInvalidLabel   = errors.New("auth: passkey label must be 1 to 64 characters")
	ErrInvalidName    = errors.New("auth: user name must be 1 to 64 characters")
	ErrPasskeyExists  = errors.New("auth: this passkey is already registered")
	ErrBadPrefix      = errors.New("auth: a passkey id prefix is one or more hex digits")
	ErrAmbiguous      = errors.New("auth: the passkey id prefix matches more than one passkey")
	ErrNotFound       = errors.New("auth: not found")
)

// Audit event names.
const (
	EventLoginOK         = "login.ok"
	EventLoginFail       = "login.fail"
	EventPasskeyAdded    = "passkey.added"
	EventEnrollCreated   = "enroll.created"
	EventEnrollUsed      = "enroll.used"
	EventLogout          = "logout"
	EventCloneWarning    = "clone.warning"
	EventPasskeyDeleted  = "passkey.deleted"
	EventSessionsRevoked = "sessions.revoked"
)

// User is a stored user.
type User struct {
	ID     int64
	Name   string
	Handle []byte // the WebAuthn user handle
}

// Passkey is a stored credential. Credential holds the library's
// credential record as JSON.
type Passkey struct {
	ID         []byte
	UserID     int64
	Credential []byte
	Label      string
	CreatedAt  time.Time
	LastUsedAt time.Time // zero: never
}

// Session is a stored login session. ID is the SHA-256 of the token.
type Session struct {
	ID        []byte
	UserID    int64
	PasskeyID []byte
	CreatedAt time.Time
	ExpiresAt time.Time
	UserAgent string
}

// Enrollment is a stored one-time link. ID is the SHA-256 of the token.
// UserID is 0 for the first enrollment, which creates the user named
// UserName with the WebAuthn handle Handle.
type Enrollment struct {
	ID        []byte
	UserID    int64
	UserName  string
	Handle    []byte
	CreatedAt time.Time
	ExpiresAt time.Time
	UsedAt    time.Time // zero: unused
}

// Repo is the storage auth needs outside a transaction. Lookups that find
// nothing return ErrNotFound.
type Repo interface {
	WithTx(ctx context.Context, fn func(TxRepo) error) error
	FirstUser(ctx context.Context) (User, error)
	User(ctx context.Context, id int64) (User, error)
	Enrollment(ctx context.Context, id []byte) (Enrollment, error)
	UserByHandle(ctx context.Context, handle []byte) (User, error)
	PasskeysOfUser(ctx context.Context, userID int64) ([]Passkey, error)
	// Session returns the session with this ID if it expires after now.
	Session(ctx context.Context, id []byte, now time.Time) (Session, error)
}

// TxRepo is the storage auth needs inside one write transaction.
// Lookups that find nothing return ErrNotFound.
type TxRepo interface {
	FirstUser() (User, error)
	User(id int64) (User, error)
	CreateUser(name string, handle []byte, now time.Time) (int64, error)
	Enrollment(id []byte) (Enrollment, error)
	InsertEnrollment(e Enrollment) error
	// UseEnrollment marks an unused, unexpired enrollment used and
	// reports whether it did.
	UseEnrollment(id []byte, now time.Time) (bool, error)
	PasskeyExists(id []byte) (bool, error)
	InsertPasskey(p Passkey) error
	// RecordPasskeyUse stores the updated credential and the time of use;
	// it reports false when the passkey no longer exists.
	RecordPasskeyUse(id, credential []byte, now time.Time) (bool, error)
	InsertSession(s Session) error
	DeleteSession(id []byte) error
	AllPasskeys() ([]Passkey, error)
	// DeletePasskey removes a passkey; its sessions go with it.
	DeletePasskey(id []byte) error
	// DeleteAllSessions removes every session and returns how many had
	// not expired at now.
	DeleteAllSessions(now time.Time) (int64, error)
	Audit(ts time.Time, userID int64, event, ip string) error
	DeleteExpiredSessions(now time.Time) error
	DeleteExpiredEnrollments(now time.Time) error
	DeleteAuditBefore(t time.Time) error
}

// Clock tells the time.
type Clock interface {
	Now() time.Time
}

// Config holds the relying party identity and lifetimes.
type Config struct {
	RPID          string
	Origin        string
	SessionTTL    time.Duration
	EnrollTTL     time.Duration
	CeremonyTTL   time.Duration
	MaxCeremonies int
	AuditRetain   time.Duration
}

// DefaultConfig returns the lifetimes of the design for the given origin.
func DefaultConfig(rpID, origin string) Config {
	return Config{
		RPID: rpID, Origin: origin,
		SessionTTL:    30 * 24 * time.Hour,
		EnrollTTL:     15 * time.Minute,
		CeremonyTTL:   5 * time.Minute,
		MaxCeremonies: 10000,
		AuditRetain:   90 * 24 * time.Hour,
	}
}

// Service runs the ceremonies and manages sessions.
type Service struct {
	repo       Repo
	clock      Clock
	cfg        Config
	wa         *webauthn.WebAuthn
	ceremonies *ceremonies
}

// New returns a service.
func New(repo Repo, clock Clock, cfg Config) (*Service, error) {
	wa, err := webauthn.New(&webauthn.Config{
		RPID:          cfg.RPID,
		RPDisplayName: "BeClip",
		RPOrigins:     []string{cfg.Origin},
	})
	if err != nil {
		return nil, err
	}
	return &Service{
		repo: repo, clock: clock, cfg: cfg, wa: wa,
		ceremonies: newCeremonies(cfg.MaxCeremonies),
	}, nil
}

// newToken returns 32 random bytes, base64url encoded without padding.
func newToken() string {
	b := make([]byte, 32)
	rand.Read(b) // crypto/rand.Read never fails
	return base64.RawURLEncoding.EncodeToString(b)
}

// hashToken returns the SHA-256 of a token, the form stored in the database.
func hashToken(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}

// CreateEnrollment makes a one-time link token for the admin command. On
// an empty database the link creates the user name; otherwise it adds a
// passkey to the existing user.
func (s *Service) CreateEnrollment(ctx context.Context, name, ip string) (string, time.Time, error) {
	name = strings.TrimSpace(name)
	if !validName(name) {
		return "", time.Time{}, ErrInvalidName
	}
	return s.createEnrollment(ctx, 0, name, ip)
}

// validName accepts 1 to 64 characters, the rule for labels and names.
func validName(s string) bool {
	n := utf8.RuneCountInString(s)
	return n >= 1 && n <= 64
}

// CreateEnrollmentFor makes a one-time link token that adds a passkey to
// userID (the "Add device" button of a logged-in device).
func (s *Service) CreateEnrollmentFor(ctx context.Context, userID int64, ip string) (string, time.Time, error) {
	if userID == 0 {
		return "", time.Time{}, ErrNotFound
	}
	return s.createEnrollment(ctx, userID, "", ip)
}

func (s *Service) createEnrollment(ctx context.Context, userID int64, name, ip string) (string, time.Time, error) {
	now := s.clock.Now()
	token := newToken()
	e := Enrollment{ID: hashToken(token), CreatedAt: now, ExpiresAt: now.Add(s.cfg.EnrollTTL)}
	err := s.repo.WithTx(ctx, func(tx TxRepo) error {
		if userID != 0 {
			if _, err := tx.User(userID); err != nil {
				return err
			}
			e.UserID = userID
		} else {
			u, err := tx.FirstUser()
			switch {
			case err == nil:
				e.UserID = u.ID
			case errors.Is(err, ErrNotFound):
				e.UserName = name
				e.Handle = make([]byte, 32)
				rand.Read(e.Handle)
			default:
				return err
			}
		}
		if err := tx.InsertEnrollment(e); err != nil {
			return err
		}
		return tx.Audit(now, e.UserID, EventEnrollCreated, ip)
	})
	if err != nil {
		return "", time.Time{}, err
	}
	return token, e.ExpiresAt, nil
}

// waUser adapts a user and its passkeys to the library's User interface.
type waUser struct {
	handle []byte
	name   string
	creds  []webauthn.Credential
}

func (u waUser) WebAuthnID() []byte                         { return u.handle }
func (u waUser) WebAuthnName() string                       { return u.name }
func (u waUser) WebAuthnDisplayName() string                { return u.name }
func (u waUser) WebAuthnCredentials() []webauthn.Credential { return u.creds }

func decodeCreds(pks []Passkey) ([]webauthn.Credential, error) {
	out := make([]webauthn.Credential, 0, len(pks))
	for _, p := range pks {
		var c webauthn.Credential
		if err := json.Unmarshal(p.Credential, &c); err != nil {
			return nil, fmt.Errorf("auth: stored credential %x: %w", p.ID, err)
		}
		out = append(out, c)
	}
	return out, nil
}

// Ceremony is a started registration or login: the caller keeps ID for
// the finish step, gives Options to the browser, and may keep ID for at
// most TTL.
type Ceremony struct {
	ID      string
	Options []byte
	TTL     time.Duration
}

// BeginRegistration starts adding a passkey with an enrollment token. The
// options are for navigator.credentials.create.
func (s *Service) BeginRegistration(ctx context.Context, token, label string) (Ceremony, error) {
	label = strings.TrimSpace(label)
	if !validName(label) {
		return Ceremony{}, ErrInvalidLabel
	}
	now := s.clock.Now()
	e, err := s.repo.Enrollment(ctx, hashToken(token))
	if errors.Is(err, ErrNotFound) || (err == nil && (!e.UsedAt.IsZero() || !e.ExpiresAt.After(now))) {
		return Ceremony{}, ErrInvalidToken
	}
	if err != nil {
		return Ceremony{}, err
	}
	user, err := s.registrant(ctx, e)
	if err != nil {
		return Ceremony{}, err
	}
	exclusions := make([]protocol.CredentialDescriptor, 0, len(user.creds))
	for _, c := range user.creds {
		exclusions = append(exclusions, c.Descriptor())
	}
	creation, data, err := s.wa.BeginRegistration(user,
		webauthn.WithAuthenticatorSelection(protocol.AuthenticatorSelection{
			ResidentKey:        protocol.ResidentKeyRequirementRequired,
			RequireResidentKey: protocol.ResidentKeyRequired(),
			UserVerification:   protocol.VerificationRequired,
		}),
		webauthn.WithConveyancePreference(protocol.PreferNoAttestation),
		webauthn.WithExclusions(exclusions),
	)
	if err != nil {
		return Ceremony{}, err
	}
	return s.startCeremony(creation, ceremony{
		kind: kindRegister, data: *data, enrollID: e.ID, label: label, user: user,
	}, now)
}

// registrant returns the WebAuthn user an enrollment registers for: the
// existing user with its passkeys, or the user the first enrollment will
// create.
func (s *Service) registrant(ctx context.Context, e Enrollment) (waUser, error) {
	if e.UserID == 0 {
		if _, err := s.repo.FirstUser(ctx); err == nil {
			return waUser{}, ErrUserExists
		} else if !errors.Is(err, ErrNotFound) {
			return waUser{}, err
		}
		return waUser{handle: e.Handle, name: e.UserName}, nil
	}
	u, err := s.repo.User(ctx, e.UserID)
	if err != nil {
		return waUser{}, err
	}
	pks, err := s.repo.PasskeysOfUser(ctx, u.ID)
	if err != nil {
		return waUser{}, err
	}
	creds, err := decodeCreds(pks)
	if err != nil {
		return waUser{}, err
	}
	return waUser{handle: u.Handle, name: u.Name, creds: creds}, nil
}

func (s *Service) startCeremony(options any, c ceremony, now time.Time) (Ceremony, error) {
	opts, err := json.Marshal(options)
	if err != nil {
		return Ceremony{}, err
	}
	c.expires = now.Add(s.cfg.CeremonyTTL)
	id, err := s.ceremonies.put(c, now)
	if err != nil {
		return Ceremony{}, err
	}
	return Ceremony{ID: id, Options: opts, TTL: s.cfg.CeremonyTTL}, nil
}

// NewSession is a created session: the token goes to the client, which
// may keep it for TTL (until ExpiresAt).
type NewSession struct {
	Token     string
	ExpiresAt time.Time
	TTL       time.Duration
	UserID    int64
}

// FinishRegistration verifies the authenticator's response, stores the
// passkey, uses up the enrollment, and logs the device in.
func (s *Service) FinishRegistration(ctx context.Context, ceremonyID string, body io.Reader, userAgent, ip string) (NewSession, error) {
	now := s.clock.Now()
	c, err := s.ceremonies.take(ceremonyID, kindRegister, now)
	if err != nil {
		return NewSession{}, err
	}
	parsed, err := protocol.ParseCredentialCreationResponseBody(body)
	if err != nil {
		return NewSession{}, fmt.Errorf("%w: %w", ErrVerification, err)
	}
	cred, err := s.wa.CreateCredential(c.user, c.data, parsed)
	if err != nil {
		return NewSession{}, fmt.Errorf("%w: %w", ErrVerification, err)
	}
	credJSON, err := json.Marshal(cred)
	if err != nil {
		return NewSession{}, err
	}
	var sess NewSession
	err = s.repo.WithTx(ctx, func(tx TxRepo) error {
		e, err := tx.Enrollment(c.enrollID)
		if err != nil {
			return err
		}
		ok, err := tx.UseEnrollment(c.enrollID, now)
		if err != nil {
			return err
		}
		if !ok {
			return ErrInvalidToken
		}
		userID := e.UserID
		if userID == 0 {
			if _, err := tx.FirstUser(); err == nil {
				return ErrUserExists
			} else if !errors.Is(err, ErrNotFound) {
				return err
			}
			if userID, err = tx.CreateUser(e.UserName, e.Handle, now); err != nil {
				return err
			}
		}
		if exists, err := tx.PasskeyExists(cred.ID); err != nil {
			return err
		} else if exists {
			return ErrPasskeyExists
		}
		if err := tx.InsertPasskey(Passkey{
			ID: cred.ID, UserID: userID, Credential: credJSON, Label: c.label, CreatedAt: now,
		}); err != nil {
			return err
		}
		if sess, err = s.insertSession(tx, userID, cred.ID, userAgent, now); err != nil {
			return err
		}
		if err := tx.Audit(now, userID, EventEnrollUsed, ip); err != nil {
			return err
		}
		return tx.Audit(now, userID, EventPasskeyAdded, ip)
	})
	if err != nil {
		return NewSession{}, err
	}
	return sess, nil
}

// BeginLogin starts a usernameless passkey login. The options are for
// navigator.credentials.get.
func (s *Service) BeginLogin(ctx context.Context) (Ceremony, error) {
	now := s.clock.Now()
	assertion, data, err := s.wa.BeginDiscoverableLogin(webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		return Ceremony{}, err
	}
	return s.startCeremony(assertion, ceremony{kind: kindLogin, data: *data}, now)
}

// FinishLogin verifies the assertion and creates a session. Failures are
// written to the audit log.
func (s *Service) FinishLogin(ctx context.Context, ceremonyID string, body io.Reader, userAgent, ip string) (NewSession, error) {
	now := s.clock.Now()
	sess, userID, err := s.finishLogin(ctx, ceremonyID, body, userAgent, ip, now)
	// An unknown ceremony costs no verification work, so it isn't audited;
	// a clone warning has its own audit event.
	if err != nil && !errors.Is(err, ErrCloneWarning) && !errors.Is(err, ErrNoCeremony) {
		_ = s.repo.WithTx(ctx, func(tx TxRepo) error { return tx.Audit(now, userID, EventLoginFail, ip) })
	}
	return sess, err
}

func (s *Service) finishLogin(ctx context.Context, ceremonyID string, body io.Reader, userAgent, ip string, now time.Time) (NewSession, int64, error) {
	c, err := s.ceremonies.take(ceremonyID, kindLogin, now)
	if err != nil {
		return NewSession{}, 0, err
	}
	parsed, err := protocol.ParseCredentialRequestResponseBody(body)
	if err != nil {
		return NewSession{}, 0, fmt.Errorf("%w: %w", ErrVerification, err)
	}
	var userID int64
	var lookupErr error // a storage failure inside the handler
	handler := func(rawID, handle []byte) (webauthn.User, error) {
		u, err := s.repo.UserByHandle(ctx, handle)
		if err != nil {
			if !errors.Is(err, ErrNotFound) {
				lookupErr = err
			}
			return nil, err
		}
		userID = u.ID
		pks, err := s.repo.PasskeysOfUser(ctx, u.ID)
		if err == nil {
			var creds []webauthn.Credential
			if creds, err = decodeCreds(pks); err == nil {
				return waUser{handle: u.Handle, name: u.Name, creds: creds}, nil
			}
		}
		lookupErr = err
		return nil, err
	}
	_, cred, err := s.wa.ValidatePasskeyLogin(handler, c.data, parsed)
	if lookupErr != nil {
		return NewSession{}, userID, lookupErr
	}
	if err != nil {
		return NewSession{}, userID, fmt.Errorf("%w: %w", ErrVerification, err)
	}
	if cred.Authenticator.CloneWarning {
		_ = s.repo.WithTx(ctx, func(tx TxRepo) error { return tx.Audit(now, userID, EventCloneWarning, ip) })
		return NewSession{}, userID, ErrCloneWarning
	}
	credJSON, err := json.Marshal(cred)
	if err != nil {
		return NewSession{}, userID, err
	}
	var sess NewSession
	err = s.repo.WithTx(ctx, func(tx TxRepo) error {
		ok, err := tx.RecordPasskeyUse(cred.ID, credJSON, now)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: passkey was deleted", ErrVerification)
		}
		if sess, err = s.insertSession(tx, userID, cred.ID, userAgent, now); err != nil {
			return err
		}
		return tx.Audit(now, userID, EventLoginOK, ip)
	})
	return sess, userID, err
}

const maxUserAgent = 256

func (s *Service) insertSession(tx TxRepo, userID int64, passkeyID []byte, userAgent string, now time.Time) (NewSession, error) {
	if len(userAgent) > maxUserAgent {
		userAgent = strings.ToValidUTF8(userAgent[:maxUserAgent], "")
	}
	token := newToken()
	expires := now.Add(s.cfg.SessionTTL)
	err := tx.InsertSession(Session{
		ID: hashToken(token), UserID: userID, PasskeyID: passkeyID,
		CreatedAt: now, ExpiresAt: expires, UserAgent: userAgent,
	})
	if err != nil {
		return NewSession{}, err
	}
	return NewSession{Token: token, ExpiresAt: expires, TTL: s.cfg.SessionTTL, UserID: userID}, nil
}

// ValidateSession returns the live session of a token.
func (s *Service) ValidateSession(ctx context.Context, token string) (Session, error) {
	sess, err := s.repo.Session(ctx, hashToken(token), s.clock.Now())
	if errors.Is(err, ErrNotFound) {
		return Session{}, ErrInvalidSession
	}
	return sess, err
}

// SessionStillValid reports whether the session with this ID exists and
// has not expired. Long-lived streams call it periodically.
func (s *Service) SessionStillValid(ctx context.Context, id []byte) (bool, error) {
	_, err := s.repo.Session(ctx, id, s.clock.Now())
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// Logout deletes the session of a token.
func (s *Service) Logout(ctx context.Context, token, ip string) error {
	sess, err := s.ValidateSession(ctx, token)
	if err != nil {
		return err
	}
	now := s.clock.Now()
	return s.repo.WithTx(ctx, func(tx TxRepo) error {
		if err := tx.DeleteSession(sess.ID); err != nil {
			return err
		}
		return tx.Audit(now, sess.UserID, EventLogout, ip)
	})
}

// Prune deletes expired sessions, expired enrollments, old audit rows and
// expired ceremonies.
func (s *Service) Prune(ctx context.Context) error {
	now := s.clock.Now()
	s.ceremonies.prune(now)
	return s.repo.WithTx(ctx, func(tx TxRepo) error {
		if err := tx.DeleteExpiredSessions(now); err != nil {
			return err
		}
		if err := tx.DeleteExpiredEnrollments(now); err != nil {
			return err
		}
		return tx.DeleteAuditBefore(now.Add(-s.cfg.AuditRetain))
	})
}

// ListPasskeys returns every stored passkey, oldest first.
func (s *Service) ListPasskeys(ctx context.Context) ([]Passkey, error) {
	var out []Passkey
	err := s.repo.WithTx(ctx, func(tx TxRepo) (err error) {
		out, err = tx.AllPasskeys()
		return err
	})
	return out, err
}

// DeletePasskey deletes the passkey whose hex ID is prefix, or else the
// one passkey whose ID starts with prefix, together with its sessions. It
// returns the passkey and how many are left. A prefix that matches no
// passkey or several deletes nothing; the error then names the matches.
func (s *Service) DeletePasskey(ctx context.Context, prefix, ip string) (deleted Passkey, left int, err error) {
	prefix = strings.ToLower(prefix)
	if prefix == "" || strings.Trim(prefix, "0123456789abcdef") != "" {
		return Passkey{}, 0, ErrBadPrefix
	}
	now := s.clock.Now()
	err = s.repo.WithTx(ctx, func(tx TxRepo) error {
		all, err := tx.AllPasskeys()
		if err != nil {
			return err
		}
		var matches []Passkey
		for _, p := range all {
			h := hex.EncodeToString(p.ID)
			if h == prefix {
				matches = []Passkey{p}
				break
			}
			if strings.HasPrefix(h, prefix) {
				matches = append(matches, p)
			}
		}
		switch len(matches) {
		case 0:
			return fmt.Errorf("%w: no passkey id starts with %s", ErrNotFound, prefix)
		case 1:
		default:
			ids := make([]string, len(matches))
			for i, p := range matches {
				ids[i] = hex.EncodeToString(p.ID)
			}
			return fmt.Errorf("%w: %s", ErrAmbiguous, strings.Join(ids, ", "))
		}
		deleted, left = matches[0], len(all)-1
		if err := tx.DeletePasskey(deleted.ID); err != nil {
			return err
		}
		return tx.Audit(now, deleted.UserID, EventPasskeyDeleted, ip)
	})
	if err != nil {
		return Passkey{}, 0, err
	}
	return deleted, left, nil
}

// RevokeAllSessions ends every session, so every device must sign in
// again, and returns how many were still valid.
func (s *Service) RevokeAllSessions(ctx context.Context, ip string) (int, error) {
	now := s.clock.Now()
	var n int64
	err := s.repo.WithTx(ctx, func(tx TxRepo) (err error) {
		if n, err = tx.DeleteAllSessions(now); err != nil {
			return err
		}
		return tx.Audit(now, 0, EventSessionsRevoked, ip)
	})
	return int(n), err
}
