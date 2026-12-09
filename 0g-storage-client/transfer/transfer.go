package transfer

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"

	"google.golang.org/grpc"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/layout"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/placement"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
	storagev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/storagev1"
)

// placementResolver adapts a *placement.Client to the Resolver interface used by
// chainWrite/chainRead. Resolve reads the cached epoch and projects
// the position to its replica set; Refresh reloads the layout from the control
// plane. The two placement calls in Resolve read the same mutex-guarded cache,
// so a Refresh interleaved between them can only swap in a newer, consistent
// layout — never a torn one.
//
// With pool set, a Refresh also closes pool's connections to the nodes the
// new layout no longer names (unitPool.prune): a pool follows the layout
// rather than holding on to replaced nodes.
type placementResolver struct {
	pc   *placement.Client
	pool *unitPool
}

// Resolve returns the current epoch and the ordered replicas for pos.
func (r placementResolver) Resolve(ctx context.Context, pos uint64) (uint64, []layout.NodeRef, error) {
	epoch, err := r.pc.Epoch(ctx)
	if err != nil {
		return 0, nil, fmt.Errorf("transfer: resolve epoch for pos %d: %w", pos, err)
	}
	replicas, err := r.pc.Place(ctx, pos)
	if err != nil {
		return 0, nil, fmt.Errorf("transfer: resolve replicas for pos %d: %w", pos, err)
	}
	return epoch, replicas, nil
}

// Refresh reloads the layout/epoch from the control plane.
func (r placementResolver) Refresh(ctx context.Context) error {
	if err := r.pc.Refresh(ctx); err != nil {
		return err
	}
	if r.pool == nil {
		return nil
	}
	epoch, nodes, err := r.pc.Nodes(ctx)
	if err != nil {
		return err
	}
	r.pool.prune(epoch, nodes)
	return nil
}

// writeChunks chain-writes the chunks r holds, the upload's from chunk from
// on, each at its reservation position (via uploadChunk: re-token on a chunk
// that fails to commit), up to p.opts.UploadConcurrency of them at once, each
// its own chain head→tail. leaves, the hashing pass's result, must hold one
// leaf per chunk of the file, and each chunk must hash to its own: one that
// does not is written nowhere (ErrChunkMismatch), and the chunks before it
// that commit are listed in Stored. r ends at a chunk's edge or at the
// file's end: a part ending inside a chunk before the file's end, or holding
// bytes past the file's end, is ErrPartMisaligned, as is one starting past
// the file's end. An r that ends at once writes nothing, and an r that fails
// ends the part with ErrPartRead wrapping its error.
//
// The first failure, a chunk's or the reader's, or ctx ending, starts no
// chunk after it; the chunks in flight run to their own end, so what they
// commit is not written again. It answers what committed and the chunks that
// moved with the positions they moved to, on success and on failure alike,
// with the first failure.
func writeChunks(ctx context.Context, pc *placement.Client, p *fileOp, res Resolver, up Upload, from int, leaves []datahash.Hash, r io.Reader) (Written, error) {
	n, err := NumChunks(up.FileSize, up.ChunkSize)
	if err != nil {
		return Written{}, fmt.Errorf("transfer: write chunks: %w", err)
	}
	if len(leaves) != n {
		return Written{}, fmt.Errorf("transfer: write chunks: %d leaves for %d chunks", len(leaves), n)
	}
	if from < 0 || from > n {
		return Written{}, fmt.Errorf("%w: it starts at chunk %d of %d", ErrPartMisaligned, from, n)
	}

	// A slot carries the buffer its chunk is read into, given back when the
	// chunk's write ends; a slot's first use makes it. Taking one waits while
	// the window is full.
	slots := make(chan []byte, p.opts.UploadConcurrency)
	for range p.opts.UploadConcurrency {
		slots <- nil
	}
	var (
		wg        sync.WaitGroup
		mu        sync.Mutex // guards w, committed and failure
		w         Written
		committed = make([]bool, n-from)
		failure   error
	)
	fail := func(err error) {
		mu.Lock()
		defer mu.Unlock()
		if failure == nil {
			failure = err
		}
	}
	// stopped reports whether the part starts no more chunks: a chunk or the
	// reader failed, or ctx ended, which then counts as the failure.
	stopped := func() bool {
		mu.Lock()
		defer mu.Unlock()
		if failure == nil && ctx.Err() != nil {
			failure = fmt.Errorf("transfer: write chunks: %w", ctx.Err())
		}
		return failure != nil
	}
	for i := from; ; i++ {
		buf := <-slots
		if stopped() {
			break
		}
		if i == n {
			// The file's last chunk is behind: the part must end with it.
			switch extra, rerr := io.CopyN(io.Discard, r, 1); {
			case extra > 0:
				fail(fmt.Errorf("%w: it holds bytes past the file's end", ErrPartMisaligned))
			case rerr != nil && rerr != io.EOF:
				fail(fmt.Errorf("transfer: write chunks: read past chunk %d: %w", i-1, rerr))
			}
			break
		}
		// Read exactly this chunk's bytes: full ChunkSize for every chunk but
		// the file's last, and the remainder for it. r failing ends the part
		// before this chunk, even with all its bytes read; r ending cleanly
		// ends it at this chunk's edge, or misaligned inside the chunk.
		want := min(up.ChunkSize, up.FileSize-int64(i)*up.ChunkSize)
		if buf == nil {
			buf = make([]byte, up.ChunkSize)
		}
		got, rerr := readFull(r, buf[:want])
		if rerr != nil && rerr != io.EOF {
			fail(fmt.Errorf("%w: chunk %d: %w", ErrPartRead, i, rerr))
			break
		}
		if int64(got) < want {
			if got > 0 {
				fail(fmt.Errorf("%w: it ends inside chunk %d, before the file's end", ErrPartMisaligned, i))
			}
			break
		}
		// The chunk must be the bytes that were hashed: positions are
		// write-once, and other bytes could never complete the file.
		if datahash.Leaf(buf[:want]) != leaves[i] {
			fail(ErrChunkMismatch{Index: i})
			break
		}
		// The read may have waited on a slow r: if a chunk failed or ctx
		// ended meanwhile, this chunk does not start either.
		if stopped() {
			break
		}
		wg.Add(1)
		go func(i int, payload []byte) {
			defer wg.Done()
			pos, err := uploadChunk(ctx, pc, p, res, up.FileID, i, up.StartPos+uint64(i), payload)
			mu.Lock()
			switch {
			case err != nil && failure == nil:
				failure = err
			case err == nil:
				committed[i-from] = true
				if pos != up.StartPos+uint64(i) {
					if w.Moved == nil {
						w.Moved = make(map[int]uint64)
					}
					w.Moved[i] = pos
				}
			}
			mu.Unlock()
			slots <- payload[:cap(payload)]
		}(i, buf[:want])
	}
	wg.Wait()
	w.Stored = runs(from, committed)
	return w, failure
}

