package object

import (
	"errors"
	"math"
	"slices"
	"testing"
)

// The object of hashed: pieces [0, 64), [64, 128) and [128, 150).
func TestSpans(t *testing.T) {
	_, l := hashed(t)
	for _, c := range []struct {
		name           string
		offset, length int64
		want           []Span
	}{
		{"inside the first piece", 2, 3, []Span{{0, 2, 3}}},
		{"the whole first piece", 0, 64, []Span{{0, 0, 64}}},
		{"the whole middle piece", 64, 64, []Span{{1, 0, 64}}},
		{"across a piece edge", 60, 10, []Span{{0, 60, 4}, {1, 0, 6}}},
		{"across every piece", 10, 130, []Span{{0, 10, 54}, {1, 0, 64}, {2, 0, 12}}},
		{"inside the last piece", 130, 15, []Span{{2, 2, 15}}},
		{"the last byte", 149, 1, []Span{{2, 21, 1}}},
		{"the first byte of a piece", 128, 1, []Span{{2, 0, 1}}},
		{"the whole object", 0, 150, []Span{{0, 0, 64}, {1, 0, 64}, {2, 0, 22}}},
		{"nothing", 64, 0, nil},
		{"nothing at the end", 150, 0, nil},
	} {
		got, err := l.Spans(c.offset, c.length)
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: Spans(%d, %d) = %+v, %v; want %+v", c.name, c.offset, c.length, got, err, c.want)
			continue
		}
		// The spans add up to the range, and none reaches a trailer.
		var sum int64
		for _, s := range got {
			sum += s.Length
			if _, size := l.pieceRange(s.Piece); s.Offset < 0 || s.Offset+s.Length > size {
				t.Errorf("%s: span %+v leaves piece %d's %d bytes", c.name, s, s.Piece, size)
			}
		}
		if sum != c.length {
			t.Errorf("%s: the spans cover %d bytes, want %d", c.name, sum, c.length)
		}
	}
}

func TestSpansRefuseARangeOutsideTheObject(t *testing.T) {
	_, l := hashed(t)
	for _, c := range [][2]int64{{-1, 1}, {0, -1}, {150, 1}, {151, 0}, {100, 51}, {1, math.MaxInt64}} {
		if got, err := l.Spans(c[0], c[1]); err == nil {
			t.Errorf("Spans(%d, %d) = %+v, want an error", c[0], c[1], got)
		}
	}
}

// A piece's file is its range plus the trailer, the last piece's too.
func TestCheckPiece(t *testing.T) {
	_, l := hashed(t)
	for _, c := range []struct {
		piece    int
		fileSize int64
		ok       bool
	}{
		{0, 112, true}, {0, 111, false}, {0, 113, false}, {1, 112, true},
		{2, 70, true}, {2, 69, false}, {2, 112, false}, {2, 22, false},
	} {
		if err := l.CheckPiece(c.piece, c.fileSize); (err == nil) != c.ok || (err != nil && !errors.Is(err, ErrNotObject)) {
			t.Errorf("CheckPiece(%d, %d) = %v, want ok %t, a refusal ErrNotObject", c.piece, c.fileSize, err, c.ok)
		}
	}
}
