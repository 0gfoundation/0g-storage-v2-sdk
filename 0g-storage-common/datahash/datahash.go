// Package datahash computes a file's data hash: a domain-separated Merkle root
// over its chunks (spec data-hash-download-design.md §2). A user downloads by
// it alone, and every chunk is verifiable on arrival against its leaf.
//
//	leaf_i    = SHA-256(0x00 ‖ chunk_i)
//	node(a,b) = SHA-256(0x01 ‖ a ‖ b)
//	root      = MTH(leaves)  — RFC 6962 §2.1; 32 zero bytes for no leaves
//	data_hash = SHA-256(0x02 ‖ u64be(chunk_size) ‖ u64be(file_size) ‖ root)
//
// The domain bytes keep a leaf from passing for an inner node; committing the
// chunk size and the file size makes the identifier unambiguous.
package datahash

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
)

// Size is the length of every hash in this package.
const Size = sha256.Size

// Hash is a leaf, an inner node, a root or a data hash.
type Hash [Size]byte

const (
	leafPrefix byte = 0x00
	nodePrefix byte = 0x01
	rootPrefix byte = 0x02
)

// Leaf returns SHA-256(0x00 ‖ chunk).
func Leaf(chunk []byte) Hash {
	h := sha256.New()
	h.Write([]byte{leafPrefix})
	h.Write(chunk)
	var out Hash
	h.Sum(out[:0])
	return out
}

func node(a, b Hash) Hash {
	var buf [1 + 2*Size]byte
	buf[0] = nodePrefix
	copy(buf[1:], a[:])
	copy(buf[1+Size:], b[:])
	return sha256.Sum256(buf[:])
}

// Root returns the RFC 6962 Merkle tree hash of leaves: the tree splits at the
// largest power of two below n, so an odd count needs no padding. No leaves
// give 32 zero bytes; one leaf is its own root.
func Root(leaves []Hash) Hash {
	switch len(leaves) {
	case 0:
		return Hash{}
	case 1:
		return leaves[0]
	}
	k := 1
	for k<<1 < len(leaves) {
		k <<= 1
	}
	return node(Root(leaves[:k]), Root(leaves[k:]))
}

// Of returns the data hash: SHA-256(0x02 ‖ chunk_size ‖ file_size ‖ root).
func Of(chunkSize, fileSize int64, root Hash) Hash {
	var buf [1 + 8 + 8 + Size]byte
	buf[0] = rootPrefix
	binary.BigEndian.PutUint64(buf[1:9], uint64(chunkSize))
	binary.BigEndian.PutUint64(buf[9:17], uint64(fileSize))
	copy(buf[17:], root[:])
	return sha256.Sum256(buf[:])
}

// NumChunks is ceil(fileSize / chunkSize); zero for an empty file.
func NumChunks(fileSize, chunkSize int64) int64 {
	if fileSize <= 0 || chunkSize <= 0 {
		return 0
	}
	n := fileSize / chunkSize
	if fileSize%chunkSize != 0 {
		n++
	}
	return n
}

// Result is a file's data hash and the leaves it commits to, in chunk order.
type Result struct {
	DataHash Hash
	Leaves   []Hash
}

// Compute reads exactly size bytes from r, cut into chunks of chunkSize (the
// last possibly shorter), and returns their leaves and the data hash. A reader
// that yields fewer or more bytes than size is an error: the declared size is
// what is billed, and a hash of other bytes would name another file.
func Compute(r io.Reader, size, chunkSize int64) (Result, error) {
	if chunkSize <= 0 {
		return Result{}, fmt.Errorf("datahash: chunk size must be positive, got %d", chunkSize)
	}
	if size < 0 {
		return Result{}, fmt.Errorf("datahash: file size must be non-negative, got %d", size)
	}
	leaves := make([]Hash, 0, NumChunks(size, chunkSize))
	buf := make([]byte, chunkSize)
	for read := int64(0); read < size; {
		want := min(chunkSize, size-read)
		if _, err := io.ReadFull(r, buf[:want]); err != nil {
			return Result{}, fmt.Errorf("datahash: reader yielded %d bytes, want declared size %d: %w", read, size, err)
		}
		leaves = append(leaves, Leaf(buf[:want]))
		read += want
	}
	if extra, _ := io.CopyN(io.Discard, r, 1); extra > 0 {
		return Result{}, fmt.Errorf("datahash: reader yields more than the declared size %d", size)
	}
	return Result{DataHash: Of(chunkSize, size, Root(leaves)), Leaves: leaves}, nil
}

// Pack concatenates leaves, 32 bytes each — the wire and storage form.
func Pack(leaves []Hash) []byte {
	out := make([]byte, 0, len(leaves)*Size)
	for i := range leaves {
		out = append(out, leaves[i][:]...)
	}
	return out
}

// Unpack splits a packed list back into leaves.
func Unpack(b []byte) ([]Hash, error) {
	if len(b)%Size != 0 {
		return nil, fmt.Errorf("datahash: chunk hash list is %d bytes, not a multiple of %d", len(b), Size)
	}
	out := make([]Hash, len(b)/Size)
	for i := range out {
		copy(out[i][:], b[i*Size:])
	}
	return out, nil
}

// Verify checks that packed holds exactly one leaf per chunk of a fileSize-byte
// file cut at chunkSize, and that those leaves produce dataHash. It returns the
// leaves, so a caller can check each chunk against its own. A non-positive
// chunk size or a negative file size names no file and is refused.
func Verify(dataHash []byte, chunkSize, fileSize int64, packed []byte) ([]Hash, error) {
	if len(dataHash) != Size {
		return nil, fmt.Errorf("datahash: data hash is %d bytes, want %d", len(dataHash), Size)
	}
	if chunkSize <= 0 {
		return nil, fmt.Errorf("datahash: chunk size must be positive, got %d", chunkSize)
	}
	if fileSize < 0 {
		return nil, fmt.Errorf("datahash: file size must be non-negative, got %d", fileSize)
	}
	leaves, err := Unpack(packed)
	if err != nil {
		return nil, err
	}
	if want := NumChunks(fileSize, chunkSize); int64(len(leaves)) != want {
		return nil, fmt.Errorf("datahash: %d chunk hashes for a %d-byte file of %d-byte chunks, want %d", len(leaves), fileSize, chunkSize, want)
	}
	if got := Of(chunkSize, fileSize, Root(leaves)); !bytes.Equal(got[:], dataHash) {
		return nil, fmt.Errorf("datahash: the chunk hashes produce %x, not the data hash %x", got, dataHash)
	}
	return leaves, nil
}
