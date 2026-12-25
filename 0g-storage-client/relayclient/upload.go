package relayclient

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relaywire"
)

// ErrNotAvailable marks an upload whose chunks were written but which the
// relayer could not complete: replicas still unreachable or behind after its
// wait, or still missing chunks after Options.CompleteAttempts completions.
// Its file and reservation survive: running the same upload again resumes
// it. A replica holding other bytes (HASH_MISMATCH) is one too, as a direct
// completion's transfer.ErrNotAvailable is (relayer-design.md §6.5), but
// final: positions are written once, so the user deletes the file and
// uploads it again.
var ErrNotAvailable = errors.New("relayclient: the upload is not yet available")

// Begun is what Begin answers: the upload's file, its reservation's first
// position, the chunks it is cut into, whether the content is stored and
// whether this begin's probe completed the upload, the write permission its
// parts carry (none on a dedup), and the chunks not yet stored. A dedup the
// begin did not complete names no position.
type Begun struct {
	FileID, StartPos uint64
	ChunkSize        int64
	Chunks           int
	Dedup, Completed bool
	Capability       []byte
	Missing          relaywire.ChunkRanges
}

// uploadStatement is the Upload statement over a file of size bytes with
// dataHash, for as's owner under its label, for a signedAt: what every call
// of one upload is signed with.
func uploadStatement(as transfer.As, size int64, dataHash []byte) func(uint64) relayauth.Statement {
	return func(signedAt uint64) relayauth.Statement {
		return relayauth.Statement{Kind: relayauth.Upload, Owner: as.Owner, Label: as.Label, DataHash: [32]byte(dataHash), FileSize: uint64(size), SignedAt: signedAt}
	}
}

// Begin is POST /v1/uploads (relayer-design.md §5.1) for the size-byte file
// with dataHash and leaves, for as's owner under its label, both named in
// the body and signed: it reserves the file, resumes it (resume, or a
// non-empty moved map, has the relayer probe which chunks are stored, the
// moved ones where they moved), or answers a dedup. An answer cutting the
// file into other chunks than its leaves, or naming missing chunks outside
// them, is ErrMalformedAnswer.
func (c *Client) Begin(ctx context.Context, as transfer.As, size int64, dataHash []byte, leaves []datahash.Hash, resume bool, moved map[int]uint64) (Begun, error) {
	if err := c.signing(ctx); err != nil {
		return Begun{}, err
	}
	body, err := json.Marshal(relaywire.BeginRequest{FileSize: &size, DataHash: relaywire.Hash(dataHash), ChunkHashes: datahash.Pack(leaves), Resume: resume, Moved: moved,
		Owner: as.Owner, Label: as.Label})
	if err != nil {
		return Begun{}, err
	}
	var a relaywire.Begun
	r := request{method: http.MethodPost, path: "v1/uploads", body: body, header: map[string]string{"Content-Type": contentJSON}, statement: uploadStatement(as, size, dataHash)}
	if err := c.retrying(ctx, func() error { return c.do(ctx, r, &a) }); err != nil {
		return Begun{}, err
	}
	if a.Chunks != len(leaves) {
		return Begun{}, fmt.Errorf("%w: begin: %d chunks, for a file of %d", ErrMalformedAnswer, a.Chunks, len(leaves))
	}
	if err := a.Missing.Check(len(leaves)); err != nil {
		return Begun{}, fmt.Errorf("%w: begin: missing %w", ErrMalformedAnswer, err)
	}
	return Begun{FileID: uint64(a.FileID), StartPos: uint64(a.StartPos), ChunkSize: a.ChunkSize, Chunks: a.Chunks, Dedup: a.Dedup, Completed: a.Completed, Capability: a.Capability, Missing: a.Missing}, nil
}

// Part is PUT /v1/uploads/{fileId}/chunks/{from} (§5.3): the bytes of
// consecutive chunks from chunk from, carrying the write permission, signed
// over the size-byte file with dataHash for as, as its begin was. It is made
// once: a part that ends early answers an *Error with what it stored and
// moved, for the caller to send the rest.
func (c *Client) Part(ctx context.Context, as transfer.As, size int64, dataHash []byte, fileID uint64, from int, capability, chunks []byte) (relaywire.Written, error) {
	var a relaywire.Written
	r := request{method: http.MethodPut, path: "v1/uploads/" + strconv.FormatUint(fileID, 10) + "/chunks/" + strconv.Itoa(from), body: chunks,
		header:    map[string]string{"Content-Type": "application/octet-stream", "X-0G-Capability": base64Std(capability)},
		statement: uploadStatement(as, size, dataHash)}
	if err := c.do(ctx, r, &a); err != nil {
		return relaywire.Written{}, err
	}
	return a, nil
}

