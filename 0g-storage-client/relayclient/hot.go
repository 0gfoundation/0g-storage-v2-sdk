package relayclient

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/hostport"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/layout"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relaywire"
)

// ErrHotUnavailable marks a hot download that cannot be made: the relayer
// refused its ticket, or Options.HotProviders hot nodes failed it. No
// other path is taken in its place, since the user chose to pay for speed;
// the relayer's free download (Open, Download) still serves the file,
// slower.
var ErrHotUnavailable = errors.New("relayclient: no hot download (the relayer's free download still serves the file, slower)")

// Hot is the user's hot downloads (hot-storage-design.md §11.1): files read
// from hot nodes on tickets the relayer signs for the user key, each byte
// served billed to the key's account. Opening a file asks the
// relayer for a ticket, POST /v1/hot/{dataHash} signed as a HotDownload,
// whose answer names the file's size; a read streams from the ticket's
// node as a relayed read streams from the relayer, the whole file checked
// against its data hash.
func (c *Client) Hot() transfer.FileReader { return hotReader{c} }

// hotReader opens files on tickets.
type hotReader struct{ c *Client }

// Open asks for a ticket to the file with dataHash: transfer.ErrNoSuchFile
// when no such file is available, ErrHotUnavailable when the relayer
// refuses one.
func (h hotReader) Open(ctx context.Context, dataHash []byte) (transfer.File, error) {
	t, err := h.c.ticket(ctx, dataHash, nil)
	if err != nil {
		return nil, err
	}
	return &hotFile{c: h.c, hash: dataHash, size: t.FileSize, chunkSize: t.ChunkSize, t: t}, nil
}

// ticket is POST /v1/hot/{dataHash}, signed as a HotDownload: a ticket to
// read the file with dataHash from the hot node of a provider not in
// avoid, asked again while it may pass. A refusal for the user's standing
// (402: an account refusal, a verdict's stop among them) or for want of a
// hot node to try (503 NO_HOT_NODE) is ErrHotUnavailable; NO_HOT_NODE
// says retry, yet is final here (§11.1): the relayer has no node left to
// offer, and the user is told at once rather than after Options.Wait.
func (c *Client) ticket(ctx context.Context, dataHash []byte, avoid []uint64) (relaywire.HotTicket, error) {
	if err := c.signing(ctx); err != nil {
		return relaywire.HotTicket{}, err
	}
	var b relaywire.HotRequest
	for _, p := range avoid {
		b.Avoid = append(b.Avoid, relaywire.Decimal(p))
	}
	body, err := json.Marshal(b)
	if err != nil {
		return relaywire.HotTicket{}, err
	}
	r := request{method: http.MethodPost, path: "v1/hot/" + hex.EncodeToString(dataHash), body: body,
		header: map[string]string{"Content-Type": contentJSON},
		statement: func(signedAt uint64) relayauth.Statement {
			return relayauth.Statement{Kind: relayauth.HotDownload, DataHash: [32]byte(dataHash), SignedAt: signedAt}
		}}
	var t relaywire.HotTicket
	var e *Error
	var none error
	err = c.retrying(ctx, func() error {
		err := c.do(ctx, r, &t)
		if errors.As(err, &e) && e.Reason == "NO_HOT_NODE" {
			none = err
			return nil
		}
		return err
	})
	if none != nil {
		err = none
	}
	switch {
	case errors.As(err, &e) && e.Status == http.StatusNotFound:
		return relaywire.HotTicket{}, fmt.Errorf("%w: %w", transfer.ErrNoSuchFile, err)
	case errors.As(err, &e) && (e.Status == http.StatusPaymentRequired || e.Reason == "NO_HOT_NODE"):
		return relaywire.HotTicket{}, fmt.Errorf("%w: %w", ErrHotUnavailable, err)
	case err != nil:
		return relaywire.HotTicket{}, err
	}
	return t, checkTicket(t)
}

// checkTicket refuses a ticket the client cannot read by: one naming a
// chunk size the protocol never uses, which would size a buffer, or a
// negative size; one capped below its file's bytes, which no read of the
// whole file could finish; or a URL that is not https://, or http:// for a
// loopback host, since whoever sees the ticket in it can bill the user. The
// error never names the URL, which carries the ticket.
func checkTicket(t relaywire.HotTicket) error {
	u, err := url.Parse(t.URL)
	switch {
	case t.ChunkSize <= 0 || t.ChunkSize > layout.MaxChunkSize || t.FileSize < 0:
		return fmt.Errorf("%w: a ticket for a %d-byte file of %d-byte chunks", ErrMalformedAnswer, t.FileSize, t.ChunkSize)
	case t.MaxBytes < t.FileSize:
		return fmt.Errorf("%w: a ticket capped at %d bytes for a %d-byte file", ErrMalformedAnswer, t.MaxBytes, t.FileSize)
	case err != nil || u.Host == "" || !(u.Scheme == "https" || u.Scheme == "http" && hostport.Loopback(u.Hostname())):
		return fmt.Errorf("%w: a ticket's URL is not https://, nor http:// for a loopback host", ErrMalformedAnswer)
	}
	return nil
}

