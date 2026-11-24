package clock

import (
	"sync/atomic"
	"testing"
	"time"
)

var t0 = time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)

func recv(t *testing.T, tk Ticker) (time.Time, bool) {
	t.Helper()
	select {
	case v := <-tk.C():
		return v, true
	default:
		return time.Time{}, false
	}
}

func TestFakeNowAndAdvance(t *testing.T) {
	f := NewFake(t0)
	if !f.Now().Equal(t0) {
		t.Fatalf("Now = %v", f.Now())
	}
	f.Advance(90 * time.Second)
	if want := t0.Add(90 * time.Second); !f.Now().Equal(want) {
		t.Fatalf("Now = %v, want %v", f.Now(), want)
	}
}

func TestFakeTickerFiresOnlyAtBoundary(t *testing.T) {
	f := NewFake(t0)
	tk := f.NewTicker(10 * time.Second)
	f.Advance(9 * time.Second)
	if _, ok := recv(t, tk); ok {
		t.Fatal("ticked before the interval")
	}
	f.Advance(1 * time.Second)
	v, ok := recv(t, tk)
	if !ok || !v.Equal(t0.Add(10*time.Second)) {
		t.Fatalf("tick = %v %v, want %v", v, ok, t0.Add(10*time.Second))
	}
	if _, ok := recv(t, tk); ok {
		t.Fatal("ticked twice for one boundary")
	}
}

func TestFakeAdvanceGivesOneTickWithLastBoundary(t *testing.T) {
	f := NewFake(t0)
	tk := f.NewTicker(10 * time.Second)
	f.Advance(35 * time.Second)
	v, ok := recv(t, tk)
	if !ok || !v.Equal(t0.Add(30*time.Second)) {
		t.Fatalf("tick = %v %v, want t0+30s", v, ok)
	}
	if _, ok := recv(t, tk); ok {
		t.Fatal("more than one tick for one Advance")
	}
	f.Advance(5 * time.Second) // t0+40s is the next boundary
	v, ok = recv(t, tk)
	if !ok || !v.Equal(t0.Add(40*time.Second)) {
		t.Fatalf("tick = %v %v, want t0+40s", v, ok)
	}
}

func TestFakeDropsTickWhenUnread(t *testing.T) {
	f := NewFake(t0)
	tk := f.NewTicker(time.Second)
	f.Advance(time.Second)
	f.Advance(time.Second)
	v, ok := recv(t, tk)
	if !ok || !v.Equal(t0.Add(time.Second)) {
		t.Fatalf("tick = %v %v, want the first one", v, ok)
	}
	if _, ok := recv(t, tk); ok {
		t.Fatal("unread tick was buffered")
	}
}

// TestFakeTickCountIsDeterministic checks that a goroutine already
// waiting on the ticker gets exactly one tick from one Advance over many
// boundaries.
func TestFakeTickCountIsDeterministic(t *testing.T) {
	for range 50 {
		f := NewFake(t0)
		tk := f.NewTicker(time.Second)
		var n atomic.Int32
		stop := make(chan struct{})
		defer close(stop)
		go func() {
			for {
				select {
				case <-tk.C():
					n.Add(1)
				case <-stop:
					return
				}
			}
		}()
		f.Advance(1000 * time.Second)
		deadline := time.Now().Add(5 * time.Second)
		for n.Load() == 0 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		time.Sleep(5 * time.Millisecond) // room for any extra tick to arrive
		if got := n.Load(); got != 1 {
			t.Fatalf("reader got %d ticks, want 1", got)
		}
	}
}

func TestFakeTickersAreIndependent(t *testing.T) {
	f := NewFake(t0)
	a := f.NewTicker(3 * time.Second)
	b := f.NewTicker(2 * time.Second)
	f.Advance(2 * time.Second)
	if _, ok := recv(t, b); !ok {
		t.Fatal("b did not tick at 2s")
	}
	if _, ok := recv(t, a); ok {
		t.Fatal("a ticked at 2s")
	}
	f.Advance(1 * time.Second)
	if v, ok := recv(t, a); !ok || !v.Equal(t0.Add(3*time.Second)) {
		t.Fatalf("a tick = %v %v", v, ok)
	}
	if _, ok := recv(t, b); ok {
		t.Fatal("b ticked at 3s")
	}
}

func TestFakeTickerStop(t *testing.T) {
	f := NewFake(t0)
	if f.HasTickers() {
		t.Fatal("new clock has tickers")
	}
	tk := f.NewTicker(time.Second)
	if !f.HasTickers() {
		t.Fatal("HasTickers false after NewTicker")
	}
	tk.Stop()
	if f.HasTickers() {
		t.Fatal("HasTickers true after Stop")
	}
	f.Advance(5 * time.Second)
	if _, ok := recv(t, tk); ok {
		t.Fatal("stopped ticker ticked")
	}
}

func TestFakeSetMovesBackwardWithoutTicks(t *testing.T) {
	f := NewFake(t0)
	tk := f.NewTicker(time.Second)
	f.Set(t0.Add(-time.Hour))
	if !f.Now().Equal(t0.Add(-time.Hour)) {
		t.Fatalf("Now = %v", f.Now())
	}
	if _, ok := recv(t, tk); ok {
		t.Fatal("Set fired a tick")
	}
}

func TestRealTicker(t *testing.T) {
	tk := Real{}.NewTicker(time.Millisecond)
	defer tk.Stop()
	select {
	case <-tk.C():
	case <-time.After(5 * time.Second):
		t.Fatal("real ticker never ticked")
	}
	if d := time.Since(Real{}.Now()); d < 0 || d > time.Second {
		t.Fatalf("Real.Now off by %v", d)
	}
}