// readFull reads len(buf) bytes of r as io.ReadFull does, but answers r's own
// error: io.ReadFull drops one that comes with buf's last bytes, and turns r
// ending cleanly inside buf into io.ErrUnexpectedEOF, which net/http's body
// itself returns when its connection ends before Content-Length.
func readFull(r io.Reader, buf []byte) (n int, err error) {
	for n < len(buf) && err == nil {
		var nn int
		nn, err = r.Read(buf[n:])
		n += nn
	}
	return n, err
}

// uploadChunk commits payload for chunk index i, starting at initialPos. On
// ErrNotCommitted it leaves the position to the layout and retries at a freshly
// re-tokened position, up to p.opts.ReTokenAttempts total attempts — after a
// backoff when a replica could not be reached, at once when it refused (a
// full node, a spent position). The first attempt but the last whose chain
// holds a replica in the write cooldown (unitPool.cooling) skips its write
// and re-tokens at once. Re-tokens are taken in turn: a chunk that
// re-tokens holds its upload's turn until it commits or gives up, so its
// fresh positions are consecutive, as with one chunk in flight, and walk the
// stripes — a node full or down costs it that stripe, not every attempt,
// however many chunks of the window met the node at once. Every attempt
// shares the chunk's one retry window (p.opts.RetryWindow, see
// writeReplica). Once they
// are spent its error wraps the last ErrNotCommitted, so the replica and its
// error reach the caller. A refused re-token fails the chunk with both the
// layout's error and the failed position's ErrNotCommitted wrapped. Any other
// error (e.g. a persistent wrong epoch or a resolve failure) is returned
// immediately.
func uploadChunk(ctx context.Context, pc *placement.Client, p *fileOp, res Resolver, fileID uint64, i int, initialPos uint64, payload []byte) (uint64, error) {
	pos := initialPos
	var nc ErrNotCommitted
	until := retryUntil(p.opts)
	pause := p.opts.RetryBackoff
	skipped := false
	turn := false
	defer func() {
		if turn {
			<-p.turn
		}
	}()
	for attempt := 1; attempt <= p.opts.ReTokenAttempts; attempt++ {
		// A chunk gave up on a replica of this chain lately: re-token at once
		// rather than wait it out, once, and not on the last attempt; the
		// later attempts write as ever.
		var cooling layout.NodeRef
		skip := false
		if !skipped && attempt < p.opts.ReTokenAttempts {
			cooling, skip = p.coolingChain(ctx, res, pos)
		}
		var werr error
		if skip {
			skipped = true
			werr = ErrNotCommitted{Pos: pos, Replica: cooling.Endpoint, Cause: errWriteCooldown}
		} else if werr = chainWriteUntil(ctx, p, res, pos, payload, until); werr == nil {
			return pos, nil
		}

		if !errors.As(werr, &nc) {
			// Hard error (persistent wrong epoch, resolve failure, ctx done):
			// re-tokening cannot help, so fail the upload.
			return 0, fmt.Errorf("transfer: upload chunk %d at pos %d: %w", i, pos, werr)
		}
		if err := p.checkOpen(); err != nil {
			// The Client was closed under the write: no fresh position can
			// be written either.
			return 0, fmt.Errorf("transfer: upload chunk %d: %w (%w)", i, err, nc)
		}

		// Not committed: leave this position to the layout (it stays issued to
		// this file and is released when the upload completes or expires) and,
		// unless this was the last attempt, retry at a fresh position.
		if attempt == p.opts.ReTokenAttempts {
			break
		}
		if isTransient(nc.Cause) {
			// The replica could not be reached, and a fresh position may well
			// be on its stripe too: give it a moment first.
			if err := sleepCtx(ctx, min(pause, p.opts.RetryMaxBackoff)); err != nil {
				return 0, fmt.Errorf("transfer: upload chunk %d: %w (%w)", i, err, nc)
			}
			pause = min(2*pause, p.opts.RetryMaxBackoff)
		}
		if !turn {
			select {
			case p.turn <- struct{}{}:
				turn = true
			case <-ctx.Done():
				return 0, fmt.Errorf("transfer: upload chunk %d: %w (%w)", i, ctx.Err(), nc)
			}
		}
		// Re-token for a fresh position, riding out what SubmitUpload and
		// CompleteUpload ride out: a layout restart, or a seal wave's or a
		// stripe down's refusal, which the layout marks retried (#212). They
		// resolve in moments — retry rather than fail the upload.
		newPos, terr := retoken(ctx, func(c context.Context) (uint64, error) {
			pos, capability, err := pc.Tokens(c, fileID, 1, p.auth)
			if err == nil {
				p.grant(pos, 1, capability)
			}
			return pos, err
		}, p.opts)
		if terr != nil {
			return 0, fmt.Errorf("transfer: upload chunk %d: re-token after failed pos %d: %w (%w)", i, pos, terr, nc)
		}
		pos = newPos
	}
	return 0, fmt.Errorf("transfer: upload chunk %d: not committed after %d attempts (last pos %d): %w", i, p.opts.ReTokenAttempts, pos, nc)
}

