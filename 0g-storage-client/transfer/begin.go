package transfer

import (
	"context"
	"errors"
	"fmt"
	"log"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/placement"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// As names whom an upload is made for: Owner, the account the file belongs
// to and is billed to ("" for the uploader's own account), and Label, the
// upload's opaque label (nil for none), which joins the dedup key. The layout
// checks both: a label is at most layout.MaxLabelSize bytes, and an owner
// other than the uploader's account needs the owner's grant.
type As struct {
	Owner string
	Label []byte
}

// Begun is what Begin answers: the upload, and what is left of it to write.
type Begun struct {
	Upload
	// Chunks is how many chunks the file is cut into.
	Chunks int
	// Dedup reports that the file is stored, with nothing left to write or
	// complete: the user had stored this content already, and Upload names
	// no reservation or permission; or the probe found every chunk stored
	// and completed the upload (Completed).
	Dedup bool
	// Completed reports that Begin's own probe completed the upload: every
	// chunk is at its reservation position, or where it moved.
	Completed bool
	// Missing is the chunks not yet stored, as ascending half-open ranges:
	// every chunk of a fresh upload, none on a dedup or for an empty file.
	Missing []ChunkRange
}

// ErrMovedInvalid is Begin's refusal of a moved map that does not fit the
// file: it names a chunk the file does not have, or a position the layout did
// not issue to the file. The caller's map is wrong.
var ErrMovedInvalid = errors.New("transfer: the moved map does not fit the file")

// Positions is where each of the file's chunks is: StartPos+i, or moved[i]
// for a chunk that moved. A moved chunk the file does not have is
// ErrMovedInvalid.
func (u Upload) Positions(moved map[int]uint64) ([]uint64, error) {
	n, err := NumChunks(u.FileSize, u.ChunkSize)
	if err != nil {
		return nil, err
	}
	positions := make([]uint64, n)
	for i := range positions {
		positions[i] = u.StartPos + uint64(i)
	}
	for i, pos := range moved {
		if i < 0 || i >= n {
			return nil, fmt.Errorf("%w: it moves chunk %d of a file of %d chunks", ErrMovedInvalid, i, n)
		}
		positions[i] = pos
	}
	return positions, nil
}

// Begin starts the upload of size bytes by user, for as, or resumes it: the
// step a relayer runs once per upload, never per part. dataHash and leaves
// are the file's, hashed at the layout's chunk size by whoever holds the
// file. auth, the user's statement a relayer carries (nil on the user's own
// upload), rides on the SubmitUpload and on the probe's CompleteUpload. It
// answers what is left to write:
//
//   - a new file is reserved, and every chunk is missing;
//   - a pending upload of the same content resumes: the layout re-mints the
//     permission for the whole reservation, and the chunks some replica does
//     not hold are missing;
//   - content the user already stores is a Dedup: nothing to write or
//     complete, and no permission; so is a pending upload a racing completion
//     made AVAILABLE, which the layout refuses as no longer pending and a
//     second submit, made once, finds stored;
//   - a pending upload whose every chunk is stored is completed by the probe,
//     and answers Dedup and Completed.
//
// Which chunks are stored is asked of the layout by a CompleteUpload of every
// chunk's position, the probe an upload completes with. Without resume, and
// with no moved chunks, a read of chunk 0's head replica decides whether to
// ask, as UploadFile does: EMPTY is a fresh upload. A caller resuming says so,
// by resume or by a moved map, and the probe runs whatever chunk 0 holds.
// moved, the chunks earlier parts wrote somewhere other than their
// reservation position, puts each where it moved, so it is found and not sent
// again; a map naming a chunk the file lacks, or a position the layout never
// issued to the file, is ErrMovedInvalid.
//
// Two failures to learn which chunks are stored leave every chunk missing,
// which costs the bytes sent again, not correctness: a probe whose answer is
// too large to receive (one failure per replica of each missing position,
// which a large file mostly missing outgrows), and a read of chunk 0's head
// that fails. Any other failure of the probe or the submit is Begin's error,
// wrapped: ctx's once ctx is done, else the layout's status and refusal.
func (c *Client) Begin(ctx context.Context, auth *layoutv1.RelayAuthorization, user string, as As, size int64, dataHash []byte, leaves []datahash.Hash, resume bool, moved map[int]uint64) (Begun, error) {
	if err := c.checkUploader("begin"); err != nil {
		return Begun{}, err
	}
	return c.begin(ctx, auth, user, as, size, dataHash, leaves, resume, moved)
}

// begin is Begin without the uploader check, which UploadFile makes itself.
func (c *Client) begin(ctx context.Context, auth *layoutv1.RelayAuthorization, user string, as As, size int64, dataHash []byte, leaves []datahash.Hash, resume bool, moved map[int]uint64) (Begun, error) {
	req := &layoutv1.SubmitUploadRequest{
		User:          user,
		Owner:         as.Owner,
		Label:         as.Label,
		FileSize:      size,
		DataHash:      dataHash,
		ChunkHashes:   datahash.Pack(leaves),
		Authorization: auth,
	}
	var resp *layoutv1.SubmitUploadResponse
	submit := func() error {
		return retryControlPlane(ctx, c.opts, "begin: submit", isTransient, func(rc context.Context) error {
			var err error
			resp, err = c.svc.SubmitUpload(rc, req)
			return err
		})
	}
	err := submit()
	if completedMeanwhile(err) {
		// A completion won the race with this resume: the file is AVAILABLE
		// now, and a second submit answers its dedup.
		err = submit()
	}
	switch {
	case err == nil:
	case ctx.Err() != nil:
		// gRPC answers a call ctx cut short with its own Canceled status;
		// ctx's error says the caller went away, as the probe's does.
		return Begun{}, fmt.Errorf("transfer: begin: submit: %w", ctx.Err())
	default:
		return Begun{}, fmt.Errorf("transfer: begin: submit: %w", err)
	}
	// The leaves are the chunks the layout will cut the file into, or the
	// data hash names other chunks than it holds.
	n, err := NumChunks(size, resp.ChunkSize)
	if err != nil {
		return Begun{}, fmt.Errorf("transfer: begin: the layout cut at %d bytes: %w", resp.ChunkSize, err)
	}
	if n != len(leaves) {
		return Begun{}, fmt.Errorf("transfer: begin: the layout cut at %d bytes: %d chunks of a %d-byte file, not the %d leaves given", resp.ChunkSize, n, size, len(leaves))
	}
	b := Begun{Chunks: n, Upload: Upload{FileID: resp.FileId, StartPos: resp.StartPos, ChunkSize: resp.ChunkSize,
		FileSize: size, Capability: resp.WriteCapability}}
	if resp.Dedup {
		b.Dedup = true
		return b, nil
	}

	positions, err := b.Positions(moved)
	if err != nil {
		return Begun{}, fmt.Errorf("transfer: begin: %w", err)
	}
	always := resume || len(moved) > 0
	op := c.pool.op(b.ChunkSize)
	op.grant(resp.StartPos, uint64(n), resp.WriteCapability)
	stored, available, err := storedChunks(ctx, c.svc, op, c.resolver(), auth, b.FileID, positions, always)
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return Begun{}, fmt.Errorf("transfer: begin: which chunks are stored: %w", ctx.Err())
	case len(moved) > 0 && status.Code(err) == codes.InvalidArgument:
		return Begun{}, fmt.Errorf("transfer: begin: %w: %w", ErrMovedInvalid, err)
	case errors.Is(err, errHeadUnread), status.Code(err) == codes.ResourceExhausted:
		// Not knowing costs bytes, not correctness. A ResourceExhausted is
		// gRPC refusing an answer over its receive limit, which asking again
		// meets again.
		log.Printf("transfer: WARN begin file %d: all %d chunks count as missing: could not learn which are stored: %v", b.FileID, n, err)
	default:
		return Begun{}, fmt.Errorf("transfer: begin: %w", err)
	}
	if available {
		b.Dedup, b.Completed = true, true
		return b, nil
	}
	missing := make([]bool, n)
	for i := range missing {
		missing[i] = i >= len(stored) || !stored[i]
	}
	b.Missing = runs(0, missing)
	return b, nil
}

// completedMeanwhile reports whether a submit failed as a resume does when a
// completion of its file wins the race: FailedPrecondition with no reason.
// The layout's other refusals of a submit name theirs, but for a full
// cluster's, which a second submit meets the same.
func completedMeanwhile(err error) bool {
	_, reasoned := placement.RefusalOf(err)
	return status.Code(err) == codes.FailedPrecondition && !reasoned
}
