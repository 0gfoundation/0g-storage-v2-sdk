package layout

import (
	"math"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvv1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/storagev1"
)

// maxCommitKeys is the [kv] max_commit_keys default the KV messages are sized
// at; the layout's config refuses a larger value whose Commit would not fit.
const maxCommitKeys = 10_000

// A file's lists travel whole in one message each: CompleteUpload and the
// GetEntryStates probe (positions; states, lengths and leaves back),
// SubmitUpload (chunk hashes), GetFile (positions and chunk hashes), and
// GetFileByHash (the chunk hashes once, the positions of MaxCopiesPerLookup
// copies). MaxChunksPerFile is the most chunks for which the widest of them
// still fits MaxMessageSize, with every position at its widest varint.
func TestMaxChunksPerFileFitsEveryMessageListingAFile(t *testing.T) {
	n := MaxChunksPerFile
	widest := make([]uint64, n)
	for i := range widest {
		widest[i] = math.MaxUint64
	}
	hashes := make([]byte, n*datahash.Size)
	copies := make([]*layoutv1.FileCopy, MaxCopiesPerLookup)
	for i := range copies {
		copies[i] = &layoutv1.FileCopy{FileId: math.MaxUint64, Positions: widest}
	}
	states := make([]storagev1.EntryState, n)
	lens := make([]int64, n)
	for i := range states {
		states[i] = storagev1.EntryState_ENTRY_STATE_HOLE
		lens[i] = MaxChunkSize
	}
	user := "0x" + strings.Repeat("f", 40)
	// A KV record names at most one stream per key it writes, and a commit
	// writes at most max_commit_keys keys (default 10,000).
	streams := make([][]byte, maxCommitKeys)
	for i := range streams {
		streams[i] = make([]byte, 16)
	}
	for name, m := range map[string]proto.Message{
		"CompleteUploadRequest": &layoutv1.CompleteUploadRequest{FileId: math.MaxUint64, Positions: widest},
		"SubmitUploadRequest": &layoutv1.SubmitUploadRequest{
			User: user, FileSize: math.MaxInt64, DataHash: hashes[:datahash.Size], ChunkHashes: hashes,
			Kv: &layoutv1.KVRecordSpec{Streams: streams},
		},
		"GetFileResponse": &layoutv1.GetFileResponse{
			User: user, FileSize: math.MaxInt64, DataHash: hashes[:datahash.Size],
			Status: layoutv1.FileStatus_FILE_STATUS_AVAILABLE, Positions: widest, ChunkHashes: hashes,
		},
		"GetFileByHashResponse":  &layoutv1.GetFileByHashResponse{FileSize: math.MaxInt64, ChunkSize: math.MaxInt64, ChunkHashes: hashes, Copies: copies},
		"GetEntryStatesRequest":  &storagev1.GetEntryStatesRequest{Epoch: math.MaxUint64, Positions: widest},
		"GetEntryStatesResponse": &storagev1.GetEntryStatesResponse{States: states, PayloadLens: lens, LeafHashes: hashes},
	} {
		if size := proto.Size(m); size > MaxMessageSize {
			t.Errorf("%s for a file of %d chunks encodes to %d bytes, above MaxMessageSize (%d)",
				name, n, size, MaxMessageSize)
		}
	}
}

// A Commit names at most max_commit_keys key hashes, read and written; at its
// widest every key sits in a stream of its own. A KVSync page and a Commit
// reply carry whole log entries, each with its record's positions and chunk
// hashes, so their pages are bounded by bytes with at least one entry: the one
// entry of a record of MaxChunksPerFile chunks must fit on its own.
func TestKVMessagesFitMaxMessageSize(t *testing.T) {
	keys := make([]*kvv1.StreamKeys, maxCommitKeys)
	counts := make([]*kvv1.StreamBytes, maxCommitKeys)
	for i := range keys {
		keys[i] = &kvv1.StreamKeys{Stream: make([]byte, 16), Keys: [][]byte{make([]byte, 16)}}
		counts[i] = &kvv1.StreamBytes{Stream: make([]byte, 16), Bytes: math.MaxUint64}
	}
	commit := &kvv1.CommitRequest{
		Record: math.MaxUint64, FormatVersion: math.MaxUint32, Snapshot: math.MaxUint64,
		Reads: keys, Writes: keys, Counts: counts,
	}

	n := MaxChunksPerFile
	positions := make([]uint64, n)
	for i := range positions {
		positions[i] = math.MaxUint64
	}
	entry := &kvv1.LogEntry{
		Commit: math.MaxUint64, Kind: kvv1.EntryKind_ENTRY_KIND_COMMIT, Record: math.MaxUint64,
		DataHash: make([]byte, datahash.Size), Size: math.MaxInt64, Positions: positions,
		ChunkHashes: make([]byte, n*datahash.Size), CommitterPrincipal: "0x" + strings.Repeat("f", 40),
		FormatVersion: math.MaxUint32, WriteKeysHash: make([]byte, 32),
	}
	for name, m := range map[string]proto.Message{
		"CommitRequest":  commit,
		"KVSyncResponse": &kvv1.KVSyncResponse{Entries: []*kvv1.LogEntry{entry}, Last: math.MaxUint64},
		"CommitResponse": &kvv1.CommitResponse{Outcome: kvv1.Outcome_OUTCOME_COMMITTED, Commit: math.MaxUint64, Entries: []*kvv1.LogEntry{entry}},
	} {
		if size := proto.Size(m); size > MaxMessageSize {
			t.Errorf("%s encodes to %d bytes, above MaxMessageSize (%d)", name, size, MaxMessageSize)
		}
	}
}

// A FilesAvailable batch of MaxFilesAvailable hashes, and its answer, are each
// one message.
func TestFilesAvailableFitsMaxMessageSize(t *testing.T) {
	hashes := make([][]byte, MaxFilesAvailable)
	answer := make([]bool, MaxFilesAvailable)
	for i := range hashes {
		hashes[i] = make([]byte, datahash.Size)
		answer[i] = true
	}
	for name, m := range map[string]proto.Message{
		"FilesAvailableRequest":  &layoutv1.FilesAvailableRequest{DataHashes: hashes},
		"FilesAvailableResponse": &layoutv1.FilesAvailableResponse{Available: answer},
	} {
		if size := proto.Size(m); size > MaxMessageSize {
			t.Errorf("%s of %d hashes encodes to %d bytes, above MaxMessageSize (%d)", name, MaxFilesAvailable, size, MaxMessageSize)
		}
	}
}