// errWriteCooldown is why a chunk did not write a position whose chain holds
// a replica in the write cooldown, re-tokening at once instead. No retry lifts
// it, so the re-token has no pause before it.
var errWriteCooldown = errors.New("transfer: a chunk gave up on this replica within the cooldown")

// coolingChain is the replica of pos's chain in the write cooldown, if any. A
// position that cannot be resolved has none: its write meets the error.
func (p *fileOp) coolingChain(ctx context.Context, res Resolver, pos uint64) (layout.NodeRef, bool) {
	_, replicas, err := res.Resolve(ctx, pos)
	if err != nil {
		return layout.NodeRef{}, false
	}
	return p.cooled(replicas)
}

// storedChunks tells an upload which of its chunks, at positions, are
// already stored, so that only the rest are written. The layout is asked, by
// a CompleteUpload of every chunk's position carrying auth, which positions
// do not hold the chunk's leaf as DATA on every replica — the probe an upload
// completes with — and a chunk whose position it does not name is stored. An
// AVAILABLE answer means every chunk is, and the upload is complete (an
// earlier attempt missed only the completion). Unless always, a read of the
// first position's head decides first: a fresh reservation (an EMPTY head)
// asks nothing and has nothing stored, and a head that cannot be read is
// errHeadUnread. A failure to ask is returned as it is, for the caller to
// judge. CompleteUpload takes every chunk's position or none, so the question
// cannot be asked in pieces; its answer, one failure per replica of each
// missing position, can outgrow one message for a large file.
func storedChunks(ctx context.Context, cli layoutv1.LayoutServiceClient, p *fileOp, res Resolver, auth *layoutv1.RelayAuthorization, fileID uint64, positions []uint64, always bool) (stored []bool, available bool, err error) {
	n := len(positions)
	if n == 0 {
		return nil, false, nil
	}
	if !always {
		head := positions[0]
		epoch, replicas, err := res.Resolve(ctx, head)
		if err != nil {
			return nil, false, fmt.Errorf("%w: %w", errHeadUnread, err)
		}
		if len(replicas) == 0 {
			return nil, false, fmt.Errorf("%w: resolve pos %d: no replicas", errHeadUnread, head)
		}
		if _, state, err := readOneReplica(ctx, p, epoch, replicas[0], head, p.chunkSize); err != nil {
			return nil, false, fmt.Errorf("%w: read pos %d on %s: %w", errHeadUnread, head, replicas[0].Endpoint, err)
		} else if state == storagev1.EntryState_ENTRY_STATE_EMPTY {
			return nil, false, nil
		}
	}
	var resp *layoutv1.CompleteUploadResponse
	if err := retryControlPlane(ctx, p.opts, "begin: which chunks are stored", isCompleteTransient, func(c context.Context) error {
		var e error
		resp, e = cli.CompleteUpload(c, &layoutv1.CompleteUploadRequest{FileId: fileID, Positions: positions, Authorization: auth})
		return e
	}); err != nil {
		return nil, false, fmt.Errorf("ask the layout: %w", err)
	}
	if resp.Status == layoutv1.FileStatus_FILE_STATUS_AVAILABLE {
		return nil, true, nil
	}
	if resp.Status != layoutv1.FileStatus_FILE_STATUS_PENDING || len(resp.Failures) == 0 {
		return nil, false, fmt.Errorf("the layout answered %s with %d failures", resp.Status, len(resp.Failures))
	}
	chunk := make(map[uint64]int, n)
	stored = make([]bool, n)
	for i, pos := range positions {
		chunk[pos] = i
		stored[i] = true
	}
	for _, f := range resp.Failures {
		if i, ok := chunk[f.Position]; ok {
			stored[i] = false
		}
	}
	return stored, false, nil
}

