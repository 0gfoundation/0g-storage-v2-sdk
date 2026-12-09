package transfer

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// Upload is an upload under way: the file, the reservation its chunks belong
// at, and the write permission they are written under. Begin answers one; a
// process that did not run Begin builds it from what a client carries between
// parts: the file id, the start position, the chunk size, the size and the
// permission.
type Upload struct {
	FileID uint64
	// StartPos is the reservation's first position: chunk i belongs at
	// StartPos+i.
	StartPos  uint64
	ChunkSize int64
	FileSize  int64
	// Capability is the write permission for the whole reservation: none
	// from an insecure layout, and none on a dedup.
	Capability []byte
}

// ChunkRange is the chunks [From, To) of a file, by index.
type ChunkRange struct{ From, To int }

// runs returns the runs of set entries in set, whose first entry is chunk
// from, as ascending half-open ranges.
func runs(from int, set []bool) []ChunkRange {
	var out []ChunkRange
	for i := 0; i < len(set); i++ {
		if !set[i] {
			continue
		}
		j := i + 1
		for j < len(set) && set[j] {
			j++
		}
		out = append(out, ChunkRange{From: from + i, To: from + j})
		i = j
	}
	return out
}

// Written is what a write of a part committed: on success all of it, and on a
// failure, or when its ctx ends, whatever committed before it stopped. With
// several chunks in flight that need not be a prefix of the part.
type Written struct {
	// Stored is the chunks committed, each at StartPos+i or where Moved says,
	// as ascending half-open ranges.
	Stored []ChunkRange
	// Moved is where each committed chunk that could not take StartPos+i
	// landed instead, by chunk index: a position the layout re-tokened for
	// it. Nil when none moved. No RPC tells which chunk a re-tokened position
	// holds, so this map is the only record of it.
	Moved map[int]uint64
}

// ErrPartMisaligned is a part that is not a run of whole chunks of the file:
// it starts past the file's end, its reader ends inside a chunk before the
// file's end, or it holds bytes past the file's end. The whole chunks before
// the fault are written; nothing from it on. A reader that fails is not
// this: its own error ends the part.
var ErrPartMisaligned = errors.New("transfer: the part is not a run of whole chunks of the file")

// ErrPartRead is a part whose reader failed: it wraps the reader's own error
// (net/http's body answers io.ErrUnexpectedEOF when its connection ends
// before Content-Length), so a caller tells a body that failed from a node
// or the layout that did. The whole chunks read before it are written.
var ErrPartRead = errors.New("transfer: the part's reader failed")

// ErrChunkMismatch is a chunk whose bytes do not hash to its leaf. It is
// checked before it is written and is written nowhere: a position is written
// once, and bytes the data hash does not describe could never complete the
// file. A part streams, so the chunks before it were started: those that
// committed are listed in Written's Stored, and in its Moved those that
// moved; one still in flight that fails is in neither, and the first failure
// is the one returned.
type ErrChunkMismatch struct{ Index int }

func (e ErrChunkMismatch) Error() string {
	return fmt.Sprintf("transfer: chunk %d does not hash to its leaf: these are not the bytes the file was hashed from", e.Index)
}

// WriteChunks chain-writes the chunks r holds, the upload's from chunk from
// on, to every replica of each, and answers which committed and where each
// chunk that moved landed: on success, on failure and when ctx ends alike, so
// the chunks not in Stored can be sent again. up need not come from this
// process's Begin: a part is written from the file id, start position, chunk
// size, size and permission a client carries.
//
// Up to Options.UploadConcurrency chunks are in flight at once, each written
// head to tail, each at its own position; a buffer per chunk in flight is all
// it holds of r. The first failure, or ctx ending, starts no chunk after it,
// and the chunks in flight run to their own end, cut short by ctx, so with
// several in flight what committed need not be a prefix of the part. ctx is
// looked at before and after each chunk's read: a read of r that blocks is
// the caller's to end.
//
// leaves are the whole file's, one per chunk, and each chunk is checked
// against its own before it is written: one that differs ends the part with
// ErrChunkMismatch, written nowhere; the chunks before it that commit are
// listed in Stored. r ends at a chunk's edge or at the file's end; a part
// ending inside a chunk before the file's end, holding bytes past the file's
// end or starting past it is ErrPartMisaligned. r failing, as net/http's body
// does with io.ErrUnexpectedEOF when its connection ends early, ends the part
// with ErrPartRead wrapping r's error; nothing from the chunk it failed in is
// written. A
// chunk that cannot take its reservation position re-tokens, as UploadFile's
// chunks do, and auth, the user's statement a relayer carries (nil on the
// user's own upload), rides on each NextTokens.
func (c *Client) WriteChunks(ctx context.Context, auth *layoutv1.RelayAuthorization, up Upload, from int, leaves []datahash.Hash, r io.Reader) (Written, error) {
	if err := c.checkUploader("write chunks"); err != nil {
		return Written{}, err
	}
	n, err := NumChunks(up.FileSize, up.ChunkSize)
	if err != nil {
		return Written{}, fmt.Errorf("transfer: write chunks: %w", err)
	}
	p := c.pool.op(up.ChunkSize)
	p.auth = auth
	p.grant(up.StartPos, uint64(n), up.Capability)
	return writeChunks(ctx, c.pc, p, c.resolver(), up, from, leaves, r)
}