// hotFile is a file read from hot nodes: its size and chunk size, as its
// first ticket named them; the ticket it is read on, and the bytes that
// ticket has brought on every stream, those of reads that completed among
// them; and the providers whose nodes failed it. Reads of one file may run
// at once, but mu is held across a renewal's ask of the relayer, so the
// others' streams wait for it (and a stall cut resumes them).
type hotFile struct {
	c               *Client
	hash            []byte
	size, chunkSize int64

	mu    sync.Mutex
	t     relaywire.HotTicket
	got   int64
	avoid []uint64
}

func (f *hotFile) Size() int64 { return f.size }

// ReadRange writes bytes [offset, offset+length) of the file to w as the
// ticket's node streams them, as the relayer's file's ReadRange does from
// the relayer: the whole file checked against the data hash, a part of it
// by the nodes alone, chunk by chunk (§11.3). A stream cut short resumes
// where it was cut, against the first answer's ETag, on the same node or,
// when that one fails, on the next in rank.
func (f *hotFile) ReadRange(ctx context.Context, offset, length int64, w io.Writer) error {
	return f.c.read(ctx, f.hash, f.size, f.chunkSize, offset, length, w, f, "the hot nodes")
}

// next is a GET of the ticket's URL, made once, through the client that
// waits Options.HotHeaderTimeout for its headers; the bytes its body brings
// count as the ticket's.
func (f *hotFile) next() getter {
	f.mu.Lock()
	at := f.t.URL
	f.mu.Unlock()
	peer := "hot node"
	if u, err := url.Parse(at); err == nil {
		peer += " " + u.Host
	}
	return func(ctx context.Context, header map[string]string) (*http.Response, error) {
		resp, err := sendVia(ctx, f.c.hot, f.c.base, peer, http.MethodGet, at, nil, header)
		if err == nil {
			resp.Body = &ticketBytes{ReadCloser: resp.Body, f: f, at: at}
		}
		return resp, err
	}
}

// ticketBytes is the body of a stream on the ticket whose URL is at,
// adding the bytes read to its file's count while that ticket is the one
// the file is read on.
type ticketBytes struct {
	io.ReadCloser
	f  *hotFile
	at string
}

func (b *ticketBytes) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.f.mu.Lock()
		if b.f.t.URL == b.at {
			b.f.got += int64(n)
		}
		b.f.mu.Unlock()
	}
	return n, err
}

// failed decides what follows a failed stream (§3.5), if the first answer
// named an ETag to resume against. A stream the node cut, having brought
// bytes, resumes against the same URL at once. A node that cut one before
// a byte, answered nothing, refused the ticket (401) or answered what may
// pass later (a 503, say) is left: the read resumes on a new ticket for
// the next node in rank, which avoids every provider that failed it, until
// Options.HotProviders have. A ticket refused as expired once it brought
// bytes, or once the signing clock (the relayer's, as best known) has
// passed its expiry, is renewed for the same node, which is not counted
// as failing; so is one refused as spent (416 TICKET_EXHAUSTED) once it
// brought bytes, as streams of one ticket share its cap (D21). The bytes
// counted are those of every stream on the ticket, a read that completed
// among them (next counts them), so a re-read of the file renews too. A
// fresh ticket refused as spent, before it brought a byte, is the node's
// failure and left as above. The read fails on any other refusal (a 404,
// say); on a node's answer other than the one asked for (a status other
// than 200 or 206, another length, another ETag on a resume, or a body
// past its range); on the writer's own error; on a stream cut with no
// ETag to resume against; once Options.HotProviders have failed it
// (ErrHotUnavailable); when the relayer refuses the new ticket; and when
// the new ticket names another file or chunk size (ErrMalformedAnswer).
func (f *hotFile) failed(ctx context.Context, err error, s *stream, got int64) (time.Duration, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var e *Error
	refused := errors.As(err, &e) && (e.Transient() || e.Status == http.StatusUnauthorized || e.Reason == "TICKET_EXHAUSTED")
	switch {
	case s.cut && s.etag == "", !s.cut && !refused:
		return 0, err
	case s.cut && got > 0:
		return 0, nil
	}
	expired := refused && e.Reason == "TICKET_EXPIRED" && (f.got > 0 || f.c.signedAt() >= uint64(f.t.ExpiresAt))
	spent := refused && e.Reason == "TICKET_EXHAUSTED" && f.got > 0
	if !expired && !spent {
		f.avoid = append(f.avoid, uint64(f.t.ProviderID))
		if len(f.avoid) >= f.c.opts.HotProviders {
			return 0, fmt.Errorf("%w: hot nodes tried: %d, the last failing: %w", ErrHotUnavailable, len(f.avoid), err)
		}
	}
	t, err := f.c.ticket(ctx, f.hash, f.avoid)
	if err != nil {
		return 0, err
	}
	if t.FileSize != f.size || t.ChunkSize != f.chunkSize {
		return 0, fmt.Errorf("%w: a new ticket names a %d-byte file of %d-byte chunks, the first a %d-byte file of %d-byte chunks",
			ErrMalformedAnswer, t.FileSize, t.ChunkSize, f.size, f.chunkSize)
	}
	f.t, f.got = t, 0
	return 0, nil
}
