// Package transfer implements the client-side data path for uploading files
// to 0G Storage, manifest bookkeeping and chunk arithmetic, and a hot node's
// reads (FileByHash, ReadRange), which need a hot node key: users download
// through a relayer's hot reader, and the object code reads over any
// FileReader.
package transfer

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
)

// Manifest records how a file was chunked and what it holds: its chunk
// size, its size, its data hash and its chunk hashes. It names no positions:
// positions read nothing without a ticket, and no user reads a node.
type Manifest struct {
	ChunkSize int64 `json:"chunk_size"`
	FileSize  int64 `json:"file_size"`
	// DataHash is the hex data hash the file is registered and downloaded
	// under (datahash.Of). A download verifies the file against it, so a node
	// serving wrong bytes is caught rather than silently trusted.
	DataHash string `json:"data_hash,omitempty"`
	// ChunkHashes are the file's leaves, packed 32 bytes each (base64 in
	// JSON).
	ChunkHashes []byte `json:"chunk_hashes,omitempty"`
	// Dedup is an upload that found the content already stored under the
	// account: nothing was written. Not saved.
	Dedup bool `json:"-"`
}

// NumChunks returns the number of chunks of size chunkSize needed to cover
// fileSize bytes, i.e. ceil(fileSize/chunkSize). A zero-byte file needs zero
// chunks. It is an error for chunkSize to be non-positive or fileSize to be
// negative.
func NumChunks(fileSize, chunkSize int64) (int, error) {
	if chunkSize <= 0 {
		return 0, fmt.Errorf("transfer: chunkSize must be positive, got %d", chunkSize)
	}
	if fileSize < 0 {
		return 0, fmt.Errorf("transfer: fileSize must be non-negative, got %d", fileSize)
	}
	if fileSize == 0 {
		return 0, nil
	}
	// Overflow-free ceiling division: (fileSize+chunkSize-1) would wrap for
	// fileSize near MaxInt64 and silently return a wrong count.
	n := fileSize / chunkSize
	if fileSize%chunkSize != 0 {
		n++
	}
	return int(n), nil
}

// Validate checks that the manifest is internally consistent: ChunkSize is
// positive, FileSize is non-negative, and ChunkHashes, one per chunk,
// produce DataHash.
func (m Manifest) Validate() error {
	// NumChunks already rejects non-positive ChunkSize and negative FileSize
	// with clear errors; no need to duplicate those guards here.
	if _, err := NumChunks(m.FileSize, m.ChunkSize); err != nil {
		return fmt.Errorf("transfer: manifest invalid: %w", err)
	}
	if m.DataHash == "" {
		return fmt.Errorf("transfer: manifest has no data_hash")
	}
	dh, err := hex.DecodeString(m.DataHash)
	if err != nil {
		return fmt.Errorf("transfer: manifest data_hash: %w", err)
	}
	if _, err := datahash.Verify(dh, m.ChunkSize, m.FileSize, m.ChunkHashes); err != nil {
		return fmt.Errorf("transfer: manifest: %w", err)
	}
	return nil
}

// Save writes the manifest as indented JSON to path with mode 0600.
func (m Manifest) Save(path string) error {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("transfer: marshal manifest: %w", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("transfer: write manifest %q: %w", path, err)
	}
	return nil
}

// LoadManifest reads and parses a manifest previously written by Save. A
// field Save does not write, or anything after the manifest, is refused.
func LoadManifest(path string) (Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Manifest{}, fmt.Errorf("transfer: read manifest %q: %w", path, err)
	}
	var m Manifest
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return Manifest{}, fmt.Errorf("transfer: unmarshal manifest %q: %w", path, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return Manifest{}, fmt.Errorf("transfer: unmarshal manifest %q: data after the manifest", path)
	}
	return m, nil
}
