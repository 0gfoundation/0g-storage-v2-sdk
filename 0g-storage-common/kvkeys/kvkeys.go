// Package kvkeys derives the identifiers the transactional KV shares between
// the layout and its instances (transactional-kv-design.md §2, §4.4): stream
// ids, key hashes, the per-stream cache keys the conflict check uses, and the
// write-keys hash an instance checks a record against.
package kvkeys

import (
	"bytes"
	"slices"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
)

// StreamID is a stream's id: the first 16 bytes of keccak256(creator ‖ name),
// so two creators never collide and a name cannot be squatted.
func StreamID(creator common.Address, name string) [16]byte {
	var id [16]byte
	copy(id[:], crypto.Keccak256(creator.Bytes(), []byte(name)))
	return id
}

// KeyHash is a key's 16-byte hash, what a commit declares in its read set and
// write keys.
func KeyHash(key []byte) [16]byte {
	var h [16]byte
	copy(h[:], crypto.Keccak256(key))
	return h
}

// CacheKey is the conflict cache's key for a key hash in a stream. The layout
// derives it, so a caller can only reach the entries of streams it names.
func CacheKey(stream, keyHash [16]byte) [32]byte {
	return crypto.Keccak256Hash(stream[:], keyHash[:])
}

// WriteKeysHash is keccak256 of the sorted cache keys a commit writes. It
// sorts a copy, so the caller's slice keeps its order.
func WriteKeysHash(keys [][32]byte) [32]byte {
	sorted := slices.Clone(keys)
	slices.SortFunc(sorted, func(a, b [32]byte) int { return bytes.Compare(a[:], b[:]) })
	buf := make([]byte, 0, 32*len(sorted))
	for _, k := range sorted {
		buf = append(buf, k[:]...)
	}
	return crypto.Keccak256Hash(buf)
}
