package transfer

import (
	"bytes"
	"encoding/hex"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
)

func TestNumChunks(t *testing.T) {
	const chunkSize = 1024

	cases := []struct {
		name      string
		fileSize  int64
		chunkSize int64
		want      int
		wantErr   bool
	}{
		{"empty file", 0, chunkSize, 0, false},
		{"one byte", 1, chunkSize, 1, false},
		{"chunkSize-1", chunkSize - 1, chunkSize, 1, false},
		{"chunkSize exact", chunkSize, chunkSize, 1, false},
		{"chunkSize+1", chunkSize + 1, chunkSize, 2, false},
		{"3*chunkSize", 3 * chunkSize, chunkSize, 3, false},
		{"zero chunk size", 100, 0, 0, true},
		{"negative chunk size", 100, -1, 0, true},
		{"negative file size", -1, chunkSize, 0, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NumChunks(tc.fileSize, tc.chunkSize)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("NumChunks(%d, %d) = %d, nil; want error", tc.fileSize, tc.chunkSize, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("NumChunks(%d, %d) unexpected error: %v", tc.fileSize, tc.chunkSize, err)
			}
			if got != tc.want {
				t.Fatalf("NumChunks(%d, %d) = %d; want %d", tc.fileSize, tc.chunkSize, got, tc.want)
			}
		})
	}
}

func TestManifestSaveLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "manifest.json")

	m := Manifest{
		ChunkSize: 1024,
		FileSize:  3 * 1024,
	}

	data := bytes.Repeat([]byte{0x5a}, 3*1024)
	sum, err := datahash.Compute(bytes.NewReader(data), 3*1024, 1024)
	if err != nil {
		t.Fatal(err)
	}
	m.DataHash, m.ChunkHashes = hex.EncodeToString(sum.DataHash[:]), datahash.Pack(sum.Leaves)

	if err := m.Save(path); err != nil {
		t.Fatalf("Save() error: %v", err)
	}

	loaded, err := LoadManifest(path)
	if err != nil {
		t.Fatalf("LoadManifest() error: %v", err)
	}

	if loaded.ChunkSize != m.ChunkSize || loaded.FileSize != m.FileSize {
		t.Fatalf("LoadManifest() = %+v; want %+v", loaded, m)
	}
	if loaded.DataHash != m.DataHash || !bytes.Equal(loaded.ChunkHashes, m.ChunkHashes) {
		t.Fatalf("LoadManifest() hashes = %s / %x; want %s / %x", loaded.DataHash, loaded.ChunkHashes, m.DataHash, m.ChunkHashes)
	}
	if err := loaded.Validate(); err != nil {
		t.Fatalf("Validate() after a round trip: %v", err)
	}
}

func TestManifestSaveLoadRoundTripEmptyFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "manifest-empty.json")

	m := hashedManifest(t, 1024, 0)

	if err := m.Save(path); err != nil {
		t.Fatalf("Save() error: %v", err)
	}

	loaded, err := LoadManifest(path)
	if err != nil {
		t.Fatalf("LoadManifest() error: %v", err)
	}

	if loaded.ChunkSize != m.ChunkSize || loaded.FileSize != m.FileSize {
		t.Fatalf("LoadManifest() = %+v; want %+v", loaded, m)
	}
	if err := loaded.Validate(); err != nil {
		t.Fatalf("Validate() on empty-file manifest: %v", err)
	}
}

func TestManifestValidate(t *testing.T) {
	valid := hashedManifest(t, 1024, 3*1024+1)
	if err := valid.Validate(); err != nil {
		t.Fatalf("Validate() on consistent manifest: %v", err)
	}

	emptyFile := hashedManifest(t, 1024, 0)
	if err := emptyFile.Validate(); err != nil {
		t.Fatalf("Validate() on empty-file manifest: %v", err)
	}

	zeroChunkSize := Manifest{
		ChunkSize: 0,
		FileSize:  1024,
	}
	if err := zeroChunkSize.Validate(); err == nil {
		t.Fatal("Validate() with zero ChunkSize; want error")
	}

	negativeFileSize := Manifest{
		ChunkSize: 1024,
		FileSize:  -1,
	}
	if err := negativeFileSize.Validate(); err == nil {
		t.Fatal("Validate() with negative FileSize; want error")
	}
}

// TestNumChunksNoOverflow: (fileSize+chunkSize-1) would wrap for fileSize near
// MaxInt64; the overflow-free form must return the exact ceiling.
func TestNumChunksNoOverflow(t *testing.T) {
	n, err := NumChunks(math.MaxInt64, 1024)
	if err != nil {
		t.Fatalf("NumChunks(MaxInt64, 1024): %v", err)
	}
	// MaxInt64 = 1024*2^53 - 1, so ceil = 2^53.
	if want := 9007199254740992; n != want {
		t.Fatalf("NumChunks(MaxInt64, 1024) = %d, want %d", n, want)
	}
}

