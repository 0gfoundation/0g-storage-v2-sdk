package transfer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// FileInfo is a stored file as the layout lists it by data hash
// (FileByHash) or a listing names it (ListedFile), its chunk hashes checked
// against that hash: what its ranges are read from, and, from a
// layout that mints them, each copy's node read tickets, which ReadRange
// sends.
type FileInfo struct {
	DataHash  []byte
	FileSize  int64
	ChunkSize int64
	// FileIDs are its AVAILABLE copies, oldest first: any user's upload of
	// the same content under the label looked up; a listed upload's one.
	FileIDs []uint64

	leaves  []datahash.Hash
	copies  [][]uint64     // each copy's positions, in chunk order
	tickets []*copyTickets // each copy's read tickets, nil for none
}

// Leaves are f's chunk hashes, one per chunk in order, checked against its
// data hash: what a cache of its bytes checks each chunk against
// (hot-storage-design.md §7.3). A copy, so a caller cannot change f's.
func (f FileInfo) Leaves() []datahash.Hash {
	return slices.Clone(f.leaves)
}

// ErrRangeNotSatisfiable is a byte range not within the file.
var ErrRangeNotSatisfiable = errors.New("transfer: the range is not within the file")

// FileByHash looks the stored file whose data hash is dataHash, under label
// (nil for unlabelled files), up, riding out a layout restart: the layout's
// GetFileByHash, whose chunk-hash list is refused unless it produces dataHash. A hash with no AVAILABLE copy fails
// with the layout's NotFound. Nothing is cached: a file deleted is not found
// from then on.
func (c *Client) FileByHash(ctx context.Context, dataHash, label []byte) (FileInfo, error) {
	if err := c.pool.checkOpen(); err != nil {
		return FileInfo{}, err
	}
	var resp *layoutv1.GetFileByHashResponse
	if err := retryControlPlane(ctx, c.opts, "find by hash", isTransient, func(rc context.Context) error {
		var err error
		resp, err = c.svc.GetFileByHash(rc, &layoutv1.GetFileByHashRequest{DataHash: dataHash, Label: label})
		return err
	}); err != nil {
		return FileInfo{}, fmt.Errorf("transfer: find %x: %w", dataHash, err)
	}
	leaves, err := datahash.Verify(dataHash, resp.ChunkSize, resp.FileSize, resp.ChunkHashes)
	if err != nil {
		return FileInfo{}, fmt.Errorf("transfer: find %x: the layout's chunk hashes do not match it: %w", dataHash, err)
	}
	if len(leaves) > 0 && len(resp.Copies) == 0 {
		return FileInfo{}, fmt.Errorf("transfer: find %x: the layout lists no copy of it", dataHash)
	}
	f := FileInfo{DataHash: dataHash, FileSize: resp.FileSize, ChunkSize: resp.ChunkSize, leaves: leaves}
	for _, cp := range resp.Copies {
		if len(cp.Positions) != len(leaves) {
			return FileInfo{}, fmt.Errorf("transfer: find %x: copy %d lists %d positions for %d chunks", dataHash, cp.FileId, len(cp.Positions), len(leaves))
		}
		f.FileIDs = append(f.FileIDs, cp.FileId)
		f.copies = append(f.copies, cp.Positions)
		f.tickets = append(f.tickets, newCopyTickets(c, cp.FileId, dataHash, cp.Tickets))
	}
	return f, nil
}

// ListedFile is the Available upload u, as a listing named it, read as
// ReadRange reads a file: its one copy at u.Positions, its leaves checked
// against u.DataHash at the layout's chunk size (read from the layout the
// Client holds, or from the layout when it holds none), and no ticket held,
// so each range's first read asks GetReadTickets for it, as a log reader
// reads its labels' uploads (kv-replay-design.md §4 S6). A pending row is
// refused: only the layout decides its fate, and it has no positions yet.
func (c *Client) ListedFile(ctx context.Context, u ListedUpload) (FileInfo, error) {
	if !u.Available {
		return FileInfo{}, fmt.Errorf("transfer: listed file %d: pending, not available", u.FileID)
	}
	chunkSize, err := c.pc.ChunkSize(ctx)
	if err != nil {
		return FileInfo{}, fmt.Errorf("transfer: listed file %d: %w", u.FileID, err)
	}
	leaves, err := datahash.Verify(u.DataHash[:], chunkSize, u.FileSize, datahash.Pack(u.ChunkHashes))
	if err != nil {
		return FileInfo{}, fmt.Errorf("transfer: listed file %d: %w", u.FileID, err)
	}
	if len(u.Positions) != len(leaves) {
		return FileInfo{}, fmt.Errorf("transfer: listed file %d: %d positions for %d chunks", u.FileID, len(u.Positions), len(leaves))
	}
	dataHash := u.DataHash[:]
	return FileInfo{DataHash: dataHash, FileSize: u.FileSize, ChunkSize: chunkSize, FileIDs: []uint64{u.FileID}, leaves: leaves,
		copies: [][]uint64{slices.Clone(u.Positions)}, tickets: []*copyTickets{askingCopyTickets(c, u.FileID, dataHash)}}, nil
}

// ReadRange writes bytes [offset, offset+length) of f, which FileByHash or
// ListedFile answered, to w: the chunks the range covers are read from f's copies, each
// checked whole against its leaf before any of its bytes reach w, and trimmed
// to the range. A chunk that fails on one replica is read from the next, then
// from the same chunk of the next copy; one no replica of any copy can serve
// fails with ErrChunkUnavailable. A FileInfo whose chunk hashes do not cover
// its chunks (one FileByHash or ListedFile did not answer) is refused, and a range not
// within the file is ErrRangeNotSatisfiable, both before any read. It places
// positions from the layout the Client holds.
func (c *Client) ReadRange(ctx context.Context, f FileInfo, offset, length int64, w io.Writer) error {
	if err := c.pool.checkOpen(); err != nil {
		return err
	}
	if f.ChunkSize <= 0 {
		return fmt.Errorf("transfer: read range: chunk size %d: not a file FileByHash answered", f.ChunkSize)
	}
	if n := datahash.NumChunks(f.FileSize, f.ChunkSize); int64(len(f.leaves)) != n {
		return fmt.Errorf("transfer: read range: %d chunk hashes for %d chunks: not a file FileByHash answered", len(f.leaves), n)
	}
	if offset < 0 || length < 0 || offset > f.FileSize || length > f.FileSize-offset {
		return fmt.Errorf("%w: %d bytes from byte %d of a %d-byte file", ErrRangeNotSatisfiable, length, offset, f.FileSize)
	}
	lo := int(offset / f.ChunkSize)
	hi := lo
	if length > 0 {
		hi = int((offset+length-1)/f.ChunkSize) + 1
	}
	return c.downloadChunks(ctx, f.copies, f.tickets, f.leaves, f.ChunkSize, f.FileSize, lo, hi,
		&trimmed{w: w, skip: offset - int64(lo)*f.ChunkSize, n: length})
}

// trimmed passes on to w the bytes written to it from the skip-th on, n of
// them at most: a range out of the whole chunks covering it.
type trimmed struct {
	w       io.Writer
	skip, n int64
}

func (t *trimmed) Write(b []byte) (int, error) {
	written := len(b)
	drop := min(t.skip, int64(len(b)))
	b, t.skip = b[drop:], t.skip-drop
	b = b[:min(int64(len(b)), t.n)]
	if len(b) > 0 {
		if _, err := t.w.Write(b); err != nil {
			return 0, err
		}
		t.n -= int64(len(b))
	}
	return written, nil
}