// errHeadUnread is storedChunks failing to read the first chunk's head, the
// read deciding whether to ask the layout at all.
var errHeadUnread = errors.New("the first chunk's head could not be read")

// ProbeFailureInfo is a client-friendly copy of one layoutv1.ProbeFailure: the
// position CompleteUpload could not verify as durably written, the endpoint
// that was probed for it, and one of: the entry state observed there ("EMPTY"
// or "HOLE"), Unreachable if the endpoint could not be probed at all,
// EpochBehind if it answered at an epoch behind the published layout — it
// missed a seal wave and the layout is sealing it forward, so a later retry
// is expected to find it serving — or HashMismatch if it holds DATA whose
// leaf is not the file's chunk hash there: other bytes than the data hash
// commits to, which no retry of the same positions can change. State is empty
// when Unreachable or EpochBehind, and "DATA" with HashMismatch.
type ProbeFailureInfo struct {
	Position     uint64
	Endpoint     string
	State        string
	Unreachable  bool
	EpochBehind  bool
	HashMismatch bool
}

// ErrNotAvailable reports that CompleteUpload still reported the file PENDING
// after Attempts tries (Options.CompleteAttempts). FileID is always set — even
// though the upload did not reach AVAILABLE, the chunks were written and the
// reservation is intact, so a later SubmitUpload for the same (user, data
// hash) will resume it (same file_id, same start_pos) rather than starting
// over; the caller can retry CompleteUpload directly, or resubmit via
// UploadFile again.
type ErrNotAvailable struct {
	FileID   uint64
	Attempts int
	Failures []ProbeFailureInfo
}

func (e ErrNotAvailable) Error() string {
	return fmt.Sprintf("transfer: file %d not available after %d CompleteUpload attempts: %d failing position(s)",
		e.FileID, e.Attempts, len(e.Failures))
}

// HashMismatch reports whether a replica holds other bytes than the file's
// chunk at one of its positions: final, the first thing a caller checks. A
// position is written once, so no write of the same chunks changes it; the
// user deletes the file and uploads it again.
func (e ErrNotAvailable) HashMismatch() bool {
	return slices.ContainsFunc(e.Failures, func(f ProbeFailureInfo) bool { return f.HashMismatch })
}