// Complete is POST /v1/uploads/{fileId}/complete (§5.5), with where the
// chunks that moved landed, signed for as, as its begin was.
func (c *Client) Complete(ctx context.Context, as transfer.As, size int64, dataHash []byte, fileID uint64, moved map[int]uint64) error {
	body, err := json.Marshal(relaywire.CompleteRequest{Moved: moved})
	if err != nil {
		return err
	}
	r := request{method: http.MethodPost, path: "v1/uploads/" + strconv.FormatUint(fileID, 10) + "/complete", body: body,
		header: map[string]string{"Content-Type": contentJSON}, statement: uploadStatement(as, size, dataHash)}
	return c.retrying(ctx, func() error { return c.do(ctx, r, nil) })
}

// UploadFile uploads size bytes of r through the relayer (relayer-design.md
// §5) and answers its file id and manifest: the chunk size, the size and the
// hashes, as transfer.UploadFile writes it. A dedup answers the manifest the
// client computed, marked Dedup. It hashes r at the relayer's chunk size,
// begins, sends the
// chunks not yet stored in parts of at most the relayer's largest part
// (Options.PartBytes may cap them), one after another, and completes. Each
// byte leaves the client once: the relayer writes it to every replica.
//
// A part that ended early is sent again for the chunks it did not store,
// after its Retry-After or the backoff, for up to Options.Wait from the
// first failure since a part last stored a chunk. A stale permission, or
// Options.Rebegin of upload, begins again with the moved map, which only the
// client knows; a map the relayer refuses is dropped, and the chunks it
// named are written again. A completion that finds chunks missing sends them
// and completes again, up to Options.CompleteAttempts; one the relayer
// cannot complete is ErrNotAvailable, with the manifest so far. Running a
// failed upload again resumes it.
func (c *Client) UploadFile(ctx context.Context, r io.ReaderAt, size int64) (fileID uint64, m transfer.Manifest, err error) {
	return c.UploadFileAs(ctx, r, size, transfer.As{})
}

// UploadFileAs is UploadFile for as: the file is as.Owner's, under as.Label,
// both signed with every call, and a dedup answers a file of that owner's
// under that label only.
func (c *Client) UploadFileAs(ctx context.Context, r io.ReaderAt, size int64, as transfer.As) (fileID uint64, m transfer.Manifest, err error) {
	return c.upload(ctx, r, size, nil, as)
}

// UploadLabelled is UploadFileAs for owner ("" for the key's own account)
// under label, answering the file id alone.
func (c *Client) UploadLabelled(ctx context.Context, owner string, label []byte, r io.ReaderAt, size int64) (fileID uint64, err error) {
	fileID, _, err = c.UploadFileAs(ctx, r, size, transfer.As{Owner: owner, Label: label})
	return fileID, err
}

// The client is the files an object is stored on through the relayer: one
// user's, uploaded, read and deleted a file at a time.
var _ transfer.Files = (*Client)(nil)

// Limits are the relayer's chunk size and the largest file its layout takes,
// from /v1/info: what an object's piece size follows from. An object's
// upload asks them first, so the client's key and the relayer's signing
// domain are checked here too, as UploadFile checks them, before anything is
// hashed.
func (c *Client) Limits(ctx context.Context) (chunkSize, maxFileSize int64, err error) {
	info, err := c.Info(ctx)
	if err == nil {
		err = c.signing(ctx)
	}
	if err != nil {
		return 0, 0, fmt.Errorf("relayclient: limits: %w", err)
	}
	return info.ChunkSize, info.MaxFileSize, nil
}

// Upload uploads size bytes of r as UploadFile does, a file that must hash to
// dataHash: bytes that hash otherwise are transfer.ErrChanged, refused before
// the upload begins, so nothing is signed for them or billed.
func (c *Client) Upload(ctx context.Context, r io.ReaderAt, size int64, dataHash []byte) error {
	_, _, err := c.upload(ctx, r, size, dataHash, transfer.As{})
	return err
}

