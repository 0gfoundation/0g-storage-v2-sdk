package relayclient

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relaywire"
)

// Open is GET /v1/files/{dataHash}/info: the available file with dataHash,
// whose ranges the relayer streams. A file the relayer does not serve is
// transfer.ErrNoSuchFile.
func (c *Client) Open(ctx context.Context, dataHash []byte) (transfer.File, error) {
	return c.open(ctx, dataHash)
}

func (c *Client) open(ctx context.Context, dataHash []byte) (*file, error) {
	path := "v1/files/" + hex.EncodeToString(dataHash)
	var info relaywire.FileInfo
	err := c.retrying(ctx, func() error { return c.do(ctx, request{method: http.MethodGet, path: path + "/info"}, &info) })
	var e *Error
	if errors.As(err, &e) && e.Status == http.StatusNotFound {
		return nil, fmt.Errorf("%w: %w", transfer.ErrNoSuchFile, err)
	}
	if err != nil {
		return nil, err
	}
	if info.ChunkSize <= 0 || info.FileSize < 0 {
		return nil, fmt.Errorf("relayclient: the relayer's info on %x names a %d-byte file of %d-byte chunks", dataHash, info.FileSize, info.ChunkSize)
	}
	return &file{c: c, hash: dataHash, path: path, info: info}, nil
}

// Download writes the file with dataHash to w as the relayer streams it
// (GET /v1/files/{dataHash}), each chunk checked by the relayer against its
// leaf, and checks what it wrote against dataHash as it goes: a file of
// other bytes, or of another length, is an error once its last byte is
// written. A stream cut short is resumed where it was cut, with Range and
// If-Match naming the first answer's ETag, so that the rest is of the same
// content (relayer-design.md §6.3); a resume finding other content fails.
// Each request is made again while it may pass, and a stream resumed while
// resumes bring bytes, until none came for Options.Wait. The caller keeps
// nothing of a failed download (the CLI writes beside its target and renames
// on success).
func (c *Client) Download(ctx context.Context, dataHash []byte, w io.Writer) error {
	f, err := c.open(ctx, dataHash)
	if err != nil {
		return err
	}
	return f.ReadRange(ctx, 0, f.info.FileSize, w)
}

// file is a file the relayer serves, as its info describes it.
type file struct {
	c    *Client
	hash []byte
	path string
	info relaywire.FileInfo
}

func (f *file) Size() int64 { return f.info.FileSize }

// ReadRange writes bytes [offset, offset+length) of the file to w as the
// relayer streams them, a Range asked unless the range is the whole file,
// which is checked against the data hash as Download checks it; a part of
// it the relayer alone checks, chunk by chunk. A stream cut short resumes
// as Download's does, for the rest of the range. A range not within the
// file is transfer.ErrRangeNotSatisfiable, before anything is asked.
func (f *file) ReadRange(ctx context.Context, offset, length int64, w io.Writer) error {
	r := &resumes{opts: f.c.opts, get: f.c.relayed(f.path), byteAt: time.Now()}
	return f.c.read(ctx, f.hash, f.info.FileSize, f.info.ChunkSize, offset, length, w, r, "the relayer")
}

// streams are where a read's streams come from: next makes the next one's
// request; after one fails, having brought got bytes, failed answers the
// pause before the rest is asked for, or the error the read fails with.
type streams interface {
	next() getter
	failed(ctx context.Context, err error, s *stream, got int64) (time.Duration, error)
}

// getter makes a stream's request with header: a 2xx response, whose body
// the caller closes, or an *Error.
type getter func(ctx context.Context, header map[string]string) (*http.Response, error)

// relayed is the getter of the file at path on the relayer, each request
// made again while it may pass.
func (c *Client) relayed(path string) getter {
	return func(ctx context.Context, header map[string]string) (resp *http.Response, err error) {
		err = c.retrying(ctx, func() (err error) {
			resp, err = c.send(ctx, http.MethodGet, path, nil, header)
			return err
		})
		return resp, err
	}
}

