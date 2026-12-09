package kvkeys

import (
	"bytes"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
)

func TestStreamIDIsTheKeccakPrefixOfCreatorAndName(t *testing.T) {
	creator := common.HexToAddress("0x00000000000000000000000000000000000000a1")
	id := StreamID(creator, "accounts")

	want := crypto.Keccak256(append(creator.Bytes(), []byte("accounts")...))[:16]
	if !bytes.Equal(id[:], want) {
		t.Fatalf("StreamID = %x, want %x", id, want)
	}
}

func TestStreamIDDiffersPerCreator(t *testing.T) {
	a := StreamID(common.HexToAddress("0xa1"), "accounts")
	b := StreamID(common.HexToAddress("0xb2"), "accounts")
	if a == b {
		t.Fatal("two creators got the same stream id for one name")
	}
}

func TestKeyHashIsTheKeccakPrefixOfTheKey(t *testing.T) {
	h := KeyHash([]byte("alice"))
	if want := crypto.Keccak256([]byte("alice"))[:16]; !bytes.Equal(h[:], want) {
		t.Fatalf("KeyHash = %x, want %x", h, want)
	}
}

func TestCacheKeyBindsTheStream(t *testing.T) {
	kh := KeyHash([]byte("alice"))
	s1 := StreamID(common.HexToAddress("0xa1"), "one")
	s2 := StreamID(common.HexToAddress("0xa1"), "two")
	if CacheKey(s1, kh) == CacheKey(s2, kh) {
		t.Fatal("one key hash in two streams gave one cache key")
	}
	if got, want := CacheKey(s1, kh), crypto.Keccak256Hash(s1[:], kh[:]); got != want {
		t.Fatalf("CacheKey = %x, want %x", got, want)
	}
}

func TestWriteKeysHashIgnoresOrder(t *testing.T) {
	s := StreamID(common.HexToAddress("0xa1"), "one")
	a, b, c := CacheKey(s, KeyHash([]byte("a"))), CacheKey(s, KeyHash([]byte("b"))), CacheKey(s, KeyHash([]byte("c")))

	in := [][32]byte{c, a, b}
	if WriteKeysHash(in) != WriteKeysHash([][32]byte{a, b, c}) {
		t.Fatal("the write-keys hash depends on the order of the keys")
	}
	if in[0] != c || in[1] != a || in[2] != b {
		t.Fatal("WriteKeysHash sorted its caller's slice")
	}
}

func TestWriteKeysHashChangesWithAnyKey(t *testing.T) {
	s := StreamID(common.HexToAddress("0xa1"), "one")
	a, b, c := CacheKey(s, KeyHash([]byte("a"))), CacheKey(s, KeyHash([]byte("b"))), CacheKey(s, KeyHash([]byte("c")))
	if WriteKeysHash([][32]byte{a, b}) == WriteKeysHash([][32]byte{a, c}) {
		t.Fatal("changing a key left the write-keys hash unchanged")
	}
	if WriteKeysHash([][32]byte{a, b}) == WriteKeysHash([][32]byte{a}) {
		t.Fatal("dropping a key left the write-keys hash unchanged")
	}
}
