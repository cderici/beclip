package items

import (
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/oklog/ulid/v2"
)

func TestIDGenRejectsCorruptSeed(t *testing.T) {
	_, err := newIDGen("not-a-ulid")
	want := `items: stored ID "not-a-ulid": ulid: bad data size when unmarshaling`
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
}

func TestIDGenSameMillisecondIncrements(t *testing.T) {
	var seed ulid.ULID
	_ = seed.SetTime(1_700_000_000_000)
	seed[15] = 0xff // random part ...00FF: the next ID carries into byte 14
	g, err := newIDGen(seed.String())
	if err != nil {
		t.Fatal(err)
	}
	id, created := g.next(time.UnixMilli(1_700_000_000_000))
	want := seed
	want[14], want[15] = 0x01, 0x00
	if id != want.String() || !created.Equal(time.UnixMilli(1_700_000_000_000)) {
		t.Fatalf("next = %s at %v, want %s", id, created, want)
	}
	id2, _ := g.next(time.UnixMilli(1_700_000_000_000))
	want[15] = 0x01
	if id2 != want.String() {
		t.Fatalf("second = %s, want %s", id2, want)
	}
}

func TestFoldMatchesSimpleFolding(t *testing.T) {
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if r >= 0xD800 && r <= 0xDFFF {
			continue
		}
		f := foldRune(r)
		if foldRune(unicode.SimpleFold(r)) != f {
			t.Fatalf("U+%04X and its fold partner fold differently", r)
		}
		if !strings.EqualFold(string(r), string(f)) {
			t.Fatalf("U+%04X folds to U+%04X, which EqualFold rejects", r, f)
		}
	}
}

func TestIDGenOverflowMovesToNextMillisecond(t *testing.T) {
	var top ulid.ULID
	_ = top.SetTime(1_700_000_000_000)
	for i := 6; i < 16; i++ {
		top[i] = 0xff
	}
	g, err := newIDGen(top.String())
	if err != nil {
		t.Fatal(err)
	}
	id, created := g.next(time.UnixMilli(1_700_000_000_000))
	u := ulid.MustParse(id)
	if u.Time() != 1_700_000_000_001 || !created.Equal(time.UnixMilli(1_700_000_000_001)) || id <= top.String() {
		t.Fatalf("after overflow: %s at %d", id, u.Time())
	}
}
