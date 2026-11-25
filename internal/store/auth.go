package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/cderici/beclip/internal/auth"
)

// AuthRepo implements auth.Repo.
type AuthRepo struct{ db *DB }

// Auth returns the auth repository.
func (d *DB) Auth() AuthRepo { return AuthRepo{d} }

func (r AuthRepo) WithTx(ctx context.Context, fn func(auth.TxRepo) error) error {
	tx, err := r.db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(authTx{ctx, tx}); err != nil {
		return err
	}
	return tx.Commit()
}

func notFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return auth.ErrNotFound
	}
	return err
}

func scanUser(s scanner) (auth.User, error) {
	var u auth.User
	err := s.Scan(&u.ID, &u.Name, &u.Handle)
	return u, notFound(err)
}

func userByHandle(ctx context.Context, q querier, handle []byte) (auth.User, error) {
	return scanUser(q.QueryRowContext(ctx, userCols+" WHERE webauthn_handle = ?", handle))
}

func passkeysOfUser(ctx context.Context, q querier, userID int64) ([]auth.Passkey, error) {
	rows, err := q.QueryContext(ctx,
		"SELECT id, user_id, credential, label, created_at, last_used_at FROM passkeys WHERE user_id = ? ORDER BY created_at, id", userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []auth.Passkey
	for rows.Next() {
		var p auth.Passkey
		var created int64
		var used sql.NullInt64
		if err := rows.Scan(&p.ID, &p.UserID, &p.Credential, &p.Label, &created, &used); err != nil {
			return nil, err
		}
		p.CreatedAt, p.LastUsedAt = fromMS(created), fromNullMS(used)
		out = append(out, p)
	}
	return out, rows.Err()
}

const userCols = "SELECT id, name, webauthn_handle FROM users"

func firstUser(ctx context.Context, q querier) (auth.User, error) {
	return scanUser(q.QueryRowContext(ctx, userCols+" ORDER BY id LIMIT 1"))
}

func userByID(ctx context.Context, q querier, id int64) (auth.User, error) {
	return scanUser(q.QueryRowContext(ctx, userCols+" WHERE id = ?", id))
}

func enrollment(ctx context.Context, q querier, id []byte) (auth.Enrollment, error) {
	var e auth.Enrollment
	var userID sql.NullInt64
	var name sql.NullString
	var created, expires int64
	var used sql.NullInt64
	err := q.QueryRowContext(ctx,
		"SELECT id, user_id, user_name, webauthn_handle, created_at, expires_at, used_at FROM enrollments WHERE id = ?", id).
		Scan(&e.ID, &userID, &name, &e.Handle, &created, &expires, &used)
	e.UserID, e.UserName = userID.Int64, name.String
	e.CreatedAt, e.ExpiresAt, e.UsedAt = fromMS(created), fromMS(expires), fromNullMS(used)
	return e, notFound(err)
}

func (r AuthRepo) FirstUser(ctx context.Context) (auth.User, error) { return firstUser(ctx, r.db.sql) }

func (r AuthRepo) User(ctx context.Context, id int64) (auth.User, error) {
	return userByID(ctx, r.db.sql, id)
}

func (r AuthRepo) Enrollment(ctx context.Context, id []byte) (auth.Enrollment, error) {
	return enrollment(ctx, r.db.sql, id)
}

func (r AuthRepo) UserByHandle(ctx context.Context, handle []byte) (auth.User, error) {
	return userByHandle(ctx, r.db.sql, handle)
}

func (r AuthRepo) PasskeysOfUser(ctx context.Context, userID int64) ([]auth.Passkey, error) {
	return passkeysOfUser(ctx, r.db.sql, userID)
}

func (r AuthRepo) Session(ctx context.Context, id []byte, now time.Time) (auth.Session, error) {
	var s auth.Session
	var created, expires int64
	err := r.db.sql.QueryRowContext(ctx,
		"SELECT id, user_id, passkey_id, created_at, expires_at, user_agent FROM sessions WHERE id = ? AND expires_at > ?",
		id, ms(now)).Scan(&s.ID, &s.UserID, &s.PasskeyID, &created, &expires, &s.UserAgent)
	s.CreatedAt, s.ExpiresAt = fromMS(created), fromMS(expires)
	return s, notFound(err)
}

type authTx struct {
	ctx context.Context
	tx  *sql.Tx
}

func (t authTx) FirstUser() (auth.User, error) { return firstUser(t.ctx, t.tx) }

func (t authTx) User(id int64) (auth.User, error) { return userByID(t.ctx, t.tx, id) }

func (t authTx) CreateUser(name string, handle []byte, now time.Time) (int64, error) {
	res, err := t.tx.ExecContext(t.ctx,
		"INSERT INTO users (name, created_at, webauthn_handle) VALUES (?, ?, ?)", name, ms(now), handle)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (t authTx) Enrollment(id []byte) (auth.Enrollment, error) { return enrollment(t.ctx, t.tx, id) }

func nullID(id int64) sql.NullInt64 {
	return sql.NullInt64{Int64: id, Valid: id != 0}
}

func (t authTx) InsertEnrollment(e auth.Enrollment) error {
	var name sql.NullString
	if e.UserID == 0 {
		name = sql.NullString{String: e.UserName, Valid: true}
	}
	_, err := t.tx.ExecContext(t.ctx,
		"INSERT INTO enrollments (id, user_id, user_name, webauthn_handle, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?)",
		e.ID, nullID(e.UserID), name, e.Handle, ms(e.CreatedAt), ms(e.ExpiresAt))
	return err
}

func (t authTx) UseEnrollment(id []byte, now time.Time) (bool, error) {
	res, err := t.tx.ExecContext(t.ctx,
		"UPDATE enrollments SET used_at = ?1 WHERE id = ?2 AND used_at IS NULL AND expires_at > ?1", ms(now), id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (t authTx) PasskeyExists(id []byte) (bool, error) {
	var n int
	err := t.tx.QueryRowContext(t.ctx, "SELECT COUNT(*) FROM passkeys WHERE id = ?", id).Scan(&n)
	return n > 0, err
}

func (t authTx) InsertPasskey(p auth.Passkey) error {
	_, err := t.tx.ExecContext(t.ctx,
		"INSERT INTO passkeys (id, user_id, credential, label, created_at) VALUES (?, ?, ?, ?, ?)",
		p.ID, p.UserID, p.Credential, p.Label, ms(p.CreatedAt))
	return err
}

func (t authTx) RecordPasskeyUse(id, credential []byte, now time.Time) (bool, error) {
	res, err := t.tx.ExecContext(t.ctx,
		"UPDATE passkeys SET credential = ?, last_used_at = ? WHERE id = ?", credential, ms(now), id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (t authTx) InsertSession(s auth.Session) error {
	_, err := t.tx.ExecContext(t.ctx,
		"INSERT INTO sessions (id, user_id, passkey_id, created_at, expires_at, user_agent) VALUES (?, ?, ?, ?, ?, ?)",
		s.ID, s.UserID, s.PasskeyID, ms(s.CreatedAt), ms(s.ExpiresAt), s.UserAgent)
	return err
}

func (t authTx) DeleteSession(id []byte) error {
	_, err := t.tx.ExecContext(t.ctx, "DELETE FROM sessions WHERE id = ?", id)
	return err
}

func (t authTx) Audit(ts time.Time, userID int64, event, ip string) error {
	_, err := t.tx.ExecContext(t.ctx,
		"INSERT INTO audit_log (ts, user_id, event, ip) VALUES (?, ?, ?, ?)", ms(ts), nullID(userID), event, ip)
	return err
}

func (t authTx) DeleteExpiredSessions(now time.Time) error {
	_, err := t.tx.ExecContext(t.ctx, "DELETE FROM sessions WHERE expires_at <= ?", ms(now))
	return err
}

func (t authTx) DeleteExpiredEnrollments(now time.Time) error {
	_, err := t.tx.ExecContext(t.ctx, "DELETE FROM enrollments WHERE expires_at <= ?", ms(now))
	return err
}

func (t authTx) DeleteAuditBefore(before time.Time) error {
	_, err := t.tx.ExecContext(t.ctx, "DELETE FROM audit_log WHERE ts < ?", ms(before))
	return err
}

func (t authTx) AllPasskeys() ([]auth.Passkey, error) {
	rows, err := t.tx.QueryContext(t.ctx,
		"SELECT id, user_id, credential, label, created_at, last_used_at FROM passkeys ORDER BY created_at, id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []auth.Passkey
	for rows.Next() {
		var p auth.Passkey
		var created int64
		var used sql.NullInt64
		if err := rows.Scan(&p.ID, &p.UserID, &p.Credential, &p.Label, &created, &used); err != nil {
			return nil, err
		}
		p.CreatedAt, p.LastUsedAt = fromMS(created), fromNullMS(used)
		out = append(out, p)
	}
	return out, rows.Err()
}

func (t authTx) DeletePasskey(id []byte) error {
	res, err := t.tx.ExecContext(t.ctx, "DELETE FROM passkeys WHERE id = ?", id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return auth.ErrNotFound
	}
	return nil
}

func (t authTx) DeleteAllSessions(now time.Time) (int64, error) {
	var live int64
	if err := t.tx.QueryRowContext(t.ctx, "SELECT COUNT(*) FROM sessions WHERE expires_at > ?", ms(now)).Scan(&live); err != nil {
		return 0, err
	}
	_, err := t.tx.ExecContext(t.ctx, "DELETE FROM sessions")
	return live, err
}
