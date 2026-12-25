package datahash

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite testdata/vectors.json")

// content is the deterministic file every vector hashes: byte i is i mod 251.
func content(size int64) []byte {
	b := make([]byte, size)
	for i := range b {
		b[i] = byte(i % 251)
	}
	return b
}

func sha(parts ...[]byte) Hash {
	h := sha256.New()
	for _, p := range parts {
		h.Write(p)
	}
	var out Hash
	h.Sum(out[:0])
	return out
}

// The leaf and the data hash are checked against direct SHA-256 calls, not
// against the package's own helpers.
func TestLeafAndOfAreTheSpecFormulas(t *testing.T) {
	chunk := []byte("abc")
	if got, want := Leaf(chunk), sha([]byte{0x00}, chunk); got != want {
		t.Fatalf("Leaf = %x, want SHA-256(0x00 ‖ chunk) = %x", got, want)
	}
	var root Hash
	root[0] = 7
	var cs, fs [8]byte
	binary.BigEndian.PutUint64(cs[:], 1024)
	binary.BigEndian.PutUint64(fs[:], 3000)
	if got, want := Of(1024, 3000, root), sha([]byte{0x02}, cs[:], fs[:], root[:]); got != want {
		t.Fatalf("Of = %x, want SHA-256(0x02 ‖ cs ‖ fs ‖ root) = %x", got, want)
	}
}

// The tree shape for small n, built by hand from the RFC 6962 split rule —
// independent of Root's recursion.
func TestRootMatchesHandBuiltTrees(t *testing.T) {
	l := make([]Hash, 9)
	for i := range l {
		l[i] = Leaf([]byte{byte(i)})
	}
	n := func(a, b Hash) Hash { return sha([]byte{0x01}, a[:], b[:]) }
	cases := map[int]Hash{
		0: {},
		1: l[0],
		2: n(l[0], l[1]),
		3: n(n(l[0], l[1]), l[2]),
		5: n(n(n(l[0], l[1]), n(l[2], l[3])), l[4]),
		8: n(n(n(l[0], l[1]), n(l[2], l[3])), n(n(l[4], l[5]), n(l[6], l[7]))),
		9: n(n(n(n(l[0], l[1]), n(l[2], l[3])), n(n(l[4], l[5]), n(l[6], l[7]))), l[8]),
	}
	for k, want := range cases {
		if got := Root(l[:k]); got != want {
			t.Errorf("Root of %d leaves = %x, want %x", k, got, want)
		}
	}
}

func TestComputeHashesEveryChunkAndTheShortLastOne(t *testing.T) {
	data := content(2500)
	res, err := Compute(bytes.NewReader(data), 2500, 1024)
	if err != nil {
		t.Fatal(err)
	}
	want := []Hash{Leaf(data[:1024]), Leaf(data[1024:2048]), Leaf(data[2048:])}
	if len(res.Leaves) != 3 || res.Leaves[0] != want[0] || res.Leaves[1] != want[1] || res.Leaves[2] != want[2] {
		t.Fatalf("leaves = %x, want %x", res.Leaves, want)
	}
	if res.DataHash != Of(1024, 2500, Root(want)) {
		t.Fatalf("data hash does not commit the leaves, chunk size and file size")
	}
}

func TestComputeRefusesAReaderOfAnotherLength(t *testing.T) {
	if _, err := Compute(bytes.NewReader(content(100)), 200, 64); err == nil {
		t.Fatal("Compute accepted a reader shorter than the declared size")
	}
	if _, err := Compute(bytes.NewReader(content(300)), 200, 64); err == nil {
		t.Fatal("Compute accepted a reader longer than the declared size")
	}
}

