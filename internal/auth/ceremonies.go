package auth

import (
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"
)

type ceremonyKind int

const (
	kindRegister ceremonyKind = iota + 1
	kindLogin
)

// ceremony is the server-side state between a Begin and its Finish.
type ceremony struct {
	kind     ceremonyKind
	data     webauthn.SessionData
	expires  time.Time
	enrollID []byte // registration only
	label    string // registration only
	user     waUser // registration only
}

// ceremonies holds in-flight ceremonies in memory, at most max at a time.
// A ceremony is taken out when finished, so it can't be replayed.
type ceremonies struct {
	mu        sync.Mutex
	max       int
	m         map[string]ceremony
	lastPrune time.Time
}

func newCeremonies(max int) *ceremonies {
	return &ceremonies{max: max, m: map[string]ceremony{}}
}

// put stores c under a new random ID. When the map is full even after
// dropping expired entries, it returns ErrBusy and keeps the entries. A
// full map is scanned for expired entries at most once a second, so a
// flood of begins costs amortized O(1) each.
func (cs *ceremonies) put(c ceremony, now time.Time) (string, error) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if len(cs.m) >= cs.max && now.Sub(cs.lastPrune) >= time.Second {
		cs.pruneLocked(now)
	}
	if len(cs.m) >= cs.max {
		return "", ErrBusy
	}
	id := newToken()
	cs.m[id] = c
	return id, nil
}

// take removes and returns the ceremony id if it exists, has the right
// kind and has not expired.
func (cs *ceremonies) take(id string, kind ceremonyKind, now time.Time) (ceremony, error) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	c, ok := cs.m[id]
	if !ok {
		return ceremony{}, ErrNoCeremony
	}
	delete(cs.m, id)
	if c.kind != kind || !c.expires.After(now) {
		return ceremony{}, ErrNoCeremony
	}
	return c, nil
}

func (cs *ceremonies) prune(now time.Time) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	cs.pruneLocked(now)
}

func (cs *ceremonies) pruneLocked(now time.Time) {
	cs.lastPrune = now
	for id, c := range cs.m {
		if !c.expires.After(now) {
			delete(cs.m, id)
		}
	}
}

func (cs *ceremonies) len() int {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return len(cs.m)
}
