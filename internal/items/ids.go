package items

import (
	"crypto/rand"
	"fmt"
	"time"

	"github.com/oklog/ulid/v2"
)

// idGen makes ULIDs that always sort above every ID it made or was seeded
// with, even if the clock moves backward. Callers serialize access.
type idGen struct {
	last ulid.ULID // zero when nothing was made yet
}

func newIDGen(maxID string) (*idGen, error) {
	g := &idGen{}
	if maxID != "" {
		id, err := ulid.ParseStrict(maxID)
		if err != nil {
			return nil, fmt.Errorf("items: stored ID %q: %w", maxID, err)
		}
		g.last = id
	}
	return g, nil
}

// next returns a new ID and its time. The time is now in milliseconds,
// or the last ID's time when now is earlier. Within one millisecond the
// random part increases by one.
func (g *idGen) next(now time.Time) (string, time.Time) {
	ms := ulid.Timestamp(now)
	var id ulid.ULID
	if g.last != (ulid.ULID{}) && ms <= g.last.Time() {
		id = g.last
		if !increment(&id) {
			// 2^80 IDs in one millisecond: move to the next millisecond.
			id = ulid.ULID{}
			_ = id.SetTime(g.last.Time() + 1)
		}
	} else {
		_ = id.SetTime(ms)
		rand.Read(id[6:]) // crypto/rand.Read never fails
	}
	g.last = id
	return id.String(), ulid.Time(id.Time()).UTC()
}

// increment adds one to the 80-bit random part of id. It reports false on
// overflow.
func increment(id *ulid.ULID) bool {
	for i := len(id) - 1; i >= 6; i-- {
		id[i]++
		if id[i] != 0 {
			return true
		}
	}
	return false
}
