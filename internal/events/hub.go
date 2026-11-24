// Package events is an in-process publish/subscribe hub. Each subscriber
// belongs to one user and one session; events go to every subscriber of
// the event's user.
package events

import "sync"

// Event is one message to subscribers. Data is opaque to the hub.
type Event struct {
	Type string
	Data any
}

// Hub fans events out to subscribers. The zero value is not usable; use New.
type Hub struct {
	mu   sync.Mutex
	subs map[int64]map[*Subscription]struct{}
}

// Subscription receives one user's events until it is closed or dropped.
type Subscription struct {
	hub     *Hub
	userID  int64
	session string
	c       chan Event
	done    chan struct{}
	closed  bool // guarded by hub.mu
}

// New returns an empty hub.
func New() *Hub {
	return &Hub{subs: map[int64]map[*Subscription]struct{}{}}
}

// Subscribe registers a subscriber for userID's events. session identifies
// the login session, so CloseSession can end its subscriptions. buffer is
// how many events may wait unread before the subscriber is dropped.
func (h *Hub) Subscribe(userID int64, session string, buffer int) *Subscription {
	s := &Subscription{
		hub: h, userID: userID, session: session,
		c: make(chan Event, buffer), done: make(chan struct{}),
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.subs[userID] == nil {
		h.subs[userID] = map[*Subscription]struct{}{}
	}
	h.subs[userID][s] = struct{}{}
	return s
}

// Publish sends ev to every subscriber of userID without blocking.
// A subscriber whose buffer is full is dropped: its Done channel closes.
// Events reach each subscriber in the order Publish is called.
func (h *Hub) Publish(userID int64, ev Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for s := range h.subs[userID] {
		select {
		case s.c <- ev:
		default:
			h.removeLocked(s)
		}
	}
}

// CloseSession ends every subscription of the given session.
func (h *Hub) CloseSession(session string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, set := range h.subs {
		for s := range set {
			if s.session == session {
				h.removeLocked(s)
			}
		}
	}
}

func (h *Hub) removeLocked(s *Subscription) {
	if s.closed {
		return
	}
	s.closed = true
	close(s.done)
	set := h.subs[s.userID]
	delete(set, s)
	if len(set) == 0 {
		delete(h.subs, s.userID)
	}
}

// C delivers the events. It is never closed; watch Done to stop reading.
func (s *Subscription) C() <-chan Event { return s.c }

// Done is closed when the subscription ends: by Close, CloseSession, or
// because the subscriber fell behind. Events already in C may still be read.
func (s *Subscription) Done() <-chan struct{} { return s.done }

// Close ends the subscription. It is safe to call more than once.
func (s *Subscription) Close() {
	s.hub.mu.Lock()
	defer s.hub.mu.Unlock()
	s.hub.removeLocked(s)
}
