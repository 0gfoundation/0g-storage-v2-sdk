package layout

import (
	"math"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/storagev1"
)

// The message-shape constants are the spec's (private-reads-design.md §4.3,
// §10.3): a change is a protocol change, made here and in the spec
// together.
func TestMessageShapeConstants(t *testing.T) {
	if MaxCopiesPerLookup != 4 || MaxTicketsPerCopy != 32 || MaxPublicCandidates != 32 {
		t.Fatalf("copies %d, tickets per copy %d, public candidates %d; want 4, 32, 32",
			MaxCopiesPerLookup, MaxTicketsPerCopy, MaxPublicCandidates)
	}
}

// widestTickets are n read tickets at their widest: every integer at
// MaxUint64 and a 134-byte token (readticket.Size, which this package does
// not import: the SDK copy leaves readticket out).
func widestTickets(n int) []*layoutv1.ReadTicket {
	ts := make([]*layoutv1.ReadTicket, n)
	for i := range ts {
		ts[i] = &layoutv1.ReadTicket{StartPos: math.MaxUint64, Count: math.MaxUint64, Token: make([]byte, 134), ExpiresAt: math.MaxUint64}
	}
	return ts
}

// A file's lists travel whole in one message each: CompleteUpload and the
// GetEntryStates probe (positions; states, lengths and leaves back),
// SubmitUpload (chunk hashes), GetFile (positions and chunk hashes), and
// GetFileByHash (the chunk hashes once, the positions of MaxCopiesPerLookup
// copies). MaxChunksPerFile is the most chunks for which the widest of them
// still fits MaxMessageSize, with every position at its widest varint.
// Each lookup copy also carries MaxTicketsPerCopy read tickets at their
// widest, as does a GetReadTickets answer (private-reads-design.md §10.3).
func TestMaxChunksPerFileFitsEveryMessageListingAFile(t *testing.T) {
	n := MaxChunksPerFile
	widest := make([]uint64, n)
	for i := range widest {
		widest[i] = math.MaxUint64
	}
	hashes := make([]byte, n*datahash.Size)
	copies := make([]*layoutv1.FileCopy, MaxCopiesPerLookup)
	for i := range copies {
		copies[i] = &layoutv1.FileCopy{FileId: math.MaxUint64, Positions: widest, Tickets: widestTickets(MaxTicketsPerCopy)}
	}
	states := make([]storagev1.EntryState, n)
	lens := make([]int64, n)
	for i := range states {
		states[i] = storagev1.EntryState_ENTRY_STATE_HOLE
		lens[i] = MaxChunkSize
	}
	user := "0x" + strings.Repeat("f", 40)
	for name, m := range map[string]proto.Message{
		"CompleteUploadRequest": &layoutv1.CompleteUploadRequest{FileId: math.MaxUint64, Positions: widest},
		"SubmitUploadRequest": &layoutv1.SubmitUploadRequest{
			User: user, FileSize: math.MaxInt64, DataHash: hashes[:datahash.Size], ChunkHashes: hashes,
		},
		"GetFileResponse": &layoutv1.GetFileResponse{
			User: user, FileSize: math.MaxInt64, DataHash: hashes[:datahash.Size],
			Status: layoutv1.FileStatus_FILE_STATUS_AVAILABLE, Positions: widest, ChunkHashes: hashes,
		},
		"GetFileByHashResponse":  &layoutv1.GetFileByHashResponse{FileSize: math.MaxInt64, ChunkSize: math.MaxInt64, ChunkHashes: hashes, Copies: copies},
		"GetEntryStatesRequest":  &storagev1.GetEntryStatesRequest{Epoch: math.MaxUint64, Positions: widest},
		"GetReadTicketsResponse": &layoutv1.GetReadTicketsResponse{Tickets: widestTickets(MaxTicketsPerCopy)},
		"GetEntryStatesResponse": &storagev1.GetEntryStatesResponse{States: states, PayloadLens: lens, LeafHashes: hashes},
	} {
		if size := proto.Size(m); size > MaxMessageSize {
			t.Errorf("%s for a file of %d chunks encodes to %d bytes, above MaxMessageSize (%d)",
				name, n, size, MaxMessageSize)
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
