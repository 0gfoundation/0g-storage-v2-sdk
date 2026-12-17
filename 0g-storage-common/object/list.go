package object

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
)

// ErrNotObject is a file that is not a piece list: a reader refuses it, and
// never reads it as an object. Decode and CheckListSize wrap it with the
// reason.
var ErrNotObject = errors.New("object: not an object")

// List is an object's piece list.
type List struct {
	Size      int64 // the object's
	PieceSize int64 // P
	ContentID datahash.Hash
	// Pieces are the stored pieces' data hashes, in order.
	Pieces []datahash.Hash
}

// Encode is the list as it is stored.
func (l List) Encode() []byte {
	b := make([]byte, 0, HeaderSize+len(l.Pieces)*datahash.Size)
	b = append(b, ListMagic...)
	b = binary.BigEndian.AppendUint64(b, uint64(l.Size))
	b = binary.BigEndian.AppendUint64(b, uint64(l.PieceSize))
	b = binary.BigEndian.AppendUint32(b, uint32(len(l.Pieces)))
	b = append(b, l.ContentID[:]...)
	return append(b, datahash.Pack(l.Pieces)...)
}

// ID is the object id of an encoded piece list: its data hash as a file of
// chunkSize-byte chunks, the leaves taken over list in place. It hashes any
// bytes, a list or not.
func ID(list []byte, chunkSize int64) datahash.Hash {
	return datahash.Of(chunkSize, int64(len(list)), datahash.Root(leaves(list, chunkSize)))
}

// PieceIndex is the index of the first piece whose stored data hash is h,
// and false when l names no such piece.
func (l List) PieceIndex(h datahash.Hash) (int, bool) {
	for i, p := range l.Pieces {
		if p == h {
			return i, true
		}
	}
	return 0, false
}

// TrailerLeaf is the stored last leaf of piece i, an aligned piece of
// chunkSize-byte chunks: a piece whose raw size is a chunk multiple ends with
// Trailer(l.ContentID, i, len(l.Pieces)) starting a chunk, so its last chunk
// is the trailer's last, the whole trailer at chunks of 48 bytes or more
// (private-reads-design.md §6.3, step 4).
func (l List) TrailerLeaf(i int, chunkSize int64) datahash.Hash {
	tr := Trailer(l.ContentID, i, len(l.Pieces))
	return datahash.Leaf(tr[(TrailerSize-1)/chunkSize*chunkSize:])
}

// CheckListSize refuses a file too large to be a piece list, before it is
// read.
func CheckListSize(fileSize int64) error {
	if fileSize > MaxListSize {
		return notObject("a %d-byte file, larger than any list (%d bytes)", fileSize, MaxListSize)
	}
	return nil
}

// Decode reads a piece list. It refuses as not an object a file larger than
// any list, and a list whose magic differs, whose length is not 60 + 32n,
// whose P is 0 or above MaxPieceSize, or whose n is not ceil(size / P) or
// exceeds MaxPieces. Bounding P and n bounds the size, so every size and
// offset of the object fits an int64.
func Decode(b []byte) (List, error) {
	if err := CheckListSize(int64(len(b))); err != nil {
		return List{}, err
	}
	if len(b) < HeaderSize {
		return List{}, notObject("%d bytes, shorter than the %d-byte header", len(b), HeaderSize)
	}
	if string(b[:len(ListMagic)]) != ListMagic {
		return List{}, notObject("the magic is not %s", ListMagic)
	}
	size := binary.BigEndian.Uint64(b[8:16])
	p := binary.BigEndian.Uint64(b[16:24])
	n := int(binary.BigEndian.Uint32(b[24:28]))
	if n > MaxPieces {
		return List{}, notObject("n = %d, more than %d pieces", n, MaxPieces)
	}
	if want := HeaderSize + n*datahash.Size; len(b) != want {
		return List{}, notObject("%d bytes for n = %d, want %d", len(b), n, want)
	}
	if p == 0 {
		return List{}, notObject("piece size 0")
	}
	if p > MaxPieceSize {
		return List{}, notObject("piece size %d, more than %d", p, MaxPieceSize)
	}
	if want := numPieces(size, p); uint64(n) != want {
		return List{}, notObject("n = %d for %d bytes in %d-byte pieces, want %d", n, size, p, want)
	}
	l := List{Size: int64(size), PieceSize: int64(p), Pieces: make([]datahash.Hash, n)}
	copy(l.ContentID[:], b[28:HeaderSize])
	for i := range l.Pieces {
		copy(l.Pieces[i][:], b[HeaderSize+i*datahash.Size:])
	}
	return l, nil
}

// numPieces is ceil(size / pieceSize); zero for an empty object.
func numPieces(size, pieceSize uint64) uint64 {
	n := size / pieceSize
	if size%pieceSize != 0 {
		n++
	}
	return n
}

func notObject(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrNotObject, fmt.Sprintf(format, a...))
}