// upload is UploadFileAs; with want set, r must hash to it before the upload
// begins.
func (c *Client) upload(ctx context.Context, r io.ReaderAt, size int64, want []byte, as transfer.As) (fileID uint64, m transfer.Manifest, err error) {
	info, err := c.Info(ctx)
	if err == nil {
		err = c.signing(ctx) // before the file is hashed, from the domain info named
	}
	if err != nil {
		return 0, transfer.Manifest{}, fmt.Errorf("relayclient: upload: %w", err)
	}
	if size > info.MaxFileSize {
		return 0, transfer.Manifest{}, fmt.Errorf("relayclient: upload: %d bytes is more than the largest file the layout takes, %d bytes", size, info.MaxFileSize)
	}
	// One byte past size is read too: a file that grew since its size was
	// taken is refused, as transfer.UploadFile refuses it.
	sum, err := datahash.Compute(io.NewSectionReader(r, 0, size+1), size, info.ChunkSize)
	if err != nil {
		return 0, transfer.Manifest{}, fmt.Errorf("relayclient: upload: hash: %w", err)
	}
	if want != nil && !bytes.Equal(sum.DataHash[:], want) {
		return 0, transfer.Manifest{}, fmt.Errorf("relayclient: upload: %w: they hash to %x, not %x", transfer.ErrChanged, sum.DataHash, want)
	}
	partBytes := info.MaxPartBytes
	if c.opts.PartBytes > 0 {
		partBytes = min(partBytes, c.opts.PartBytes)
	}
	u := &upload{c: c, as: as, r: r, size: size, sum: sum, chunkSize: info.ChunkSize, partChunks: max(1, int(partBytes/info.ChunkSize)), moved: map[int]uint64{}}
	return u.run(ctx)
}