// resumes are the relayer's streams: a cut one is resumed after a backoff
// while resumes bring bytes, until none came for Options.Wait (byteAt is
// when the last byte, or the first request, came); any other failure is
// final.
type resumes struct {
	opts   Options
	get    getter
	cuts   int
	byteAt time.Time
}

func (r *resumes) next() getter { return r.get }

func (r *resumes) failed(_ context.Context, err error, s *stream, got int64) (time.Duration, error) {
	if got > 0 {
		r.byteAt, r.cuts = time.Now(), 0
	}
	pause := r.opts.backoff(r.cuts)
	r.cuts++
	// Without an ETag a resume could not ask for the same content.
	if !s.cut || s.etag == "" || time.Since(r.byteAt)+pause > r.opts.Wait {
		return 0, err
	}
	return pause, nil
}

// read writes bytes [offset, offset+length) of the file with hash, of size
// bytes cut into chunkSize-byte chunks, to w, stream by stream as src gives
// them: each resumes, against the first answer's ETag, where the last
// stopped. A range not within the file is transfer.ErrRangeNotSatisfiable,
// before anything is asked. The whole file is checked against hash as it
// is written, a part of it by from, its sender, alone.
func (c *Client) read(ctx context.Context, hash []byte, size, chunkSize, offset, length int64, w io.Writer, src streams, from string) error {
	if offset < 0 || length < 0 || offset > size || length > size-offset {
		return fmt.Errorf("%w: %d bytes from byte %d of a %d-byte file", transfer.ErrRangeNotSatisfiable, length, offset, size)
	}
	whole := offset == 0 && length == size
	if length == 0 && !whole {
		return nil
	}
	var h *leafWriter
	if whole {
		h = &leafWriter{size: chunkSize}
		w = io.MultiWriter(w, h)
	}
	n, end := offset, offset+length
	var etag string
	for {
		s := stream{from: n, to: end, size: size, etag: etag}
		got, err := c.fetch(ctx, src.next(), &s, w)
		n += got
		etag = s.etag
		// Cut after its last byte, the range is whole: nothing is left to ask for.
		if err == nil || s.cut && n == end {
			break
		}
		pause, err := src.failed(ctx, err, &s, got)
		if err != nil {
			return fmt.Errorf("relayclient: download of %x, at byte %d of %d: %w", hash, n, size, err)
		}
		if err := waitFor(ctx, pause); err != nil {
			return err
		}
	}
	if !whole {
		return nil
	}
	if got := h.sum(n); n != size || !bytes.Equal(got[:], hash) {
		return fmt.Errorf("relayclient: %s sent %d bytes hashing to %x for the %d-byte file %x", from, n, got, size, hash)
	}
	return nil
}

// stream is one request of a download: its range [from, to) of a file of
// size bytes, against which ETag when it resumes; the answer's ETag; and
// whether the stream was cut, which a resume may mend.
type stream struct {
	from, to, size int64
	etag           string
	cut            bool
}

// errIdle ends a stream silent for Options.BodyIdle.
var errIdle = errors.New("silent for too long")

