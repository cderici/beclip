package server

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/cderici/beclip/internal/items"
)

const (
	defaultPage = 50
	maxPage     = 200
)

// itemJSON is the wire form of an item, used by the list, by single-item
// responses and by live events, so all three always agree.
type itemJSON struct {
	ID        string  `json:"id"`
	Kind      string  `json:"kind"`
	MIME      string  `json:"mime"`
	Size      int64   `json:"size"`
	CreatedAt string  `json:"created_at"`
	Pinned    bool    `json:"pinned"`
	Sensitive bool    `json:"sensitive"`
	ExpiresAt *string `json:"expires_at"`
	Text      *string `json:"text,omitempty"`
	Preview   *string `json:"preview,omitempty"`
}

func formatTime(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

func toJSON(v items.View) itemJSON {
	j := itemJSON{
		ID: v.ID, Kind: v.Kind, MIME: v.MIME, Size: v.Size,
		CreatedAt: formatTime(v.CreatedAt), Pinned: v.Pinned, Sensitive: v.Sensitive,
	}
	if !v.ExpiresAt.IsZero() {
		e := formatTime(v.ExpiresAt)
		j.ExpiresAt = &e
	}
	if v.Inline {
		j.Text = &v.Text
	} else {
		j.Preview = &v.Preview
	}
	return j
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// validID reports whether s looks like a ULID: 26 Crockford base32 characters.
func validID(s string) bool {
	if len(s) != 26 {
		return false
	}
	for _, c := range s {
		if !strings.ContainsRune("0123456789ABCDEFGHJKMNPQRSTVWXYZ", c) {
			return false
		}
	}
	return true
}

func (s *srv) itemError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, items.ErrNotFound):
		writeError(w, http.StatusNotFound, "no such item")
	case errors.Is(err, items.ErrEmpty):
		writeError(w, http.StatusBadRequest, "the item is empty")
	case errors.Is(err, items.ErrInvalidUTF8):
		writeError(w, http.StatusBadRequest, "the item is not valid UTF-8 text")
	case errors.Is(err, items.ErrTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, "the item is too large")
	default:
		s.Log.Error("item request failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
	}
}

func (s *srv) listItems(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := defaultPage
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxPage {
			writeError(w, http.StatusBadRequest, "limit must be 1 to "+strconv.Itoa(maxPage))
			return
		}
		limit = n
	}
	before := q.Get("before")
	if before != "" && !validID(before) {
		writeError(w, http.StatusBadRequest, "before must be an item id")
		return
	}
	user := sessionFrom(r.Context()).UserID
	var views []items.View
	var next string
	var err error
	if text := q.Get("q"); text != "" {
		views, next, err = s.Items.Search(r.Context(), user, text, before, limit)
	} else {
		views, next, err = s.Items.List(r.Context(), user, before, limit)
	}
	if err != nil {
		s.itemError(w, err)
		return
	}
	out := struct {
		Items []itemJSON `json:"items"`
		Next  *string    `json:"next"`
	}{Items: make([]itemJSON, 0, len(views))}
	for _, v := range views {
		out.Items = append(out.Items, toJSON(v))
	}
	if next != "" {
		out.Next = &next
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *srv) createItem(w http.ResponseWriter, r *http.Request) {
	mt, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "text/plain" || (params["charset"] != "" && !strings.EqualFold(params["charset"], "utf-8")) {
		writeError(w, http.StatusUnsupportedMediaType, "send the item as text/plain; charset=utf-8")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, s.Items.MaxTextBytes()))
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		s.itemError(w, items.ErrTooLarge)
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "could not read the request body")
		return
	}
	v, bumped, err := s.Items.Create(r.Context(), sessionFrom(r.Context()).UserID, "web", body)
	if err != nil {
		s.itemError(w, err)
		return
	}
	status := http.StatusCreated
	if bumped {
		status = http.StatusOK
	}
	writeJSON(w, status, toJSON(v))
}

func (s *srv) rawItem(w http.ResponseWriter, r *http.Request) {
	v, content, err := s.Items.Raw(r.Context(), sessionFrom(r.Context()).UserID, r.PathValue("id"))
	if err != nil {
		s.itemError(w, err)
		return
	}
	w.Header().Set("Content-Type", v.MIME)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(content)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(content)
}

func (s *srv) updateItem(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Pinned    *bool `json:"pinned"`
		Sensitive *bool `json:"sensitive"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	v, err := s.Items.Update(r.Context(), sessionFrom(r.Context()).UserID, r.PathValue("id"),
		items.Patch{Pinned: req.Pinned, Sensitive: req.Sensitive})
	if err != nil {
		s.itemError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toJSON(v))
}

func (s *srv) deleteItem(w http.ResponseWriter, r *http.Request) {
	if err := s.Items.Delete(r.Context(), sessionFrom(r.Context()).UserID, r.PathValue("id")); err != nil {
		s.itemError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *srv) clearItems(w http.ResponseWriter, r *http.Request) {
	n, err := s.Items.Clear(r.Context(), sessionFrom(r.Context()).UserID)
	if err != nil {
		s.itemError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"deleted": n})
}
