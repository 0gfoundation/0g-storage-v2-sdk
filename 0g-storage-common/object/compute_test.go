package object

import (
	"bytes"
	"io"
	"slices"
	"testing"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
)

// content is the deterministic object the tests and vectors hash: byte i is
// i mod 251, as datahash's vectors are.
func content(size int64) []byte {
	b := make([]byte, size)
	for i := range b {
		b[i] = byte(i % 251)
	}
	return b
}

// reference is what Compute must yield, the slow way: every piece in memory
// with its trailer, each hashed whole by datahash.Compute.
func reference(t *testing.T, data []byte, chunkSize, pieceSize int64) Result {
	t.Helper()
	hash := func(b []byte) datahash.Hash {
		res, err := datahash.Compute(bytes.NewReader(b), int64(len(b)), chunkSize)
		if err != nil {
			t.Fatal(err)
		}
		return res.DataHash
	}
	size := int64(len(data))
	n := int((size + pieceSize - 1) / pieceSize)
	piece := func(i int) []byte { return data[int64(i)*pieceSize : min(int64(i+1)*pieceSize, size)] }
	var res Result
	for i := range n {
		res.Raw = append(res.Raw, hash(piece(i)))
	}
	res.List = List{Size: size, PieceSize: pieceSize, ContentID: ContentID(chunkSize, size, pieceSize, res.Raw)}
	for i := range n {
		tr := Trailer(res.List.ContentID, i, n)
		res.List.Pieces = append(res.List.Pieces, hash(append(bytes.Clone(piece(i)), tr[:]...)))
	}
	res.ID = hash(res.List.Encode())
	return res
}

// One pass yields what hashing every stored piece whole does: with the
// trailer one chunk (64-byte chunks and larger), two chunks or three, and
// with the last piece one byte, partial, a whole number of chunks or full.
func TestComputeAgreesWithHashingEveryPieceWhole(t *testing.T) {
	for _, g := range []struct{ chunkSize, pieceSize int64 }{{16, 64}, {32, 64}, {16, 256}, {64, 256}, {1024, 4096}} {
		cs, p := g.chunkSize, g.pieceSize
		for _, size := range []int64{0, 1, cs - 1, cs, p - cs, p - 1, p, p + 1, 2*p + 2*cs, 2*p + cs/2, 3*p - 1, 3 * p} {
			data := content(size)
			got, err := Compute(bytes.NewReader(data), size, cs, p)
			if err != nil {
				t.Fatalf("chunks of %d, pieces of %d, %d bytes: %v", cs, p, size, err)
			}
			want := reference(t, data, cs, p)
			if got.ID != want.ID || !slices.Equal(got.Raw, want.Raw) || !slices.Equal(got.List.Pieces, want.List.Pieces) ||
				got.List.ContentID != want.List.ContentID || got.List.Size != size || got.List.PieceSize != p {
				t.Errorf("chunks of %d, pieces of %d, %d bytes: Compute = %+v, hashing each piece whole = %+v", cs, p, size, got, want)
			}
		}
	}
}

func TestComputeRefusesAReaderOfAnotherLength(t *testing.T) {
	if _, err := Compute(bytes.NewReader(content(100)), 200, 16, 64); err == nil {
		t.Error("Compute accepted a reader shorter than the declared size")
	}
	if _, err := Compute(bytes.NewReader(content(300)), 200, 16, 64); err == nil {
		t.Error("Compute accepted a reader longer than the declared size")
	}
}

// What the format cannot cut is refused before a byte is read.
func TestComputeRefusesBadArguments(t *testing.T) {
	for _, c := range []struct {
		name                       string
		size, chunkSize, pieceSize int64
	}{
		{"a negative size", -1, 16, 64},
		{"no chunk size", 100, 0, 64},
		{"a piece not a whole number of chunks", 100, 16, 72},
		{"a piece of three chunks", 100, 16, 48},
		{"a piece shorter than its trailer", 100, 16, 32},
		{"a piece over 4 GiB", 100, 1 << 20, 8 << 30},
		{"more than 10,000 pieces", 10_001 * 64, 16, 64},
	} {
		if _, err := Compute(readNever{t}, c.size, c.chunkSize, c.pieceSize); err == nil {
			t.Errorf("%s: Compute(size %d, chunks of %d, pieces of %d) accepted it", c.name, c.size, c.chunkSize, c.pieceSize)
		}
	}
}

// The cap takes its bound: an object of exactly MaxPieces pieces is cut.
func TestComputeCutsAsManyAsMaxPieces(t *testing.T) {
	size := int64(MaxPieces * 64)
	res, err := Compute(bytes.NewReader(content(size)), size, 64, 64)
	if err != nil || len(res.List.Pieces) != MaxPieces {
		t.Fatalf("Compute(%d bytes in 64-byte pieces) = %d pieces, %v; want %d", size, len(res.List.Pieces), err, MaxPieces)
	}
}

// readNever fails the test when read.
type readNever struct{ t *testing.T }

func (r readNever) Read([]byte) (int, error) {
	r.t.Error("Compute read the object before refusing its arguments")
	return 0, io.EOF
}

// The tree folds 2^k leaves into what datahash.Root makes of them.
func TestPerfectTreeIsTheRootOfItsLeaves(t *testing.T) {
	for _, k := range []int{1, 2, 4, 8, 64} {
		var tree perfectTree
		ls := hashes(k)
		for i, l := range ls {
			if got := tree.add(l); got != int64(i+1) {
				t.Fatalf("%d leaves: add returned %d after leaf %d", k, got, i)
			}
		}
		if got := tree.root(); got != datahash.Root(ls) {
			t.Errorf("%d leaves: root %x, want datahash.Root's %x", k, got, datahash.Root(ls))
		}
	}
}

func TestLeavesCutAtTheChunkSize(t *testing.T) {
	b := content(40)
	want := []datahash.Hash{datahash.Leaf(b[:16]), datahash.Leaf(b[16:32]), datahash.Leaf(b[32:])}
	if got := leaves(b, 16); !slices.Equal(got, want) {
		t.Errorf("leaves of 40 bytes at 16 = %x, want %x", got, want)
	}
	if got := leaves(nil, 16); len(got) != 0 {
		t.Errorf("leaves of nothing = %x, want none", got)
	}
}
