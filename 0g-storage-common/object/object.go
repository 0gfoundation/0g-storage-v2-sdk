// Package object is the format of objects bigger than one file
// (relayer-design.md §7.4). An object is stored as ordinary files, its
// pieces, plus one more ordinary file, its piece list, which names them; the
// list's data hash is the object id.
//
//	piece i    = object[i·P, min((i+1)·P, size)) ‖ trailer i
//	trailer i  = "0GPIECE1" ‖ content id ‖ u32be(i) ‖ u32be(n)
//	content id = SHA-256("0G-OBJECT-CONTENT" ‖ u64be(chunk_size) ‖ u64be(size) ‖ u64be(P) ‖ raw data hashes)
//	list       = "0GOBJ001" ‖ u64be(size) ‖ u64be(P) ‖ u32be(n) ‖ content id ‖ n × stored data hash
//
// A raw data hash is the data hash of a piece's bytes without its trailer.
// The trailer keeps two of one owner's objects that share an aligned stretch
// of P bytes from sharing a piece: one owner's identical content is one file,
// and deleting either object would erase part of the other. The layout, the
// nodes and the relayer see only files; this package does no I/O against
// them.
package object

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math/bits"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
)

const (
	// ListMagic opens a piece list.
	ListMagic = "0GOBJ001"
	// TrailerMagic opens a piece's trailer.
	TrailerMagic = "0GPIECE1"
	// ContentDomain opens what the content id hashes.
	ContentDomain = "0G-OBJECT-CONTENT"
	// TrailerSize is the trailer: its magic (8 bytes), the content id (32),
	// the piece's index (4) and the piece count (4).
	TrailerSize = 48
	// HeaderSize is the list before its pieces' data hashes: its magic (8
	// bytes), the object's size (8), P (8), the piece count (4) and the
	// content id (32).
	HeaderSize = 60
	// MaxPieces is the most pieces an object has, as an S3 object has at
	// most 10,000 parts: 40 TiB at the largest piece.
	MaxPieces = 10_000
	// MaxPieceSize is the largest piece, as the v1 S3 gateway's fragments.
	MaxPieceSize = 4 << 30
	// MaxListSize is the largest piece list.
	MaxListSize = HeaderSize + MaxPieces*datahash.Size
)

// PieceSize is the piece size P an object of chunkSize-byte chunks is cut at
// when no smaller one is asked for: the largest chunkSize × 2^k that is at
// most MaxPieceSize and leaves room for the trailer under maxFileSize, the
// layout's largest file. P also spans at least the trailer's chunks, which
// holds for any chunk size of 48 bytes or more. It is an error when none
// fits.
func PieceSize(chunkSize, maxFileSize int64) (int64, error) {
	if chunkSize <= 0 {
		return 0, fmt.Errorf("object: chunk size must be positive, got %d", chunkSize)
	}
	p := chunkSize
	for p <= MaxPieceSize/2 && p*2+TrailerSize <= maxFileSize {
		p *= 2
	}
	if p+TrailerSize > maxFileSize || checkPieceSize(p, chunkSize) != nil {
		return 0, fmt.Errorf("object: no piece size fits %d-byte chunks under the %d-byte file limit", chunkSize, maxFileSize)
	}
	return p, nil
}

// checkPieceSize refuses a piece size an object cannot be cut at. P is
// chunkSize × 2^k, at most MaxPieceSize, and spans at least the trailer's
// chunks: RFC 6962 splits a tree at the largest power of two below its leaf
// count, so only then does a full piece's tree split between its bytes and
// its trailer, and its stored root follow from its raw root. The trailer is
// one chunk at any chunk size of 48 bytes or more.
func checkPieceSize(pieceSize, chunkSize int64) error {
	switch {
	case chunkSize <= 0:
		return fmt.Errorf("object: chunk size must be positive, got %d", chunkSize)
	case pieceSize < chunkSize || pieceSize%chunkSize != 0 || bits.OnesCount64(uint64(pieceSize/chunkSize)) != 1:
		return fmt.Errorf("object: piece size %d is not the %d-byte chunk times a power of two", pieceSize, chunkSize)
	case pieceSize > MaxPieceSize:
		return fmt.Errorf("object: piece size %d exceeds %d", pieceSize, MaxPieceSize)
	case pieceSize/chunkSize < datahash.NumChunks(TrailerSize, chunkSize):
		return fmt.Errorf("object: a %d-byte piece spans fewer %d-byte chunks than its trailer", pieceSize, chunkSize)
	}
	return nil
}

// Trailer is the 48 bytes that end stored piece i of an object of n pieces
// whose content id is contentID.
func Trailer(contentID datahash.Hash, i, n int) [TrailerSize]byte {
	var t [TrailerSize]byte
	copy(t[:], TrailerMagic)
	copy(t[len(TrailerMagic):], contentID[:])
	binary.BigEndian.PutUint32(t[TrailerSize-8:], uint32(i))
	binary.BigEndian.PutUint32(t[TrailerSize-4:], uint32(n))
	return t
}

// ContentID is SHA-256 over ContentDomain, the chunk size, the object's
// size, P and the raw pieces' data hashes in order. It depends on the content
// alone, so a run over the same object computes it again, and the object
// uploaded again dedups whole.
func ContentID(chunkSize, size, pieceSize int64, raw []datahash.Hash) datahash.Hash {
	h := sha256.New()
	h.Write([]byte(ContentDomain))
	for _, v := range []int64{chunkSize, size, pieceSize} {
		h.Write(binary.BigEndian.AppendUint64(nil, uint64(v)))
	}
	for i := range raw {
		h.Write(raw[i][:])
	}
	var out datahash.Hash
	h.Sum(out[:0])
	return out
}
