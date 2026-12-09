package object

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"testing"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
)

// The sizes are the spec's numbers, not only what the format's fields add
// up to.
func TestSizesAreTheSpecs(t *testing.T) {
	if TrailerSize != 48 || HeaderSize != 60 || MaxListSize != 320_060 {
		t.Fatalf("trailer %d, header %d, list %d bytes; want 48, 60, 320060", TrailerSize, HeaderSize, MaxListSize)
	}
	if MaxPieceSize != 1<<32 || MaxPieces != 10_000 {
		t.Fatalf("pieces of at most %d bytes, at most %d of them; want 4 GiB and 10000", MaxPieceSize, MaxPieces)
	}
}

func TestPieceSize(t *testing.T) {
	for _, c := range []struct {
		name                   string
		chunkSize, maxFileSize int64
		want                   int64
	}{
		{"testnet", 1 << 20, 10 << 30, 4 << 30},
		{"the trailer exactly fits", 1 << 20, 4<<30 + 48, 4 << 30},
		{"the trailer misses by a byte", 1 << 20, 4<<30 + 47, 2 << 30},
		{"the largest chunk", 4 << 20, 58254 * 4 << 20, 4 << 30},
		{"a chunk size not a power of two", 1000, 10 << 30, 1000 << 22},
		{"one chunk", 1 << 20, 1<<20 + 48, 1 << 20},
		{"a trailer of three chunks", 16, 112, 64},
		{"one-byte chunks", 1, 58254, 32 << 10},
	} {
		got, err := PieceSize(c.chunkSize, c.maxFileSize)
		if err != nil || got != c.want {
			t.Errorf("%s: PieceSize(%d, %d) = %d, %v; want %d", c.name, c.chunkSize, c.maxFileSize, got, err, c.want)
		}
	}
}

func TestPieceSizeWhenNoneFits(t *testing.T) {
	for _, c := range []struct {
		name                   string
		chunkSize, maxFileSize int64
	}{
		{"no room for the trailer", 1 << 20, 1<<20 + 47},
		{"every fitting piece shorter than its trailer", 16, 100},
		{"a chunk larger than a piece", 8 << 30, 1 << 40},
		{"a chunk whose doubling overflows", 1 << 62, 1<<63 - 1},
		{"no chunk size", 0, 10 << 30},
	} {
		if got, err := PieceSize(c.chunkSize, c.maxFileSize); err == nil {
			t.Errorf("%s: PieceSize(%d, %d) = %d, want an error", c.name, c.chunkSize, c.maxFileSize, got)
		}
	}
}

// The trailer is built here field by field, not by the package's encoder.
func TestTrailerIsMagicContentIDIndexAndCount(t *testing.T) {
	var id datahash.Hash
	for i := range id {
		id[i] = byte(i + 1)
	}
	want := append([]byte("0GPIECE1"), id[:]...)
	want = append(want, 0, 0, 0, 2, 0, 0, 0x01, 0x2c)
	if got := Trailer(id, 2, 300); !bytes.Equal(got[:], want) {
		t.Fatalf("Trailer(id, 2, 300) = %x, want %x", got, want)
	}
}

// The content id is checked against a direct SHA-256 call over the spec's
// fields.
func TestContentIDIsTheSpecFormula(t *testing.T) {
	raw := []datahash.Hash{{1}, {2}, {3}}
	h := sha256.New()
	h.Write([]byte("0G-OBJECT-CONTENT"))
	for _, v := range []uint64{16, 150, 64} {
		h.Write(binary.BigEndian.AppendUint64(nil, v))
	}
	for _, r := range raw {
		h.Write(r[:])
	}
	var want datahash.Hash
	h.Sum(want[:0])
	if got := ContentID(16, 150, 64, raw); got != want {
		t.Fatalf("ContentID = %x, want %x", got, want)
	}
}

// Each input moves the content id, the raw hashes' order included: two
// objects of other content never share a trailer.
func TestContentIDCommitsEveryInput(t *testing.T) {
	raw := []datahash.Hash{{1}, {2}, {3}}
	base := ContentID(16, 150, 64, raw)
	if ContentID(16, 150, 64, []datahash.Hash{{1}, {2}, {3}}) != base {
		t.Fatal("ContentID differs between two calls with the same inputs")
	}
	for name, got := range map[string]datahash.Hash{
		"chunk size": ContentID(32, 150, 64, raw),
		"size":       ContentID(16, 151, 64, raw),
		"piece size": ContentID(16, 150, 128, raw),
		"a raw hash": ContentID(16, 150, 64, []datahash.Hash{{1}, {2}, {4}}),
		"the order":  ContentID(16, 150, 64, []datahash.Hash{{2}, {1}, {3}}),
		"a piece":    ContentID(16, 150, 64, raw[:2]),
	} {
		if got == base {
			t.Errorf("another %s gives the same content id", name)
		}
	}
}