func TestVerify(t *testing.T) {
	data := content(3000)
	res, err := Compute(bytes.NewReader(data), 3000, 1024)
	if err != nil {
		t.Fatal(err)
	}
	packed := Pack(res.Leaves)
	if leaves, err := Verify(res.DataHash[:], 1024, 3000, packed); err != nil || len(leaves) != 3 {
		t.Fatalf("Verify of an honest list = %d leaves, %v; want 3, nil", len(leaves), err)
	}
	if _, err := Verify(res.DataHash[:], 1024, 3000, packed[:64]); err == nil {
		t.Error("Verify accepted a list one chunk short")
	}
	if _, err := Verify(res.DataHash[:], 1024, 3000, append(packed[:len(packed):len(packed)], 1)); err == nil {
		t.Error("Verify accepted a list that is not a multiple of 32 bytes")
	}
	tampered := append([]byte(nil), packed...)
	tampered[40] ^= 1
	if _, err := Verify(res.DataHash[:], 1024, 3000, tampered); err == nil {
		t.Error("Verify accepted a list whose root does not produce the data hash")
	}
	if _, err := Verify(res.DataHash[:16], 1024, 3000, packed); err == nil {
		t.Error("Verify accepted a 16-byte data hash")
	}
}

func TestEmptyFile(t *testing.T) {
	res, err := Compute(bytes.NewReader(nil), 0, 1024)
	if err != nil || len(res.Leaves) != 0 || res.DataHash != Of(1024, 0, Hash{}) {
		t.Fatalf("empty file = %+v, %v; want no leaves and Of(cs, 0, zero root)", res, err)
	}
	if _, err := Verify(res.DataHash[:], 1024, 0, nil); err != nil {
		t.Fatalf("Verify of an empty file's empty list: %v", err)
	}
}

type vector struct {
	ChunkSize int64    `json:"chunk_size"`
	FileSize  int64    `json:"file_size"`
	Leaves    []string `json:"leaves"`
	DataHash  string   `json:"data_hash"`
}

// The vectors are the cross-language contract: the Rust node's tests consume
// the same file. They are regenerated only with -update, and a change to the
// hash shows up here as a diff.
func TestVectorsFileIsCurrent(t *testing.T) {
	var got []vector
	for _, c := range []struct{ cs, fs int64 }{
		{1024, 0}, {1024, 1}, {1024, 1024}, {1024, 1500},
		{1024, 2048}, {1024, 3 * 1024}, {1024, 5*1024 - 7}, {1024, 8 * 1024}, {1024, 9 * 1024},
	} {
		res, err := Compute(bytes.NewReader(content(c.fs)), c.fs, c.cs)
		if err != nil {
			t.Fatal(err)
		}
		v := vector{ChunkSize: c.cs, FileSize: c.fs, DataHash: hex.EncodeToString(res.DataHash[:])}
		v.Leaves = []string{} // an array even for the empty file
		for _, l := range res.Leaves {
			v.Leaves = append(v.Leaves, hex.EncodeToString(l[:]))
		}
		got = append(got, v)
	}
	path := filepath.Join("testdata", "vectors.json")
	b, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if *update {
		if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run: go test ./datahash/ -run TestVectorsFileIsCurrent -update)", err)
	}
	if strings.TrimSpace(string(want)) != strings.TrimSpace(string(b)) {
		t.Fatal("testdata/vectors.json is stale: the hash changed, or the file was edited by hand")
	}
}

// A list that collapses a complete subtree into its inner node has the same
// root, and so the same data hash, as the true list: Verify's leaves are
// already hashed, so nothing tells an inner node from a leaf. Only the count
// check refuses it, and it must, or a file is stored with fewer chunk hashes
// than chunks.
func TestVerifyRefusesCollapsedSubtrees(t *testing.T) {
	for _, size := range []int64{2048, 3000, 5*1024 - 7, 9 * 1024} {
		data := bytes.Repeat([]byte{0x5c}, int(size))
		res, err := Compute(bytes.NewReader(data), size, 1024)
		if err != nil {
			t.Fatal(err)
		}
		l := res.Leaves
		var collapsed []Hash
		switch len(l) {
		case 2:
			collapsed = []Hash{node(l[0], l[1])}
		case 3:
			collapsed = []Hash{node(l[0], l[1]), l[2]}
		case 5:
			collapsed = []Hash{node(node(l[0], l[1]), node(l[2], l[3])), l[4]}
		default:
			collapsed = []Hash{Root(l)}
		}
		if Root(collapsed) != Root(l) {
			t.Fatalf("size %d: the collapsed list does not share the root; the test proves nothing", size)
		}
		if _, err := Verify(res.DataHash[:], 1024, size, Pack(collapsed)); err == nil {
			t.Errorf("size %d: Verify accepted %d chunk hashes for %d chunks", size, len(collapsed), len(l))
		}
	}
}

