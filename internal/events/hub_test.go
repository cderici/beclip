package events

import (
	"testing"
)

func drain(s *Subscription) []Event {
	var out []Event
	for {
		select {
		case ev := <-s.C():
			out = append(out, ev)
		default:
			return out
		}
	}
}

func isDone(s *Subscription) bool {
	select {
	case <-s.Done():
		return true
	default:
		return false
	}
}

func TestPublishReachesOnlyThatUser(t *testing.T) {
	h := New()
	a1 := h.Subscribe(1, "sa", 8)
	a2 := h.Subscribe(1, "sb", 8)
	b := h.Subscribe(2, "sc", 8)
	h.Publish(1, Event{Type: "x", Data: 1})
	h.Publish(1, Event{Type: "y", Data: 2})
	for _, s := range []*Subscription{a1, a2} {
		got := drain(s)
		if len(got) != 2 || got[0].Type != "x" || got[0].Data != 1 || got[1].Type != "y" || got[1].Data != 2 {
			t.Fatalf("user 1 subscriber got %v", got)
		}
	}
	if got := drain(b); len(got) != 0 {
		t.Fatalf("user 2 got %v", got)
	}
}

func TestCloseSessionEndsOnlyThatSession(t *testing.T) {
	h := New()
	a := h.Subscribe(1, "s1", 8)
	a2 := h.Subscribe(1, "s1", 8)
	b := h.Subscribe(1, "s2", 8)
	h.CloseSession("s1")
	if !isDone(a) || !isDone(a2) || isDone(b) {
		t.Fatalf("done: a=%v a2=%v b=%v", isDone(a), isDone(a2), isDone(b))
	}
	h.Publish(1, Event{Type: "x"})
	if len(drain(a)) != 0 || len(drain(b)) != 1 {
		t.Fatal("closed subscription still receives, or open one doesn't")
	}
}

func TestSlowSubscriberIsDroppedWithoutBlocking(t *testing.T) {
	h := New()
	slow := h.Subscribe(1, "s1", 2)
	fast := h.Subscribe(1, "s2", 100)
	for i := range 5 {
		h.Publish(1, Event{Type: "x", Data: i}) // must not block
		drainOne(fast)
	}
	if !isDone(slow) {
		t.Fatal("slow subscriber not dropped")
	}
	got := drain(slow)
	if len(got) != 2 || got[0].Data != 0 || got[1].Data != 1 {
		t.Fatalf("slow subscriber kept %v, want the first two events", got)
	}
	if isDone(fast) {
		t.Fatal("fast subscriber dropped")
	}
}

func drainOne(s *Subscription) { <-s.C() }

func TestCloseIsIdempotentAndCleansUp(t *testing.T) {
	h := New()
	s := h.Subscribe(1, "s1", 1)
	s.Close()
	s.Close()
	h.CloseSession("s1")
	if !isDone(s) {
		t.Fatal("not done after Close")
	}
	if len(h.subs) != 0 {
		t.Fatalf("hub still holds %d users", len(h.subs))
	}
}
