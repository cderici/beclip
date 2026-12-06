package items

import (
	"errors"
	"strings"
)

// ErrBadCursor is returned for a cursor string that String did not write.
var ErrBadCursor = errors.New("items: malformed cursor")

// Cursor is a position in the list order: pinned items first, then newest
// first (by ID) within each group. A page after a cursor holds the items
// that sort after it. "From the start" is a nil *Cursor.
type Cursor struct {
	Pinned bool
	ID     string
}

// String writes the cursor as "p.<ID>" for a pinned item or "u.<ID>".
func (c Cursor) String() string {
	if c.Pinned {
		return "p." + c.ID
	}
	return "u." + c.ID
}

// ParseCursor reads a cursor written by String. The empty string means
// "from the start" and gives nil.
func ParseCursor(s string) (*Cursor, error) {
	if s == "" {
		return nil, nil
	}
	if len(s) != 2+26 || s[1] != '.' || (s[0] != 'p' && s[0] != 'u') || !validID(s[2:]) {
		return nil, ErrBadCursor
	}
	return &Cursor{Pinned: s[0] == 'p', ID: s[2:]}, nil
}

// cursorOf returns the cursor that sorts at r.
func cursorOf(r Record) *Cursor {
	return &Cursor{Pinned: r.Pinned, ID: r.ID}
}

// validID reports whether s is a ULID as the ID generator writes it: 26
// upper-case Crockford base32 characters, the first at most '7'.
func validID(s string) bool {
	if len(s) != 26 || s[0] > '7' {
		return false
	}
	for _, c := range s {
		if !strings.ContainsRune("0123456789ABCDEFGHJKMNPQRSTVWXYZ", c) {
			return false
		}
	}
	return true
}
