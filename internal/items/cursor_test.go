package items_test

import (
	"errors"
	"testing"

	"github.com/cderici/beclip/internal/items"
	"pgregory.net/rapid"
)

func TestCursorRoundTrip(t *testing.T) {
	const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	rapid.Check(t, func(rt *rapid.T) {
		id := rapid.StringOfN(rapid.SampledFrom([]rune("01234567")), 1, 1, -1).Draw(rt, "first") +
			rapid.StringOfN(rapid.SampledFrom([]rune(crockford)), 25, 25, -1).Draw(rt, "rest")
		c := items.Cursor{Pinned: rapid.Bool().Draw(rt, "pinned"), ID: id}
		got, err := items.ParseCursor(c.String())
		if err != nil || got == nil || *got != c {
			rt.Fatalf("ParseCursor(%q) = %v, %v; want %v", c.String(), got, err, c)
		}
	})
}

func TestParseCursor(t *testing.T) {
	const id = "01JD0000000000000000000000"
	if c, err := items.ParseCursor(""); c != nil || err != nil {
		t.Fatalf(`ParseCursor("") = %v, %v; want nil, nil`, c, err)
	}
	if c, err := items.ParseCursor("p." + id); err != nil || *c != (items.Cursor{Pinned: true, ID: id}) {
		t.Fatalf("pinned: %v %v", c, err)
	}
	if c, err := items.ParseCursor("u." + id); err != nil || *c != (items.Cursor{ID: id}) {
		t.Fatalf("unpinned: %v %v", c, err)
	}
	for _, s := range []string{
		id,                             // a bare item id
		"x." + id,                      // unknown prefix
		"p-" + id,                      // no dot
		"P." + id,                      // upper-case prefix
		"p." + id[:25],                 // short id
		"p." + id + "0",                // long id
		"p.01JD000000000000000000000I", // I is not Crockford base32
		"p.01jd0000000000000000000000", // lower case
		"p.81JD0000000000000000000000", // above the largest ULID
		"p.",                           // empty id
	} {
		if c, err := items.ParseCursor(s); !errors.Is(err, items.ErrBadCursor) || c != nil {
			t.Errorf("ParseCursor(%q) = %v, %v; want ErrBadCursor", s, c, err)
		}
	}
}
