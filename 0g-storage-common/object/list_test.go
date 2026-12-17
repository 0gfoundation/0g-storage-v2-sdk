package object

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
)

// header is a list's first 60 bytes, built by hand.
func header(magic string, size, pieceSize uint64, n uint32, contentID datahash.Hash) []byte {
	b := []byte(magic)
	b = binary.BigEndian.AppendUint64(b, size)
	b = binary.BigEndian.AppendUint64(b, pieceSize)
	b = binary.BigEndian.AppendUint32(b, n)
	return append(b, contentID[:]...)
}

// hashes are n distinct stand-ins for pieces' data hashes.
func hashes(n int) []datahash.Hash {
	out := make([]datahash.Hash, n)
	for i := range out {
		out[i] = datahash.Leaf([]byte{byte(i), byte(i >> 8)})
	}
	return out
}

func withPieces(b []byte, pieces []datahash.Hash) []byte {
	return append(bytes.Clone(b), datahash.Pack(pieces)...)
}

var testContentID = datahash.Hash{0xc0, 0x17}

func TestEncodeIsTheSpecLayout(t *testing.T) {
	pieces := hashes(3)
	want := withPieces(header("0GOBJ001", 150, 64, 3, testContentID), pieces)
	if got := (List{Size: 150, PieceSize: 64, ContentID: testContentID, Pieces: pieces}).Encode(); !bytes.Equal(got, want) {
		t.Fatalf("Encode = %x, want %x", got, want)
	}
}

func TestDecodeReadsWhatEncodeWrote(t *testing.T) {
	for _, l := range []List{
		{Size: 0, PieceSize: 64, ContentID: testContentID},
		{Size: 1, PieceSize: 64, ContentID: testContentID, Pieces: hashes(1)},
		{Size: 150, PieceSize: 64, ContentID: testContentID, Pieces: hashes(3)},
		{Size: MaxPieces * MaxPieceSize, PieceSize: MaxPieceSize, ContentID: testContentID, Pieces: hashes(MaxPieces)},
	} {
		got, err := Decode(l.Encode())
		if err != nil || got.Size != l.Size || got.PieceSize != l.PieceSize || got.ContentID != l.ContentID || !slices.Equal(got.Pieces, l.Pieces) {
			t.Errorf("Decode(Encode(%d bytes in %d pieces)) = %d bytes in %d pieces, %v", l.Size, len(l.Pieces), got.Size, len(got.Pieces), err)
		}
	}
}

// Each refusal is ErrNotObject wrapped with its reason. A list of 10,001
// pieces is longer than any list, so that refusal is met only by a header
// that claims them.
func TestDecodeRefusesWhatIsNotAList(t *testing.T) {
	valid := withPieces(header("0GOBJ001", 150, 64, 3, testContentID), hashes(3))
	for _, c := range []struct {
		name, reason string
		list         []byte
	}{
		{"larger than any list", "a 320061-byte file, larger than any list (320060 bytes)", make([]byte, MaxListSize+1)},
		{"shorter than the header", "59 bytes, shorter than the 60-byte header", valid[:59]},
		{"another magic", "the magic is not 0GOBJ001", withPieces(header("0GOBJ002", 150, 64, 3, testContentID), hashes(3))},
		{"too many pieces", "n = 10001, more than 10000 pieces", header("0GOBJ001", 10001*64, 64, 10001, testContentID)},
		{"a hash short", "124 bytes for n = 3, want 156", valid[:len(valid)-32]},
		{"a byte long", "157 bytes for n = 3, want 156", append(bytes.Clone(valid), 0)},
		{"no piece size", "piece size 0", withPieces(header("0GOBJ001", 150, 0, 3, testContentID), hashes(3))},
		{"pieces over 4 GiB", "piece size 4294967297, more than 4294967296", withPieces(header("0GOBJ001", 150, 4<<30+1, 3, testContentID), hashes(3))},
		{"too few pieces", "n = 2 for 150 bytes in 64-byte pieces, want 3", withPieces(header("0GOBJ001", 150, 64, 2, testContentID), hashes(2))},
		{"too many for the size", "n = 4 for 150 bytes in 64-byte pieces, want 3", withPieces(header("0GOBJ001", 150, 64, 4, testContentID), hashes(4))},
		{"an empty object with a piece", "n = 1 for 0 bytes in 64-byte pieces, want 0", withPieces(header("0GOBJ001", 0, 64, 1, testContentID), hashes(1))},
		{"the widest size", "n = 3 for 18446744073709551615 bytes in 4294967296-byte pieces, want 4294967296", withPieces(header("0GOBJ001", ^uint64(0), 4<<30, 3, testContentID), hashes(3))},
	} {
		_, err := Decode(c.list)
		if !errors.Is(err, ErrNotObject) || err.Error() != "object: not an object: "+c.reason {
			t.Errorf("%s: Decode = %v, want ErrNotObject: %s", c.name, err, c.reason)
		}
	}
}

