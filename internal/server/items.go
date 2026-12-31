package server

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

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
	Name      string  `json:"name,omitempty"`
	Note      string  `json:"note,omitempty"`
}

func formatTime(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

func toJSON(v items.View) itemJSON {
	j := itemJSON{
		ID: v.ID, Kind: v.Kind, MIME: v.MIME, Size: v.Size,
		CreatedAt: formatTime(v.CreatedAt), Pinned: v.Pinned, Sensitive: v.Sensitive, Note: v.Note,
	}
	if !v.ExpiresAt.IsZero() {
		e := formatTime(v.ExpiresAt)
		j.ExpiresAt = &e
	}
	switch {
	case v.Kind != items.KindText:
		j.Name = v.Name
	case v.Inline:
		j.Text = &v.Text
	default:
		j.Preview = &v.Preview
	}
	return j
}

// transferDeadline gives a large upload or download time on a slow link:
// the server's usual 30 s (ReadTimeout and WriteTimeout in cmd/beclip)
// plus one second per 64 KiB.
func transferDeadline(size int64) time.Time {
	return time.Now().Add(30*time.Second + time.Duration(size/(64<<10))*time.Second)
}

// formFileName undoes the browser's form encoding of a double quote in a
// file name (%22). The items service removes control characters itself.
var formFileName = strings.NewReplacer("%22", `"`)

// readPart reads at most limit+1 bytes of a part into one buffer sized
// for size bytes. bytes.Buffer.ReadFrom wants bytes.MinRead bytes of room
// before each read, so the buffer gets that much extra and never doubles.
func readPart(r io.Reader, size, limit int64) (*bytes.Buffer, error) {
	buf := bytes.NewBuffer(make([]byte, 0, size+bytes.MinRead))
	_, err := io.Copy(buf, io.LimitReader(r, limit+1))
	return buf, err
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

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
	case errors.Is(err, items.ErrNoteTooLong):
		writeError(w, http.StatusBadRequest, "the note is too long (at most "+strconv.Itoa(items.MaxNoteRunes)+" characters)")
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
	before, err := items.ParseCursor(q.Get("before"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "before must be a cursor from a previous page")
		return
	}
	user := sessionFrom(r.Context()).UserID
	var views []items.View
	var next *items.Cursor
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
	if next != nil {
		n := next.String()
		out.Next = &n
	}
	writeJSON(w, http.StatusOK, out)
}

// createItem adds a text from a text/plain body, or a file from a
// multipart/form-data body. The X-Note header may hold a note for it, in
// base64, because a header can't carry every character.
func (s *srv) createItem(w http.ResponseWriter, r *http.Request) {
	rawNote, err := base64.StdEncoding.DecodeString(r.Header.Get("X-Note"))
	if err != nil || !utf8.Valid(rawNote) {
		writeError(w, http.StatusBadRequest, "the X-Note header is not base64 of UTF-8 text")
		return
	}
	note := string(rawNote)
	mt, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err == nil && mt == "multipart/form-data" {
		s.createFile(w, r, note)
		return
	}
	if err != nil || mt != "text/plain" || (params["charset"] != "" && !strings.EqualFold(params["charset"], "utf-8")) {
		writeError(w, http.StatusUnsupportedMediaType, "send the item as text/plain; charset=utf-8, or a file as multipart/form-data")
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
	v, bumped, err := s.Items.Create(r.Context(), sessionFrom(r.Context()).UserID, "web", body, note)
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

// createFile reads one file from a multipart/form-data body, in memory:
// the container's root filesystem is read-only, so nothing may spill to a
// temporary file.
func (s *srv) createFile(w http.ResponseWriter, r *http.Request, note string) {
	limit := s.Items.MaxFileBytes()
	rc := http.NewResponseController(w)
	deadline := transferDeadline(limit)
	_ = rc.SetReadDeadline(deadline)
	_ = rc.SetWriteDeadline(deadline)
	r.Body = http.MaxBytesReader(w, r.Body, limit+64<<10) // room for the multipart framing
	mr, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, "malformed multipart body")
		return
	}
	badShape := func() { writeError(w, http.StatusBadRequest, "send one file in a part named file") }
	tooBig := func(err error) bool {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			s.itemError(w, items.ErrTooLarge)
			return true
		}
		return false
	}
	part, err := mr.NextPart()
	if err != nil {
		if !tooBig(err) {
			badShape()
		}
		return
	}
	if part.FormName() != "file" || part.FileName() == "" {
		badShape()
		return
	}
	size := limit + 1
	if r.ContentLength >= 0 && r.ContentLength < size {
		size = r.ContentLength
	}
	buf, err := readPart(part, size, limit)
	if err != nil {
		if !tooBig(err) {
			writeError(w, http.StatusBadRequest, "could not read the request body")
		}
		return
	}
	if int64(buf.Len()) > limit {
		s.itemError(w, items.ErrTooLarge)
		return
	}
	if _, err := mr.NextPart(); err != io.EOF {
		if !tooBig(err) {
			badShape()
		}
		return
	}
	f := items.File{Name: formFileName.Replace(part.FileName()), MIME: part.Header.Get("Content-Type"), Content: buf.Bytes()}
	v, bumped, err := s.Items.CreateFile(r.Context(), sessionFrom(r.Context()).UserID, "web", f, note)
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
	_ = http.NewResponseController(w).SetWriteDeadline(transferDeadline(int64(len(content))))
	w.Header().Set("Content-Type", v.MIME)
	if v.Kind == items.KindFile {
		// Files are always downloads: a file must never open as a page of
		// BeClip. Only text and the image types the page shows open inline.
		cd := mime.FormatMediaType("attachment", map[string]string{"filename": v.Name})
		if cd == "" {
			cd = "attachment"
		}
		w.Header().Set("Content-Disposition", cd)
	}
	// An item's content never changes under its id (a bump gets a new id),
	// so browsers may keep it; sensitive items stay out of caches.
	if v.Sensitive {
		w.Header().Set("Cache-Control", "no-store")
	} else {
		w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(content)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(content)
}

func (s *srv) updateItem(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Pinned    *bool   `json:"pinned"`
		Sensitive *bool   `json:"sensitive"`
		Note      *string `json:"note"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	v, err := s.Items.Update(r.Context(), sessionFrom(r.Context()).UserID, r.PathValue("id"),
		items.Patch{Pinned: req.Pinned, Sensitive: req.Sensitive, Note: req.Note})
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
