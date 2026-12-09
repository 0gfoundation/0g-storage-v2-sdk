package object

import (
	"bytes"
	"errors"
	"io"
	"testing"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
)

// hashed is an object of 150 bytes in pieces of 64 at 16-byte chunks: two
// full pieces and one of 22 bytes.
func hashed(t *testing.T) ([]byte, List) {
	t.Helper()
	data := content(150)
	res, err := Compute(bytes.NewReader(data), 150, 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	return data, res.List
}

// A piece reads as its range of the object and its trailer, and hashes to
// the list's data hash for it: what an uploader sends is what the list names.
func TestPieceIsItsRangeThenItsTrailer(t *testing.T) {
	data, l := hashed(t)
	for i, rng := range [][2]int{{0, 64}, {64, 128}, {128, 150}} {
		tr := Trailer(l.ContentID, i, 3)
		want := append(bytes.Clone(data[rng[0]:rng[1]]), tr[:]...)
		p := l.Piece(bytes.NewReader(data), i)
		got, err := io.ReadAll(p)
		if err != nil || !bytes.Equal(got, want) || p.Size() != int64(len(want)) {
			t.Fatalf("piece %d: %d bytes (size %d), %v; want the object's [%d, %d) and the trailer", i, len(got), p.Size(), err, rng[0], rng[1])
		}
		if _, err := p.Seek(0, io.SeekStart); err != nil {
			t.Fatal(err)
		}
		res, err := datahash.Compute(p, p.Size(), 16)
		if err != nil || res.DataHash != l.Pieces[i] {
			t.Errorf("piece %d hashes to %x (%v), the list names %x", i, res.DataHash, err, l.Pieces[i])
		}
	}
}

// A read across the end of the range takes the rest from the trailer, and a
// read past the trailer ends.
func TestPieceReadsAcrossTheTrailer(t *testing.T) {
	data, l := hashed(t)
	p := l.Piece(bytes.NewReader(data), 2)
	tr := Trailer(l.ContentID, 2, 3)
	buf := make([]byte, 10)
	if n, err := p.ReadAt(buf, 18); n != 10 || err != nil || !bytes.Equal(buf, append(bytes.Clone(data[146:150]), tr[:6]...)) {
		t.Errorf("ReadAt(10 bytes, 18) = %d, %v, %x; want the range's last 4 bytes and the trailer's first 6", n, err, buf)
	}
	if n, err := p.ReadAt(buf, 22+40); n != 8 || err != io.EOF || !bytes.Equal(buf[:8], tr[40:]) {
		t.Errorf("ReadAt(10 bytes, 62) = %d, %v; want the trailer's last 8 bytes and io.EOF", n, err)
	}
}

// An object shorter than its list says fails the read, rather than sending a
// piece cut short.
func TestPieceOfAShortObjectFails(t *testing.T) {
	data, l := hashed(t)
	_, err := io.ReadAll(l.Piece(bytes.NewReader(data[:140]), 2))
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("reading a piece past the object's end = %v, want io.ErrUnexpectedEOF", err)
	}
}
