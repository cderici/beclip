package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/cderici/beclip/internal/items"
)

// ItemRepo implements items.Repo.
type ItemRepo struct{ db *DB }

// Items returns the item repository.
func (d *DB) Items() ItemRepo { return ItemRepo{d} }

// itemCols are the columns of a Record. The bytes of images and files live
// in item_files, which only FileContent reads: SQLite stores a large blob
// as a chain of pages, and reading any column stored after it would walk
// the whole chain.
const itemCols = "id, user_id, kind, mime, size, content_mac, content, source, created_at, pinned, sensitive, expires_at, name, note"

// live is the condition for items that have not expired at the time bound
// to the named parameter :now.
const live = "(expires_at IS NULL OR expires_at > :now)"

type scanner interface{ Scan(dest ...any) error }

func scanItem(s scanner) (items.Record, error) {
	var r items.Record
	var created int64
	var expires sql.NullInt64
	err := s.Scan(&r.ID, &r.UserID, &r.Kind, &r.MIME, &r.Size, &r.MAC, &r.Sealed,
		&r.Source, &created, &r.Pinned, &r.Sensitive, &expires, &r.Name, &r.Note)
	r.CreatedAt, r.ExpiresAt = fromMS(created), fromNullMS(expires)
	return r, err
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func getItem(ctx context.Context, q querier, userID int64, id string, now time.Time) (items.Record, error) {
	r, err := scanItem(q.QueryRowContext(ctx,
		"SELECT "+itemCols+" FROM items WHERE user_id = :user AND id = :id AND "+live,
		sql.Named("user", userID), sql.Named("id", id), sql.Named("now", ms(now))))
	if errors.Is(err, sql.ErrNoRows) {
		return items.Record{}, items.ErrNotFound
	}
	return r, err
}

func (r ItemRepo) WithTx(ctx context.Context, fn func(items.TxRepo) error) error {
	tx, err := r.db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(itemTx{ctx, tx}); err != nil {
		return err
	}
	return tx.Commit()
}

// listOrder selects the items after a cursor in list order: pinned first,
// then newest first. The row-value comparison lets SQLite walk the index
// items_user_pinned_id from the cursor.
const listOrder = "user_id = :user AND (pinned, id) < (:pinned, :id) AND " + live +
	" ORDER BY pinned DESC, id DESC"

// cursorArgs returns the bound of a cursor; nil is a bound above every row
// (pinned is 0 or 1).
func cursorArgs(after *items.Cursor) []any {
	if after == nil {
		return []any{sql.Named("pinned", 2), sql.Named("id", "")}
	}
	return []any{sql.Named("pinned", after.Pinned), sql.Named("id", after.ID)}
}

func (r ItemRepo) List(ctx context.Context, userID int64, after *items.Cursor, limit int, now time.Time) ([]items.Record, error) {
	args := append(cursorArgs(after), sql.Named("user", userID), sql.Named("now", ms(now)), sql.Named("limit", limit))
	rows, err := r.db.sql.QueryContext(ctx,
		"SELECT "+itemCols+" FROM items WHERE "+listOrder+" LIMIT :limit", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []items.Record
	for rows.Next() {
		rec, err := scanItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func (r ItemRepo) Scan(ctx context.Context, userID int64, after *items.Cursor, now time.Time, fn func(items.Record) (bool, error)) error {
	args := append(cursorArgs(after), sql.Named("user", userID), sql.Named("now", ms(now)))
	rows, err := r.db.sql.QueryContext(ctx, "SELECT "+itemCols+" FROM items WHERE "+listOrder, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		rec, err := scanItem(rows)
		if err != nil {
			return err
		}
		more, err := fn(rec)
		if err != nil || !more {
			return err
		}
	}
	return rows.Err()
}

func (r ItemRepo) Get(ctx context.Context, userID int64, id string, now time.Time) (items.Record, error) {
	return getItem(ctx, r.db.sql, userID, id, now)
}

func (r ItemRepo) FileContent(ctx context.Context, userID int64, id string, now time.Time) ([]byte, error) {
	var content []byte
	err := r.db.sql.QueryRowContext(ctx,
		"SELECT f.content FROM item_files f JOIN items ON items.id = f.item_id"+
			" WHERE items.user_id = :user AND items.id = :id AND "+live,
		sql.Named("user", userID), sql.Named("id", id), sql.Named("now", ms(now))).Scan(&content)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, items.ErrNotFound
	}
	return content, err
}

func (r ItemRepo) MaxID(ctx context.Context) (string, error) {
	var id sql.NullString
	err := r.db.sql.QueryRowContext(ctx, "SELECT MAX(id) FROM items").Scan(&id)
	return id.String, err
}

type itemTx struct {
	ctx context.Context
	tx  *sql.Tx
}

func (t itemTx) FindByMAC(userID int64, mac []byte) (items.Record, bool, error) {
	rec, err := scanItem(t.tx.QueryRowContext(t.ctx,
		"SELECT "+itemCols+" FROM items WHERE user_id = ? AND content_mac = ?", userID, mac))
	if errors.Is(err, sql.ErrNoRows) {
		return items.Record{}, false, nil
	}
	return rec, err == nil, err
}

func (t itemTx) Insert(r items.Record, file []byte) error {
	_, err := t.tx.ExecContext(t.ctx,
		"INSERT INTO items ("+itemCols+") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
		r.ID, r.UserID, r.Kind, r.MIME, r.Size, r.MAC, r.Sealed, r.Source,
		ms(r.CreatedAt), r.Pinned, r.Sensitive, nullMS(r.ExpiresAt), r.Name, r.Note)
	if err != nil || file == nil {
		return err
	}
	_, err = t.tx.ExecContext(t.ctx, "INSERT INTO item_files (item_id, content) VALUES (?, ?)", r.ID, file)
	return err
}

func (t itemTx) Rekey(oldID string, r items.Record, file []byte) error {
	// The old bytes go first: an ON UPDATE CASCADE would rewrite them
	// under the new id only to be replaced.
	if file != nil {
		if _, err := t.tx.ExecContext(t.ctx, "DELETE FROM item_files WHERE item_id = ?", oldID); err != nil {
			return err
		}
	}
	res, err := t.tx.ExecContext(t.ctx,
		"UPDATE items SET id = ?, created_at = ?, content = ?, expires_at = ?, name = ?, mime = ?, note = ? WHERE id = ? AND user_id = ?",
		r.ID, ms(r.CreatedAt), r.Sealed, nullMS(r.ExpiresAt), r.Name, r.MIME, r.Note, oldID, r.UserID)
	if err := oneRow(res, err); err != nil || file == nil {
		return err
	}
	_, err = t.tx.ExecContext(t.ctx, "INSERT INTO item_files (item_id, content) VALUES (?, ?)", r.ID, file)
	return err
}

func (t itemTx) Get(userID int64, id string, now time.Time) (items.Record, error) {
	return getItem(t.ctx, t.tx, userID, id, now)
}

func (t itemTx) SetFlags(userID int64, id string, pinned, sensitive bool, expiresAt time.Time) error {
	res, err := t.tx.ExecContext(t.ctx,
		"UPDATE items SET pinned = ?, sensitive = ?, expires_at = ? WHERE user_id = ? AND id = ?",
		pinned, sensitive, nullMS(expiresAt), userID, id)
	return oneRow(res, err)
}

func (t itemTx) SetNote(userID int64, id string, note []byte) error {
	res, err := t.tx.ExecContext(t.ctx,
		"UPDATE items SET note = ? WHERE user_id = ? AND id = ?", note, userID, id)
	return oneRow(res, err)
}

func (t itemTx) Delete(userID int64, id string, now time.Time) (bool, error) {
	res, err := t.tx.ExecContext(t.ctx,
		"DELETE FROM items WHERE user_id = :user AND id = :id AND "+live,
		sql.Named("user", userID), sql.Named("id", id), sql.Named("now", ms(now)))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (t itemTx) DeleteUnpinned(userID int64, now time.Time) ([]string, error) {
	refs, err := t.deleteReturning(
		"DELETE FROM items WHERE user_id = :user AND pinned = 0 AND "+live+" RETURNING user_id, id",
		sql.Named("user", userID), sql.Named("now", ms(now)))
	ids := make([]string, len(refs))
	for i, r := range refs {
		ids[i] = r.ID
	}
	return ids, err
}

func (t itemTx) DeleteExpired(now time.Time) ([]items.Ref, error) {
	return t.deleteReturning(
		"DELETE FROM items WHERE expires_at <= ? RETURNING user_id, id", ms(now))
}

func (t itemTx) DeleteUnpinnedBefore(cutoff time.Time) ([]items.Ref, error) {
	return t.deleteReturning(
		"DELETE FROM items WHERE pinned = 0 AND created_at < ? RETURNING user_id, id", ms(cutoff))
}

func (t itemTx) DeleteUnpinnedBeyond(n int) ([]items.Ref, error) {
	return t.deleteReturning(`
		DELETE FROM items WHERE id IN (
		  SELECT id FROM (
		    SELECT id, ROW_NUMBER() OVER (PARTITION BY user_id ORDER BY id DESC) AS rn
		    FROM items WHERE pinned = 0
		  ) WHERE rn > ?
		) RETURNING user_id, id`, n)
}

func (t itemTx) deleteReturning(query string, args ...any) ([]items.Ref, error) {
	rows, err := t.tx.QueryContext(t.ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []items.Ref
	for rows.Next() {
		var r items.Ref
		if err := rows.Scan(&r.UserID, &r.ID); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func oneRow(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return items.ErrNotFound
	}
	return nil
}