// A negative file size or a non-positive chunk size names no file. Verify
// must refuse them as Compute does: with no chunks, the data hash of the empty
// root would otherwise match, and a negative size would reach the registry.
func TestVerifyRefusesBadSizes(t *testing.T) {
	for _, c := range []struct{ chunkSize, fileSize int64 }{{1024, -1}, {1024, -10 << 30}, {0, 0}, {-1, 0}, {0, 100}} {
		dh := Of(c.chunkSize, c.fileSize, Hash{})
		if _, err := Verify(dh[:], c.chunkSize, c.fileSize, nil); err == nil {
			t.Errorf("Verify(chunk %d, file %d) accepted the data hash of no chunks", c.chunkSize, c.fileSize)
		}
	}
}

func TestComputeRefusesBadArguments(t *testing.T) {
	for _, c := range []struct{ size, chunkSize int64 }{{10, 0}, {10, -1}, {-1, 1024}} {
		if _, err := Compute(bytes.NewReader(make([]byte, 10)), c.size, c.chunkSize); err == nil {
			t.Errorf("Compute(size %d, chunk %d) accepted it", c.size, c.chunkSize)
		}
	}
}

// Other implementations (the Rust node) decode the vectors with a typed list:
// every vector's leaves must be a JSON array, the empty file's included.
func TestVectorsLeavesAreArrays(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "vectors.json"))
	if err != nil {
		t.Fatal(err)
	}
	var raw []map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	for i, v := range raw {
		if l := bytes.TrimSpace(v["leaves"]); len(l) == 0 || l[0] != '[' {
			t.Errorf("vector %d: leaves = %s, want a JSON array", i, l)
		}
	}
}

// F-03: a Hasher fed a file's bytes in any split, single bytes, chunk-sized
// writes and writes straddling chunk boundaries alike, gives Compute's leaves
// and data hash; an empty input gives the empty file's.
func TestHasherMatchesComputeInAnySplit(t *testing.T) {
	for _, c := range []struct{ fs, cs int64 }{{0, 64}, {1, 64}, {63, 64}, {64, 64}, {65, 64}, {1000, 64}, {2500, 1024}} {
		data := content(c.fs)
		want, err := Compute(bytes.NewReader(data), c.fs, c.cs)
		if err != nil {
			t.Fatal(err)
		}
		for _, split := range []int{1, 7, 63, 64, 65, 200, 1 << 20} {
			h, err := NewHasher(c.cs)
			if err != nil {
				t.Fatal(err)
			}
			for rest := data; len(rest) > 0; {
				p := rest[:min(split, len(rest))]
				if n, err := h.Write(p); n != len(p) || err != nil {
					t.Fatalf("Write of %d bytes = %d, %v", len(p), n, err)
				}
				rest = rest[len(p):]
			}
			got := h.Sum()
			if got.DataHash != want.DataHash || !slices.Equal(got.Leaves, want.Leaves) {
				t.Errorf("%d bytes at chunk size %d written %d at a time: %x with %d leaves; Compute gives %x with %d",
					c.fs, c.cs, split, got.DataHash, len(got.Leaves), want.DataHash, len(want.Leaves))
			}
			if again := h.Sum(); again.DataHash != got.DataHash {
				t.Errorf("a second Sum gives %x, the first %x", again.DataHash, got.DataHash)
			}
		}
	}
	h, err := NewHasher(1024)
	if err != nil {
		t.Fatal(err)
	}
	if got := h.Sum(); len(got.Leaves) != 0 || got.DataHash != Of(1024, 0, Hash{}) {
		t.Fatalf("an empty Hasher's Sum = %+v; want no leaves and the empty file's hash", got)
	}
	for _, cs := range []int64{0, -1} {
		if _, err := NewHasher(cs); err == nil {
			t.Errorf("NewHasher(%d) accepted a non-positive chunk size", cs)
		}
	}
}
