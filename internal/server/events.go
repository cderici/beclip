package server

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/cderici/beclip/internal/items"
)

const (
	// heartbeatInterval keeps proxies from closing idle streams; at each
	// heartbeat the session is checked again.
	heartbeatInterval = 25 * time.Second
	// streamBuffer is how many events may wait for a slow client before
	// its stream is closed; the client then reconnects and reloads.
	streamBuffer = 64
	// streamWriteTimeout bounds each write, so a client that stops reading
	// can't hold the stream open forever.
	streamWriteTimeout = 30 * time.Second
)

// sessionStreamKey names a session in the hub. Logout closes the streams
// registered under it.
func sessionStreamKey(id []byte) string { return hex.EncodeToString(id) }

// eventData returns the JSON payload of an item event, in the same shape
// as the list for created and updated items.
func eventData(ev items.Event) any {
	if ev.Type == items.EventDeleted {
		return map[string][]string{"ids": ev.IDs}
	}
	return toJSON(ev.Item)
}

// streamEvents serves GET /api/events as Server-Sent Events. It registers
// with the hub before it writes the response headers, so every change
// committed after the client sees the stream open reaches this stream.
func (s *srv) streamEvents(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r.Context())
	key := sessionStreamKey(sess.ID)
	sub := s.Hub.Subscribe(sess.UserID, key, streamBuffer)
	defer sub.Close()
	// A logout that ran between the session check and Subscribe has
	// already closed this session's streams; check again so this stream
	// doesn't outlive it.
	if ok, err := s.Auth.SessionStillValid(r.Context(), sess.ID); err != nil || !ok {
		if err != nil {
			s.Log.Error("stream: session check failed", "err", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		writeError(w, http.StatusUnauthorized, "not logged in")
		return
	}

	// The server's WriteTimeout would cut the stream; each write gets its
	// own deadline instead. Deadlines are network time, not the app clock.
	rc := http.NewResponseController(w)
	extend := func() error { return rc.SetWriteDeadline(time.Now().Add(s.writeTimeout)) }
	if err := extend(); err != nil {
		s.Log.Error("stream: cannot set a write deadline", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	// The heartbeat starts before the stream opens, so once a client sees
	// the stream, its heartbeat schedule is running.
	beat := s.Clock.NewTicker(heartbeatInterval)
	defer beat.Stop()
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, ": open\n\n")
	if rc.Flush() != nil {
		return
	}

	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.stop:
			return
		case <-sub.Done():
			return
		case <-beat.C():
			if extend() != nil {
				return
			}
			ok, err := s.Auth.SessionStillValid(r.Context(), sess.ID)
			if err != nil || !ok {
				return
			}
			fmt.Fprint(w, ": ping\n\n")
		case ev := <-sub.C():
			ie, ok := ev.Data.(items.Event)
			if !ok {
				// Only a wiring bug gets here. Closing makes the client
				// reconnect and reload instead of showing a stale list.
				s.Log.Error("stream: unexpected event payload", "type", ev.Type)
				return
			}
			if extend() != nil {
				return
			}
			data, err := json.Marshal(eventData(ie))
			if err != nil {
				s.Log.Error("stream: cannot encode an event", "err", err)
				return
			}
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ie.Type, data)
		}
		if rc.Flush() != nil {
			return
		}
	}
}