// Missing is the positions some replica holds no chunk at, EMPTY or HOLE,
// each once, ascending: the next thing a caller checks. Their chunks are to
// be written again, a HOLE's elsewhere, for the position is fenced and the
// chunk's write re-tokens.
func (e ErrNotAvailable) Missing() []uint64 {
	var out []uint64
	for _, f := range e.Failures {
		if f.State == "EMPTY" || f.State == "HOLE" {
			out = append(out, f.Position)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Unreachable reports whether every failure is a replica the probe could not
// reach or one behind the published epoch: nothing to write again, and a
// later completion may find them serving.
func (e ErrNotAvailable) Unreachable() bool {
	for _, f := range e.Failures {
		if !f.Unreachable && !f.EpochBehind {
			return false
		}
	}
	return len(e.Failures) > 0
}

// UploadFile uploads r (size bytes) on behalf of user through the layout
// service's dedup/resume-aware path, over c's connections: the three steps a
// relayer runs from different processes, Begin, WriteChunks and Complete, in
// one.
//
// r is read twice: once to compute its data hash and chunk hashes (verifying
// it yields exactly size bytes — a short or long reader is a hard error, caught
// before SubmitUpload; only the layout's chunk size is fetched first, since
// the hash commits to it), then again, seeking to each run of chunks left to
// write, to produce them. A file of more than layout.MaxChunksPerFile chunks
// is refused before r is read: its lists could not travel in one message. r
// must therefore support seeking (e.g. an *os.File or a *bytes.Reader over an
// in-memory buffer) — hence io.ReadSeeker.
//
// Begin's answer drives what happens next:
//
//   - Dedup: the user already has a file with this data hash, which commits
//     to the content, the size and the chunk size. UploadFile performs no
//     writes and returns its file id with a Manifest holding only DataHash:
//     this call chunked nothing of its own, so it has no positions or
//     ChunkSize to report. The stored file's manifest is FileManifest's.
//   - Miss or resume: the missing chunks are written from the reservation's
//     start — a fresh reservation for a miss, the SAME reservation as the
//     incomplete prior attempt for a resume — cut at the chunk size the hashes
//     were computed at, which the layout's must repeat (a layout cutting at
//     another size would hold chunks the data hash does not describe). A
//     resume writes only the chunks some replica does not hold, or every
//     chunk when Begin cannot learn which (see Begin); one replayed anyway at
//     a position that holds it is a no-op: chainWrite's write-once handling
//     treats an AlreadyExists with identical bytes as committed. A resume
//     whose every chunk is stored is completed by Begin's probe, and
//     UploadFile returns its manifest without writing.
//
// Once its chunks are written, Complete completes the upload: AVAILABLE
// finishes it (fileID, the resulting Manifest, nil error); still PENDING
// after Options.CompleteAttempts, UploadFile returns the Manifest it built
// (the chunks ARE written; only the availability check failed, so the
// manifest is useful for a manual retry) together with
// ErrNotAvailable{FileID, Failures} describing the last attempt's failures.
//
// In secure mode (the default) c's Options must carry the user's UserKey: node
// dials present its certificate, and a secure node writes only for the writer
// the upload's write capability names.
//
// It starts from the current layout: a file is cut and placed as the layout
// stands when it is submitted, and the connections of the nodes the layout no
// longer names are closed. SubmitUpload/CompleteUpload themselves are single
// RPCs issued directly against ctx, with no extra timeout layered on top.
func (c *Client) UploadFile(ctx context.Context, user string, r io.ReadSeeker, size int64) (fileID uint64, m Manifest, err error) {
	return c.upload(ctx, user, r, size, nil, nil)
}

// upload is UploadFile, and with kv set UploadRecord: kv rides on the
// SubmitUploadRequest, marking the upload as a KV record. With want set, r
// must hash to it: bytes that hash otherwise are ErrChanged, before
// SubmitUpload.
func (c *Client) upload(ctx context.Context, user string, r io.ReadSeeker, size int64, kv *layoutv1.KVRecordSpec, want []byte) (fileID uint64, m Manifest, err error) {
	if err := c.checkUploader("upload file"); err != nil {
		return 0, Manifest{}, err
	}
	opts, pc := c.opts, c.pc

	var chunkSize int64
	if err := retryControlPlane(ctx, opts, "upload file: chunk size", isTransient, func(rctx context.Context) error {
		if err := c.resolver().Refresh(rctx); err != nil {
			return err
		}
		var cerr error
		chunkSize, cerr = pc.ChunkSize(rctx)
		return cerr
	}); err != nil {
		return 0, Manifest{}, fmt.Errorf("transfer: upload file: chunk size: %w", err)
	}
	// Each of the file's lists must travel in one message: a file of more
	// chunks could not even submit its chunk hashes. Refuse it before reading
	// a byte, naming the limit, not at the transport after hashing it all.
	if n, err := NumChunks(size, chunkSize); err == nil && n > layout.MaxChunksPerFile {
		return 0, Manifest{}, fmt.Errorf("transfer: upload file: %d bytes is %d chunks of %d bytes, more chunks than one message carries (layout.MaxChunksPerFile = %d); at most %d bytes at this chunk size",
			size, n, chunkSize, layout.MaxChunksPerFile, int64(layout.MaxChunksPerFile)*chunkSize)
	}
	sum, err := datahash.Compute(r, size, chunkSize)
	if err != nil {
		return 0, Manifest{}, fmt.Errorf("transfer: upload file: hash: %w", err)
	}
	if want != nil && !bytes.Equal(sum.DataHash[:], want) {
		return 0, Manifest{}, fmt.Errorf("transfer: upload file: %w: they hash to %x, not %x", ErrChanged, sum.DataHash, want)
	}
	chunkHashes := datahash.Pack(sum.Leaves)

	b, err := c.begin(ctx, nil, user, size, sum.DataHash[:], sum.Leaves, false, nil, kv)
	if err != nil {
		return 0, Manifest{}, fmt.Errorf("transfer: upload file: %w", err)
	}
	fileID = b.FileID
	if b.ChunkSize != chunkSize {
		return fileID, Manifest{}, fmt.Errorf("transfer: upload file: the layout cut at %d bytes after GetLayout reported %d", b.ChunkSize, chunkSize)
	}
	if b.Dedup && !b.Completed {
		if kv != nil {
			return 0, Manifest{}, fmt.Errorf("transfer: upload record: the layout deduped a KV record onto file %d; a record is never deduped", fileID)
		}
		return fileID, Manifest{DataHash: hex.EncodeToString(sum.DataHash[:])}, nil
	}
	positions, err := c.writeMissing(ctx, b.Upload, b.Missing, sum.Leaves, r)
	if err != nil {
		return fileID, Manifest{}, fmt.Errorf("transfer: upload file: %w", err)
	}

	m = Manifest{ChunkSize: b.ChunkSize, FileSize: size, Positions: positions,
		DataHash: hex.EncodeToString(sum.DataHash[:]), ChunkHashes: chunkHashes}
	if err := m.Validate(); err != nil {
		return fileID, Manifest{}, fmt.Errorf("transfer: upload file: %w", err)
	}
	if b.Completed {
		return fileID, m, nil
	}

	if err := c.Complete(ctx, nil, fileID, positions); err != nil {
		return fileID, m, err
	}
	return fileID, m, nil
}

// writeMissing writes the upload's missing chunks, read again from r, the
// whole file, one run at a time, and answers where each of the file's chunks
// is: StartPos+i, or where it moved. The run ending at the file's end reads r
// to its end, so a file that grew since it was hashed is refused, as is one
// that shrank or changed.
func (c *Client) writeMissing(ctx context.Context, up Upload, missing []ChunkRange, leaves []datahash.Hash, r io.ReadSeeker) ([]uint64, error) {
	positions := make([]uint64, len(leaves))
	for i := range positions {
		positions[i] = up.StartPos + uint64(i)
	}
	for _, rg := range missing {
		if _, err := r.Seek(int64(rg.From)*up.ChunkSize, io.SeekStart); err != nil {
			return nil, fmt.Errorf("seek to chunk %d: %w", rg.From, err)
		}
		var part io.Reader = r
		if rg.To < len(leaves) {
			part = io.LimitReader(r, int64(rg.To-rg.From)*up.ChunkSize)
		}
		w, err := c.WriteChunks(ctx, nil, up, rg.From, leaves, part)
		for i, pos := range w.Moved {
			positions[i] = pos
		}
		var mismatch ErrChunkMismatch
		switch {
		case errors.As(err, &mismatch):
			return nil, fmt.Errorf("chunk %d changed since it was hashed: the file was modified during the upload", mismatch.Index)
		case errors.Is(err, ErrPartMisaligned):
			return nil, fmt.Errorf("the reader no longer yields the %d bytes it was hashed from: %w", up.FileSize, err)
		case err != nil:
			return nil, err
		case len(w.Stored) != 1 || w.Stored[0] != rg:
			end := rg.From
			if len(w.Stored) > 0 {
				end = w.Stored[len(w.Stored)-1].To
			}
			return nil, fmt.Errorf("the reader ended at chunk %d, before the declared size %d", end, up.FileSize)
		}
	}
	return positions, nil
}

// FileManifest builds the manifest of the stored file fileID from the
// layout's GetFile, at the layout's chunk size, riding out a layout restart as
// UploadFile's control-plane calls do. option is as in UploadFile.
func FileManifest(ctx context.Context, conn grpc.ClientConnInterface, fileID uint64, option ...Options) (Manifest, error) {
	opts, err := resolveOptions(option)
	if err != nil {
		return Manifest{}, err
	}
	var resp *layoutv1.GetFileResponse
	if err := retryControlPlane(ctx, opts, "file manifest: get file", isTransient, func(c context.Context) error {
		var e error
		resp, e = layoutv1.NewLayoutServiceClient(conn).GetFile(c, &layoutv1.GetFileRequest{FileId: fileID})
		return e
	}); err != nil {
		return Manifest{}, fmt.Errorf("transfer: file %d: get file: %w", fileID, err)
	}
	var chunkSize int64
	if err := retryControlPlane(ctx, opts, "file manifest: chunk size", isTransient, func(c context.Context) error {
		var e error
		chunkSize, e = placement.New(conn).ChunkSize(c)
		return e
	}); err != nil {
		return Manifest{}, fmt.Errorf("transfer: file %d: chunk size: %w", fileID, err)
	}
	m := Manifest{ChunkSize: chunkSize, FileSize: resp.GetFileSize(), Positions: resp.GetPositions(),
		DataHash: hex.EncodeToString(resp.GetDataHash()), ChunkHashes: resp.GetChunkHashes()}
	if err := m.Validate(); err != nil {
		return Manifest{}, fmt.Errorf("transfer: file %d: %w", fileID, err)
	}
	return m, nil
}

// toProbeFailureInfo converts the wire ProbeFailure slice from a
// CompleteUploadResponse into the dependency-free ProbeFailureInfo slice
// carried by ErrNotAvailable. A nil/empty input returns nil.
func toProbeFailureInfo(failures []*layoutv1.ProbeFailure) []ProbeFailureInfo {
	if len(failures) == 0 {
		return nil
	}
	out := make([]ProbeFailureInfo, len(failures))
	for i, f := range failures {
		out[i] = ProbeFailureInfo{
			Position:     f.Position,
			Endpoint:     f.Endpoint,
			State:        f.State,
			Unreachable:  f.Unreachable,
			EpochBehind:  f.EpochBehind,
			HashMismatch: f.HashMismatch,
		}
	}
	return out
}

// Download reassembles the file described by m into w, over c's connections
// and from c's cached layout: a reader needs no layout service while that
// layout still places m (a stale one is refreshed at the first node that
// answers WRONG_EPOCH). It reads chunks
// concurrently (bounded by opts.DownloadConcurrency) and writes each to w as
// soon as every chunk before it is written, so the output is byte-identical to
// the uploaded file regardless of completion order, and at most
// opts.DownloadConcurrency chunks are held in memory. The first chunk that
// cannot be read cancels the remaining reads and is returned; the chunks
// before it may already be in w, so a caller writing to a file should discard
// it on error.
//
// The file is checked chunk by chunk: m.Validate proves the manifest's
// ChunkHashes produce its DataHash, and each chunk must hash to its leaf, so a
// replica serving other bytes is skipped like an unreachable one and a chunk
// no replica can serve fails with ErrChunkUnavailable. No unverified byte
// reaches w.
func (c *Client) Download(ctx context.Context, m Manifest, w io.Writer) error {
	if err := c.pool.checkOpen(); err != nil {
		return err
	}
	if err := m.Validate(); err != nil {
		return fmt.Errorf("transfer: download: %w", err)
	}
	leaves, err := datahash.Unpack(m.ChunkHashes)
	if err != nil {
		return fmt.Errorf("transfer: download: %w", err)
	}
	return c.downloadChunks(ctx, [][]uint64{m.Positions}, leaves, m.ChunkSize, m.FileSize, 0, len(m.Positions), w)
}

// ErrChunkUnavailable reports a chunk no replica of any copy could serve with
// bytes matching its leaf hash. Tried names every replica tried, copy by copy,
// with the position read and the answer: unreachable, EMPTY or HOLE, or bytes
// failing the leaf check. It wraps each copy's read error, so errors.As still
// finds an ErrMissingChunk.
type ErrChunkUnavailable struct {
	Index int
	Tried []string
	errs  []error
}

func (e ErrChunkUnavailable) Error() string {
	return fmt.Sprintf("transfer: chunk %d: no replica served it (tried %s)", e.Index, strings.Join(e.Tried, "; "))
}

func (e ErrChunkUnavailable) Unwrap() []error { return e.errs }

// DownloadByHash downloads the file whose data hash is dataHash from any
// AVAILABLE copy the layout lists, checking every chunk against its leaf as it
// arrives. The layout's chunk-hash list is refused unless it produces
// dataHash. A chunk that fails on one replica is read from the next, then from
// the same chunk of the next copy; one no replica of any copy can serve fails
// with ErrChunkUnavailable. No unverified byte reaches w. A hash with no
// AVAILABLE copy fails with the layout's NotFound. Like UploadFile, it reads
// from the current layout, closing the connections of nodes it no longer
// names.
func (c *Client) DownloadByHash(ctx context.Context, dataHash []byte, w io.Writer) error {
	f, err := c.FileByHash(ctx, dataHash)
	if err != nil {
		return err
	}
	if err := retryControlPlane(ctx, c.opts, "download: layout", isTransient, c.resolver().Refresh); err != nil {
		return fmt.Errorf("transfer: download: layout: %w", err)
	}
	return c.ReadRange(ctx, f, 0, f.FileSize, w)
}

// downloadChunks fetches chunks [lo, hi) of a fileSize-byte file, cut at
// chunkSize, from copies (each a positions list in chunk order, all holding
// the same bytes) and writes each to w as soon as it is the next in order.
// Chunk i is read from copies[0][i], then copies[1][i], and so on until one
// serves it; a payload must hash to leaves[i] to count. A chunk no copy
// serves fails the download with ErrChunkUnavailable, cancelling the other
// reads; the chunks before it may already be in w. A done ctx ends it
// with ctx's error. At most opts.DownloadConcurrency chunks are held at once,
// fetched or in flight, so memory does not grow with the file.
func (c *Client) downloadChunks(ctx context.Context, copies [][]uint64, leaves []datahash.Hash, chunkSize, fileSize int64, lo, hi int, w io.Writer) error {
	opts := c.opts
	n := hi - lo
	if n <= 0 {
		return nil // no chunk: nothing to fetch or write
	}

	p := c.pool.op(chunkSize)
	res := c.resolver()

	// Workers fetch chunks in index order and hand each to this goroutine,
	// which writes them in order. A slot is taken before a chunk is
	// dispatched and given back once it is written, so at most `window`
	// chunks are in flight or waiting their turn. errgroup is deliberately
	// not used: golang.org/x/sync is not a dependency of this (client) module.
	fetchCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	window := min(opts.DownloadConcurrency, n)
	type fetched struct {
		i    int
		data []byte
		err  error
	}
	results := make(chan fetched, window) // never blocks: at most window outstanding
	slots := make(chan struct{}, window)
	idxCh := make(chan int)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(idxCh)
		for i := lo; i < hi; i++ {
			select {
			case slots <- struct{}{}:
			case <-fetchCtx.Done():
				return
			}
			select {
			case idxCh <- i:
			case <-fetchCtx.Done():
				return
			}
		}
	}()
	for range window {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range idxCh {
				n := min(chunkSize, fileSize-int64(i)*chunkSize)
				data, err := readChunk(fetchCtx, p, res, copies, i, n, leaves)
				results <- fetched{i, data, err}
			}
		}()
	}
	defer func() {
		cancel() // releases a dispatcher waiting for a slot this loop no longer frees
		wg.Wait()
	}()

	// Each chunk passed its leaf check, which pins its bytes but not that
	// they are the length the file's sizes give the chunk: an uploader's
	// leaves may cut the file otherwise. Each length is checked here, before
	// the chunk's bytes reach w.
	held := make(map[int][]byte, window)
	for next := lo; next < hi; {
		// Once ctx is done the dispatcher stops, so with no read in flight no
		// result is coming: wait on ctx too.
		var r fetched
		select {
		case r = <-results:
		case <-fetchCtx.Done():
			return fmt.Errorf("transfer: download: %w", ctx.Err())
		}
		if r.err != nil {
			return r.err
		}
		held[r.i] = r.data
		for data, ok := held[next]; ok; data, ok = held[next] {
			delete(held, next)
			if want := min(chunkSize, fileSize-int64(next)*chunkSize); int64(len(data)) != want {
				return fmt.Errorf("transfer: download chunk %d: length %d, want %d", next, len(data), want)
			}
			if _, err := w.Write(data); err != nil {
				return fmt.Errorf("transfer: download: write chunk %d: %w", next, err)
			}
			next++
			<-slots
		}
	}
	return nil
}

// readChunk reads chunk i, n bytes long, from the first copy that serves it,
// checked against leaves[i]. When none does it returns ErrChunkUnavailable
// naming every replica tried; when ctx is done it returns ctx's error, since
// the other copies would fail the same way.
func readChunk(ctx context.Context, p *fileOp, res Resolver, copies [][]uint64, i int, n int64, leaves []datahash.Hash) ([]byte, error) {
	want := leaves[i]
	verify := func(b []byte) bool { return datahash.Leaf(b) == want }
	unavailable := ErrChunkUnavailable{Index: i}
	for _, positions := range copies {
		pos := positions[i]
		data, err := chainRead(ctx, p, res, pos, n, verify)
		if err == nil {
			return data, nil
		}
		if ctx.Err() != nil {
			return nil, fmt.Errorf("transfer: download chunk %d at pos %d: %w", i, pos, ctx.Err())
		}
		unavailable.Tried = append(unavailable.Tried, triedReplicas(pos, err)...)
		unavailable.errs = append(unavailable.errs, err)
	}
	return nil, unavailable
}

// triedReplicas renders what one chainRead of pos tried, one entry per replica
// when the error names them.
func triedReplicas(pos uint64, err error) []string {
	var ex *replicasExhausted
	if errors.As(err, &ex) {
		out := make([]string, len(ex.tried))
		for i, a := range ex.tried {
			out[i] = fmt.Sprintf("pos %d on %s: %s", pos, a.endpoint, a.outcome)
		}
		return out
	}
	var missing ErrMissingChunk
	if errors.As(err, &missing) {
		return []string{fmt.Sprintf("pos %d on %s: %s at the commit point", pos, missing.Tail, missing.State)}
	}
	return []string{fmt.Sprintf("pos %d: %v", pos, err)}
}