// A reader refuses a file too large to be a list before reading it.
func TestCheckListSize(t *testing.T) {
	if err := CheckListSize(MaxListSize); err != nil {
		t.Errorf("CheckListSize(%d) = %v, want nil", MaxListSize, err)
	}
	if err := CheckListSize(MaxListSize + 1); !errors.Is(err, ErrNotObject) {
		t.Errorf("CheckListSize(%d) = %v, want ErrNotObject", MaxListSize+1, err)
	}
}

// trailerBytes is piece i's trailer in list l.
func trailerBytes(l List, i int) []byte {
	tr := Trailer(l.ContentID, i, len(l.Pieces))
	return tr[:]
}

// An object's list names its pieces, and each aligned piece's stored last
// leaf is its trailer's: what the layout checks a claimed piece against
// (private-reads-design.md §6.3).
func TestListLocatesPiecesAndTheirTrailers(t *testing.T) {
	for _, c := range []struct{ chunk, piece int64 }{{256, 512}, {16, 64}} { // at 16 the trailer spans three chunks
		t.Run(fmt.Sprint(c.chunk), func(t *testing.T) { checkListLocates(t, c.chunk, c.piece) })
	}
}

func checkListLocates(t *testing.T, chunk, piece int64) {
	data := make([]byte, 2*piece+17)
	for i := range data {
		data[i] = byte(i * 7)
	}
	res, err := Compute(bytes.NewReader(data), int64(len(data)), chunk, piece) // 3 pieces: piece, piece, 17
	if err != nil {
		t.Fatal(err)
	}
	if got := ID(res.List.Encode(), chunk); got != res.ID {
		t.Fatalf("ID = %x, want Compute's %x", got, res.ID)
	}
	for i, h := range res.List.Pieces {
		if j, ok := res.List.PieceIndex(h); !ok || j != i {
			t.Errorf("PieceIndex(piece %d) = %d, %v", i, j, ok)
		}
	}
	if _, ok := res.List.PieceIndex(datahash.Hash{1}); ok {
		t.Error("PieceIndex of a hash the list does not name = found")
	}
	for i := range 2 { // the aligned pieces: their stored bytes end with the trailer in a chunk of its own
		stored := append(bytes.Clone(data[int64(i)*piece:int64(i+1)*piece]), trailerBytes(res.List, i)...)
		sr, err := datahash.Compute(bytes.NewReader(stored), int64(len(stored)), chunk)
		if err != nil || sr.DataHash != res.List.Pieces[i] {
			t.Fatalf("piece %d's stored bytes hash to %x (%v), want the list's %x", i, sr.DataHash, err, res.List.Pieces[i])
		}
		if got, last := res.List.TrailerLeaf(i, chunk), sr.Leaves[len(sr.Leaves)-1]; got != last {
			t.Errorf("TrailerLeaf(%d) = %x, want the stored last leaf %x", i, got, last)
		}
	}
}

// A list naming one hash twice locates the first.
func TestPieceIndexTakesTheFirstOfRepeatedPieces(t *testing.T) {
	pieces := hashes(4)
	pieces[3] = pieces[1]
	if i, ok := (List{Pieces: pieces}).PieceIndex(pieces[1]); !ok || i != 1 {
		t.Errorf("PieceIndex of a repeated piece = %d, %v; want 1", i, ok)
	}
}

// ID hashes any bytes, a list or not, as a file: the relayer takes a list's
// hash before decoding it.
func TestIDOfAnyBytesIsTheirDataHash(t *testing.T) {
	b := make([]byte, HeaderSize-1)
	for i := range b {
		b[i] = byte(i)
	}
	want, err := datahash.Compute(bytes.NewReader(b), int64(len(b)), 16)
	if err != nil {
		t.Fatal(err)
	}
	if got := ID(b, 16); got != want.DataHash {
		t.Errorf("ID of %d bytes = %x, want their data hash %x", len(b), got, want.DataHash)
	}
}