// A manifest must name its data hash and carry the chunk hashes that produce
// it: a manifest without them, or with a list that does not produce the
// hash, is refused.
func TestManifestValidateChecksTheDataHash(t *testing.T) {
	const chunkSize, size = 1024, 2*1024 + 7
	data := bytes.Repeat([]byte{0x3c}, size)
	sum, err := datahash.Compute(bytes.NewReader(data), size, chunkSize)
	if err != nil {
		t.Fatal(err)
	}
	good := Manifest{ChunkSize: chunkSize, FileSize: size,
		DataHash: hex.EncodeToString(sum.DataHash[:]), ChunkHashes: datahash.Pack(sum.Leaves)}
	if err := good.Validate(); err != nil {
		t.Fatalf("Validate() on a manifest with its own hashes: %v", err)
	}

	flipped := append([]byte(nil), good.ChunkHashes...)
	flipped[40] ^= 0x01
	for name, m := range map[string]Manifest{
		"tampered chunk hash":  {ChunkSize: chunkSize, FileSize: size, DataHash: good.DataHash, ChunkHashes: flipped},
		"missing data hash":    {ChunkSize: chunkSize, FileSize: size},
		"missing chunk hashes": {ChunkSize: chunkSize, FileSize: size, DataHash: good.DataHash},
		"ragged chunk hashes":  {ChunkSize: chunkSize, FileSize: size, DataHash: good.DataHash, ChunkHashes: good.ChunkHashes[:70]},
		"data hash not hex":    {ChunkSize: chunkSize, FileSize: size, DataHash: "zz" + good.DataHash[2:], ChunkHashes: good.ChunkHashes},
		"short data hash":      {ChunkSize: chunkSize, FileSize: size, DataHash: good.DataHash[:32], ChunkHashes: good.ChunkHashes},
		"other file size":      {ChunkSize: chunkSize, FileSize: size - 1, DataHash: good.DataHash, ChunkHashes: good.ChunkHashes},
	} {
		if err := m.Validate(); err == nil {
			t.Errorf("%s: Validate() accepted it", name)
		}
	}
}

// LoadManifest reads only the fields Save writes: a file with any other field
// (such as a misspelt data_hsah in place of data_hash) is refused, not read as
// a manifest with no hashes.
func TestLoadManifestRefusesUnknownFields(t *testing.T) {
	m := hashedManifest(t, 1024, 2*1024)
	path := filepath.Join(t.TempDir(), "manifest.json")
	if err := m.Save(path); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadManifest(path); err != nil {
		t.Fatalf("LoadManifest() of a saved manifest: %v", err)
	}
	other := []byte(`{"chunk_size":1024,"file_size":2048,"data_hsah":"` + m.DataHash + `"}`)
	if err := os.WriteFile(path, other, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadManifest(path); err == nil || !strings.Contains(err.Error(), "data_hsah") {
		t.Fatalf("LoadManifest() of a manifest with a data_hsah = %v, want a refusal naming the field", err)
	}
	if err := m.Save(path); err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for name, trail := range map[string]string{
		"a second object": `{"data_hsah":"` + m.DataHash + `"}`,
		"junk":            " junk",
	} {
		if err := os.WriteFile(path, append(append([]byte(nil), saved...), trail...), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadManifest(path); err == nil {
			t.Errorf("LoadManifest() of a manifest followed by %s = nil error, want it refused", name)
		}
	}
}

// hashedManifest is a manifest of fileSize bytes, with the data hash and
// chunk hashes of a fixed fill.
func hashedManifest(t *testing.T, chunkSize, fileSize int64) Manifest {
	t.Helper()
	sum, err := datahash.Compute(bytes.NewReader(bytes.Repeat([]byte{0x42}, int(fileSize))), fileSize, chunkSize)
	if err != nil {
		t.Fatal(err)
	}
	return Manifest{ChunkSize: chunkSize, FileSize: fileSize,
		DataHash: hex.EncodeToString(sum.DataHash[:]), ChunkHashes: datahash.Pack(sum.Leaves)}
}

// A manifest is the file's chunking and content, no positions: it validates
// without them, and one naming positions is not a manifest this client wrote.
func TestManifestHasNoPositions(t *testing.T) {
	data := mkData(5*64 + 10)
	sum, err := datahash.Compute(bytes.NewReader(data), int64(len(data)), 64)
	if err != nil {
		t.Fatal(err)
	}
	m := Manifest{ChunkSize: 64, FileSize: int64(len(data)), DataHash: hex.EncodeToString(sum.DataHash[:]), ChunkHashes: datahash.Pack(sum.Leaves), Dedup: true}
	if err := m.Validate(); err != nil {
		t.Fatalf("Validate = %v, want ok", err)
	}
	path := filepath.Join(t.TempDir(), "m.json")
	if err := m.Save(path); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); bytes.Contains(b, []byte("positions")) || bytes.Contains(b, []byte("dedup")) {
		t.Fatalf("saved manifest %s names positions or dedup", b)
	}
	old := []byte(`{"chunk_size":64,"file_size":330,"positions":[0,1,2,3,4,5],"data_hash":"` + m.DataHash + `"}`)
	if err := os.WriteFile(path, old, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadManifest(path); err == nil || !strings.Contains(err.Error(), "positions") {
		t.Fatalf("LoadManifest of a manifest naming positions = %v, want it refused", err)
	}
}