// base64Std is b in standard, padded base64, as the API spells permissions.
func base64Std(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

// waitFor waits d, or until ctx ends.
func waitFor(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// part is chunks [from, to) to send, and the times sending them failed in a
// way that may pass.
type part struct{ from, to, tries int }

// upload is one upload through the relayer: its file and permission from the
// last begin, the chunks known stored, and the moved map, where the chunks
// that could not take their reservation position landed. No RPC says which
// chunk a re-tokened position holds, so the client keeps the map and sends it
// with complete and on every begin after the first (relayer-design.md §5.4).
type upload struct {
	c          *Client
	as         transfer.As
	r          io.ReaderAt
	size       int64
	sum        datahash.Result
	chunkSize  int64
	partChunks int

	begun   Begun
	begunAt time.Time
	moved   map[int]uint64
	stored  []bool
	// progressed is whether a part stored a chunk since the last begin, and
	// failingSince when a part first failed since one last did, which the
	// wait for parts to store again runs from.
	progressed   bool
	failingSince time.Time
}

func (u *upload) run(ctx context.Context) (uint64, transfer.Manifest, error) {
	missing, err := u.begin(ctx, false)
	if err != nil {
		return 0, transfer.Manifest{}, err
	}
	// A dedup is content stored before this upload: the first begin's, unless
	// its probe completed the upload. A dedup a later begin answers is this
	// upload completed, by a completion whose answer was lost or a racing
	// call, and has its manifest.
	dedup := u.begun.Dedup && !u.begun.Completed
	completions, stale := 0, 0
	for {
		if u.begun.Dedup && dedup {
			return u.begun.FileID, transfer.Manifest{ChunkSize: u.chunkSize, FileSize: u.size,
				DataHash: hex.EncodeToString(u.sum.DataHash[:]), ChunkHashes: datahash.Pack(u.sum.Leaves), Dedup: true}, nil
		}
		if u.begun.Dedup {
			m, err := u.manifest()
			return u.begun.FileID, m, err
		}
		again, err := u.send(ctx, missing)
		if err != nil {
			return u.begun.FileID, transfer.Manifest{}, err
		}
		if again {
			// Begins whose permission the relayer refuses before a part stores
			// anything, again and again, are a relayer misconfigured, not its
			// key rotating: give up rather than begin forever.
			if stale++; u.progressed {
				stale = 0
			}
			if stale >= u.c.opts.BeginAttempts {
				return u.begun.FileID, transfer.Manifest{}, fmt.Errorf("relayclient: upload of file %d: the relayer refused the write permission of %d begins in a row", u.begun.FileID, stale)
			}
			if missing, err = u.begin(ctx, true); err != nil {
				return u.begun.FileID, transfer.Manifest{}, err
			}
			continue
		}
		if n, _ := u.r.ReadAt(make([]byte, 1), u.size); n > 0 {
			return u.begun.FileID, transfer.Manifest{}, fmt.Errorf("relayclient: upload: the file grew during the upload: it holds more than the %d bytes hashed", u.size)
		}
		completions++
		err = u.c.Complete(ctx, u.as, u.size, u.sum.DataHash[:], u.begun.FileID, u.moved)
		var e *Error
		switch {
		case err == nil:
			m, err := u.manifest()
			return u.begun.FileID, m, err
		case !errors.As(err, &e):
			return u.begun.FileID, transfer.Manifest{}, err
		case e.Reason == "INCOMPLETE" && completions < u.c.opts.CompleteAttempts:
			// A replica lacks those chunks: send them, and complete again.
			if err := e.Missing.Check(len(u.stored)); err != nil {
				return u.begun.FileID, transfer.Manifest{}, fmt.Errorf("%w: complete: missing %w", ErrMalformedAnswer, err)
			}
			missing = e.Missing
			for _, r := range missing {
				for i := r.From; i < r.To; i++ {
					u.stored[i] = false
				}
			}
		case e.Reason == "INCOMPLETE" || e.Reason == "PROBE_UNREACHABLE" || e.Reason == "HASH_MISMATCH":
			m, merr := u.manifest()
			return u.begun.FileID, m, errors.Join(fmt.Errorf("%w: file %d, after %d completions", ErrNotAvailable, u.begun.FileID, completions), err, merr)
		case e.Reason == "NOT_PENDING" || e.Reason == "MOVED_INVALID":
			// Completed meanwhile, which a begin answers as a dedup; or a moved
			// map the relayer refuses, which the begin drops.
			if missing, err = u.begin(ctx, true); err != nil {
				return u.begun.FileID, transfer.Manifest{}, err
			}
		default:
			return u.begun.FileID, transfer.Manifest{}, err
		}
	}
}

// begin begins the upload, or again to resume it with the moved map. A moved
// map the relayer refuses names positions not issued to the file, a pending
// file the layout reclaimed say: the begin is made again without it, and the
// chunks it named are written again.
func (u *upload) begin(ctx context.Context, resume bool) (relaywire.ChunkRanges, error) {
	b, err := u.c.Begin(ctx, u.as, u.size, u.sum.DataHash[:], u.sum.Leaves, resume, u.moved)
	var e *Error
	if errors.As(err, &e) && e.Reason == "MOVED_INVALID" && len(u.moved) > 0 {
		clear(u.moved)
		b, err = u.c.Begin(ctx, u.as, u.size, u.sum.DataHash[:], u.sum.Leaves, true, u.moved)
	}
	if err != nil {
		return nil, fmt.Errorf("relayclient: upload: begin: %w", err)
	}
	if b.ChunkSize != u.chunkSize {
		return nil, fmt.Errorf("relayclient: upload: the relayer cut at %d bytes after /v1/info reported %d", b.ChunkSize, u.chunkSize)
	}
	u.begun, u.begunAt, u.progressed = b, time.Now(), false
	u.stored = make([]bool, len(u.sum.Leaves))
	for i := range u.stored {
		u.stored[i] = true
	}
	for _, r := range b.Missing {
		for i := r.From; i < r.To; i++ {
			u.stored[i] = false
		}
	}
	return b.Missing, nil
}

// send sends the chunks of missing in parts, one after another. A part that
// ended early is sent again for the chunks it did not store, after a pause,
// while that may pass, for up to Options.Wait from the first failure since a
// part last stored a chunk. It answers again once a part was refused for a
// stale permission or a completed upload, or the upload has run
// Options.Rebegin since it began.
func (u *upload) send(ctx context.Context, missing relaywire.ChunkRanges) (again bool, err error) {
	var queue []part
	for _, r := range missing {
		for i := r.From; i < r.To; i += u.partChunks {
			queue = append(queue, part{from: i, to: min(r.To, i+u.partChunks)})
		}
	}
	u.failingSince = time.Time{}
	for len(queue) > 0 {
		if time.Since(u.begunAt) >= u.c.opts.Rebegin {
			return true, nil
		}
		p := queue[0]
		left, again, err := u.part(ctx, p)
		if err != nil || again {
			return again, err
		}
		queue = append(left, queue[1:]...)
	}
	return false, nil
}

// part sends part p, its chunks each checked against its leaf first, and
// answers the parts left to send of it: none once every chunk is stored, or
// after a failure that may pass, the chunks it did not store.
func (u *upload) part(ctx context.Context, p part) ([]part, bool, error) {
	off := int64(p.from) * u.chunkSize
	buf := make([]byte, min(int64(p.to)*u.chunkSize, u.size)-off)
	if n, err := u.r.ReadAt(buf, off); n < len(buf) {
		return nil, false, fmt.Errorf("relayclient: upload: the file ended at byte %d, before its size %d: it was modified during the upload: %w", off+int64(n), u.size, err)
	}
	for i := p.from; i < p.to; i++ {
		chunk := buf[int64(i-p.from)*u.chunkSize : min(int64(i-p.from+1)*u.chunkSize, int64(len(buf)))]
		// Positions are written once: bytes other than those hashed could
		// never complete the file.
		if leaf := datahash.Leaf(chunk); !bytes.Equal(leaf[:], u.sum.Leaves[i][:]) {
			return nil, false, fmt.Errorf("relayclient: upload: chunk %d changed since it was hashed: the file was modified during the upload", i)
		}
	}
	w, err := u.c.Part(ctx, u.as, u.size, u.sum.DataHash[:], u.begun.FileID, p.from, u.begun.Capability, buf)
	if err == nil {
		return nil, false, u.record(w)
	}
	var e *Error
	if !errors.As(err, &e) {
		return nil, false, err
	}
	if rerr := u.record(relaywire.Written{Stored: e.Stored, Moved: e.Moved}); rerr != nil {
		return nil, false, rerr
	}
	if e.Reason == "CAPABILITY_STALE" || e.Reason == "NOT_PENDING" {
		return nil, true, nil
	}
	pause := max(e.RetryAfter, u.c.opts.backoff(p.tries))
	// The wait runs from the failure, not the last store: a part may have
	// been sending for longer than the wait before its connection dropped.
	if u.failingSince.IsZero() {
		u.failingSince = time.Now()
	}
	if !e.Transient() || time.Since(u.failingSince)+pause > u.c.opts.Wait {
		return nil, false, fmt.Errorf("relayclient: upload: part from chunk %d: %w", p.from, err)
	}
	if err := waitFor(ctx, pause); err != nil {
		return nil, false, err
	}
	var left []part
	for i := p.from; i < p.to; i++ {
		switch {
		case u.stored[i]:
		case len(left) > 0 && left[len(left)-1].to == i:
			left[len(left)-1].to++
		default:
			left = append(left, part{from: i, to: i + 1, tries: p.tries + 1})
		}
	}
	return left, false, nil
}

// record takes what a part committed: each chunk stored, and where it is,
// moved or at its reservation position again.
func (u *upload) record(w relaywire.Written) error {
	if err := w.Stored.Check(len(u.stored)); err != nil {
		return fmt.Errorf("%w: part: stored %w", ErrMalformedAnswer, err)
	}
	for _, r := range w.Stored {
		for i := r.From; i < r.To; i++ {
			if !u.stored[i] {
				u.progressed, u.failingSince = true, time.Time{}
			}
			u.stored[i] = true
			if pos, ok := w.Moved[i]; ok {
				u.moved[i] = pos
			} else {
				delete(u.moved, i)
			}
		}
	}
	return nil
}

// manifest is the upload's chunking and hashes, as transfer.UploadFile
// records it.
func (u *upload) manifest() (transfer.Manifest, error) {
	m := transfer.Manifest{ChunkSize: u.chunkSize, FileSize: u.size,
		DataHash: hex.EncodeToString(u.sum.DataHash[:]), ChunkHashes: datahash.Pack(u.sum.Leaves)}
	if err := m.Validate(); err != nil {
		return transfer.Manifest{}, fmt.Errorf("relayclient: upload: %w", err)
	}
	return m, nil
}
