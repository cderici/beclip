package auth

import (
	"errors"
	"testing"
	"time"
)

func TestCeremoniesStore(t *testing.T) {
	now := time.Date(2026, 11, 23, 0, 0, 0, 0, time.UTC)
	cs := newCeremonies(2)
	a, err := cs.put(ceremony{kind: kindLogin, expires: now.Add(time.Minute)}, now)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := cs.put(ceremony{kind: kindRegister, expires: now.Add(time.Hour), label: "x"}, now)
	if _, err := cs.put(ceremony{kind: kindLogin, expires: now.Add(time.Minute)}, now); !errors.Is(err, ErrBusy) {
		t.Fatalf("put at cap: %v", err)
	}
	if cs.len() != 2 {
		t.Fatalf("len %d after refused put", cs.len())
	}
	// A wrong kind consumes the entry: an ID is never usable twice.
	if _, err := cs.take(a, kindRegister, now); !errors.Is(err, ErrNoCeremony) {
		t.Fatalf("wrong kind: %v", err)
	}
	if _, err := cs.take(a, kindLogin, now); !errors.Is(err, ErrNoCeremony) {
		t.Fatalf("taken twice: %v", err)
	}
	c, err := cs.take(b, kindRegister, now)
	if err != nil || c.label != "x" {
		t.Fatalf("take: %+v %v", c, err)
	}

	// prune drops only expired entries, and put prunes when full.
	cs.put(ceremony{kind: kindLogin, expires: now.Add(time.Minute)}, now)
	keep, _ := cs.put(ceremony{kind: kindLogin, expires: now.Add(time.Hour)}, now)
	later := now.Add(2 * time.Minute)
	if _, err := cs.put(ceremony{kind: kindLogin, expires: later.Add(time.Minute)}, later); err != nil {
		t.Fatalf("put after an entry expired: %v", err)
	}
	cs.prune(later.Add(30 * time.Minute))
	if cs.len() != 1 {
		t.Fatalf("len %d after prune, want 1", cs.len())
	}
	if _, err := cs.take(keep, kindLogin, later); err != nil {
		t.Fatalf("unexpired entry lost: %v", err)
	}
}

func TestFullCeremonyMapIsScannedAtMostOncePerSecond(t *testing.T) {
	now := time.Date(2026, 11, 23, 0, 0, 0, 0, time.UTC)
	cs := newCeremonies(1)
	cs.put(ceremony{kind: kindLogin, expires: now.Add(time.Minute)}, now)
	// Full of live entries: this put scans and fails.
	if _, err := cs.put(ceremony{kind: kindLogin}, now); !errors.Is(err, ErrBusy) {
		t.Fatalf("full map: %v", err)
	}
	// The entry has expired, but a scan ran less than a second ago.
	later := now.Add(time.Minute)
	cs.lastPrune = later.Add(-500 * time.Millisecond)
	if _, err := cs.put(ceremony{kind: kindLogin, expires: later.Add(time.Minute)}, later); !errors.Is(err, ErrBusy) {
		t.Fatalf("scan within a second: %v", err)
	}
	if _, err := cs.put(ceremony{kind: kindLogin, expires: later.Add(time.Minute)}, later.Add(600*time.Millisecond)); err != nil {
		t.Fatalf("scan after a second: %v", err)
	}
}