// fetch sends bytes [s.from, s.to) of the file get asks for to w, and
// answers how many it sent: the whole file unasked, or a Range, open-ended to the
// file's end. A resume asks for the rest of the content s.etag names. It
// fails for good on an answer for other bytes than asked, or declaring or
// running past the rest of the range, which it never reads beyond its byte
// after, and on a failure of w itself; a stream that ends before the range
// does, or is silent for Options.BodyIdle, sets s.cut.
func (c *Client) fetch(ctx context.Context, get getter, s *stream, w io.Writer) (int64, error) {
	whole := s.from == 0 && s.to == s.size
	var header map[string]string
	if !whole {
		header = map[string]string{"Range": fmt.Sprintf("bytes=%d-", s.from)}
		if s.to < s.size {
			header["Range"] += strconv.FormatInt(s.to-1, 10)
		}
		if s.etag != "" {
			header["If-Match"] = s.etag
		}
	}
	sctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	resp, err := get(sctx, header)
	var e *Error
	switch {
	case s.etag != "" && errors.As(err, &e) && e.Status == http.StatusPreconditionFailed:
		return 0, fmt.Errorf("resumed against other content than %s: %w", s.etag, err)
	case errors.As(err, &e) && e.Status == http.StatusNotFound:
		// Deleted since it was opened, as Open answers a file never found.
		return 0, fmt.Errorf("%w: %w", transfer.ErrNoSuchFile, err)
	case err != nil:
		return 0, err
	}
	defer resp.Body.Close()
	switch tag := resp.Header.Get("ETag"); {
	case whole && resp.StatusCode != http.StatusOK, !whole && resp.StatusCode != http.StatusPartialContent:
		return 0, fmt.Errorf("asked bytes %d to %d, answered %s", s.from, s.to, resp.Status)
	case s.etag == "":
		s.etag = tag
	case tag != s.etag:
		return 0, fmt.Errorf("resumed against other content: ETag %s, not %s", tag, s.etag)
	}
	want := s.to - s.from
	if resp.ContentLength >= 0 && resp.ContentLength != want {
		return 0, fmt.Errorf("the answer declares %d bytes, for the %d asked from byte %d", resp.ContentLength, want, s.from)
	}
	ow := &ownWriter{w: w}
	got, err := io.Copy(ow, &idleReader{r: io.LimitReader(resp.Body, want+1), idle: c.opts.BodyIdle, stop: stop})
	if ow.err != nil {
		// The writer's own failure, a full disk say, is no cut: asking the
		// relayer again could not mend it.
		return got, fmt.Errorf("write: %w", ow.err)
	}
	if got > want {
		return got, fmt.Errorf("the stream ran past bytes %d to %d of the file's %d", s.from, s.to, s.size)
	}
	if err == nil && got < want {
		err = io.ErrUnexpectedEOF
	}
	switch {
	case err == nil:
		return got, nil
	case ctx.Err() != nil:
		return got, ctx.Err()
	case errors.Is(context.Cause(sctx), errIdle):
		err = fmt.Errorf("silent for %s", c.opts.BodyIdle)
	}
	s.cut = true
	return got, fmt.Errorf("cut: %w", err)
}

// ownWriter is a download's writer, remembering a failure of its own, which
// io.Copy reports as it does a stream's.
type ownWriter struct {
	w   io.Writer
	err error
}

func (o *ownWriter) Write(p []byte) (int, error) {
	n, err := o.w.Write(p)
	if err != nil {
		o.err = err
	}
	return n, err
}

// idleReader is a stream whose every read gives up once it has waited idle
// for a byte: its request's context ends, with errIdle, and the read with
// it. Only the wait inside a read counts, not the writing between reads.
type idleReader struct {
	r     io.Reader
	idle  time.Duration
	stop  context.CancelCauseFunc
	timer *time.Timer
}

func (b *idleReader) Read(p []byte) (int, error) {
	if b.timer == nil {
		b.timer = time.AfterFunc(b.idle, func() { b.stop(errIdle) })
	} else {
		b.timer.Reset(b.idle)
	}
	n, err := b.r.Read(p)
	b.timer.Stop()
	return n, err
}

// leafWriter cuts what is written into chunks of size and keeps each one's
// leaf.
type leafWriter struct {
	size   int64
	buf    []byte
	leaves []datahash.Hash
}

func (l *leafWriter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		take := min(len(p), int(l.size)-len(l.buf))
		l.buf = append(l.buf, p[:take]...)
		p = p[take:]
		if int64(len(l.buf)) == l.size {
			l.leaves = append(l.leaves, datahash.Leaf(l.buf))
			l.buf = l.buf[:0]
		}
	}
	return n, nil
}

// sum is the data hash of the size bytes written.
func (l *leafWriter) sum(size int64) datahash.Hash {
	leaves := l.leaves
	if len(l.buf) > 0 {
		leaves = append(leaves, datahash.Leaf(l.buf))
	}
	return datahash.Of(l.size, size, datahash.Root(leaves))
}
