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
	"slices"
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
// other path is taken in its place.
var ErrHotUnavailable = errors.New("relayclient: no hot download")

// ErrNoDownloads marks a deployment that runs no hot storage, and so serves
// no downloads: the relayer answered a ticket 501 (the layout's
// Unimplemented). It is no ErrHotUnavailable: no later run reads the file.
var ErrNoDownloads = errors.New("relayclient: this deployment serves no downloads")

// ErrOwnerCannotPay marks a download that the file's owner, or the account
// its publish names to pay, cannot pay for now (private-reads-design.md
// §7.4): the relayer's 402 OWNER_CANNOT_PAY, answered to a reader outside
// the owner's account. The cause is that account's standing, not the
// reader's, and nothing the reader does mends it.
var ErrOwnerCannotPay = errors.New("relayclient: the file's owner, or the account paying for its downloads, cannot pay now")

// Hot is the client's hot downloads (hot-storage-design.md §11.1;
// private-reads-design.md §12.1): files read from hot nodes on tickets the
// relayer has the layout sign. Opening a file asks the relayer for a
// ticket, POST /v1/hot/{dataHash}, whose answer names the file's size; a
// read streams from the ticket's node, the whole file checked against its
// data hash. With a key each ask is signed as a HotDownload: the account's
// own files bill the account, and others' public files their owners or, when
// their readers pay, the account too. Without one each ask is anonymous,
// carrying no X-0G-* header: public files an account pays for alone.
// Hot is HotWith(Access{}).
func (c *Client) Hot() transfer.FileReader { return c.HotWith(Access{}) }

// Access is what a hot read carries beside the client's key, in each
// ticket ask's body (private-reads-design.md §12.1): Grant, a read grant's
// 152-character encoding (§6.1), which opens its signer's file; Owner, the
// account id to read the file from, as a public link names it (§4.3);
// FileID, one file of Owner by id, the one candidate, as an owner's own
// keys and its log readers read a labelled file (kv-replay design S6). Each
// may be empty.
type Access struct {
	Grant, Owner string
	FileID       uint64
}

// HotWith is Hot with a grant or an owner, sent on every ticket ask a read
// makes, the first and each renewal. Its reader is a transfer.PieceOpener:
// an object's pieces are asked for with the object's list beside them
// (§6.3).
func (c *Client) HotWith(a Access) transfer.FileReader { return hotReader{c: c, access: a} }

// hotReader opens files on tickets asked for with access.
type hotReader struct {
	c      *Client
	access Access
}

// hotAsk is one ticket ask: the file's data hash, the providers whose nodes
// failed it, the read's access, and the object's list for a piece, nil
// otherwise.
type hotAsk struct {
	hash   []byte
	avoid  []uint64
	access Access
	list   []byte
}

// Open asks for a ticket to the file with dataHash: transfer.ErrNoSuchFile
// when no such file is available, ErrNoDownloads when the deployment runs
// no hot storage, ErrHotUnavailable when the relayer refuses one.
func (h hotReader) Open(ctx context.Context, dataHash []byte) (transfer.File, error) {
	return h.open(ctx, hotAsk{hash: dataHash, access: h.access})
}

// OpenPiece is Open for a piece of the object whose stored list is list:
// each of the piece's ticket asks carries the list beside the access, so
// the object's grant or publish opens the piece (private-reads-design.md
// §6.3).
func (h hotReader) OpenPiece(ctx context.Context, list, dataHash []byte) (transfer.File, error) {
	return h.open(ctx, hotAsk{hash: dataHash, access: h.access, list: list})
}

// open asks for the first ticket of ask's file and answers the file.
func (h hotReader) open(ctx context.Context, ask hotAsk) (transfer.File, error) {
	t, err := h.c.ticket(ctx, ask)
	if err != nil {
		return nil, err
	}
	return &hotFile{c: h.c, hash: ask.hash, access: ask.access, list: ask.list, size: t.FileSize, chunkSize: t.ChunkSize, t: t}, nil
}

// ticket is POST /v1/hot/{dataHash}, signed as a HotDownload when the client
// has a key, anonymous otherwise: a ticket to read ask's file from the hot
// node of a provider not in its avoid, its body carrying the avoid, the
// grant, the owner, the file id and the list, asked again while it may pass.
// A 404 is transfer.ErrNoSuchFile: no such file, or none this key, grant,
// owner or file id reads. A 402 OWNER_CANNOT_PAY is ErrOwnerCannotPay. A 501
// is ErrNoDownloads: the deployment runs no hot storage. A refusal for the
// user's standing (any other 402: an account refusal, a verdict's stop among
// them) or for want of a hot node to try (503 NO_HOT_NODE) is
// ErrHotUnavailable. NO_HOT_NODE says retry; an ask avoiding no provider (a
// first ticket, or one renewed for the same node) answered so is asked
// again, backing off, at least its Retry-After, until Options.HotWait ends,
// as a restarted layout has no live hot node until one reports
// (private-reads-design.md §12.1); one avoiding a provider is final: the
// relayer has no node left to offer. Other refusals that may pass are asked
// again until Options.Wait ends. A grant refused READ_GRANT_INVALID names
// the deployment's grant_max_secs among the causes. No error built here
// shows the body, whose grant opens the file.
func (c *Client) ticket(ctx context.Context, ask hotAsk) (relaywire.HotTicket, error) {
	var statement func(signedAt uint64) relayauth.Statement
	if c.key != nil {
		if err := c.signing(ctx); err != nil {
			return relaywire.HotTicket{}, err
		}
		statement = func(signedAt uint64) relayauth.Statement {
			return relayauth.Statement{Kind: relayauth.HotDownload, DataHash: [32]byte(ask.hash), SignedAt: signedAt}
		}
	}
	b := relaywire.HotRequest{Grant: ask.access.Grant, ObjectList: ask.list, Owner: ask.access.Owner, FileID: relaywire.Decimal(ask.access.FileID)}
	for _, p := range ask.avoid {
		b.Avoid = append(b.Avoid, relaywire.Decimal(p))
	}
	body, err := json.Marshal(b)
	if err != nil {
		return relaywire.HotTicket{}, err
	}
	r := request{method: http.MethodPost, path: "v1/hot/" + hex.EncodeToString(ask.hash), body: body,
		header: map[string]string{"Content-Type": contentJSON}, statement: statement}
	deadline := time.Now().Add(c.opts.HotWait)
	var t relaywire.HotTicket
	var e *Error
	for tries := 0; ; tries++ {
		t, err = c.askTicket(ctx, r)
		if len(ask.avoid) > 0 || !errors.As(err, &e) || e.Reason != "NO_HOT_NODE" {
			break
		}
		pause := max(c.opts.backoff(tries), e.RetryAfter)
		if time.Now().Add(pause).After(deadline) {
			break
		}
		if err := waitFor(ctx, pause); err != nil {
			return relaywire.HotTicket{}, err
		}
	}
	switch {
	case errors.As(err, &e) && e.Status == http.StatusNotFound:
		return relaywire.HotTicket{}, fmt.Errorf("%w: not found, or not readable with this key or grant: %w", transfer.ErrNoSuchFile, err)
	case errors.As(err, &e) && e.Status == http.StatusPaymentRequired && e.Reason == "OWNER_CANNOT_PAY":
		return relaywire.HotTicket{}, fmt.Errorf("%w: %w", ErrOwnerCannotPay, err)
	case errors.As(err, &e) && e.Status == http.StatusNotImplemented:
		return relaywire.HotTicket{}, fmt.Errorf("%w: %w", ErrNoDownloads, err)
	case errors.As(err, &e) && (e.Status == http.StatusPaymentRequired || e.Reason == "NO_HOT_NODE"):
		return relaywire.HotTicket{}, fmt.Errorf("%w: %w", ErrHotUnavailable, err)
	case errors.As(err, &e) && e.Reason == "READ_GRANT_INVALID":
		return relaywire.HotTicket{}, fmt.Errorf("the grant is not this file's, is malformed, or lasts longer than the deployment's [read] grant_max_secs: %w", err)
	case err != nil:
		return relaywire.HotTicket{}, err
	}
	return t, checkTicket(t)
}

// askTicket makes the ticket ask r, riding out what may pass but
// NO_HOT_NODE, which is answered at once for ticket to judge.
func (c *Client) askTicket(ctx context.Context, r request) (relaywire.HotTicket, error) {
	var t relaywire.HotTicket
	var none error
	err := c.retrying(ctx, func() error {
		err := c.do(ctx, r, &t)
		var e *Error
		if errors.As(err, &e) && e.Reason == "NO_HOT_NODE" {
			none = err
			return nil
		}
		return err
	})
	if none != nil {
		return relaywire.HotTicket{}, none
	}
	return t, err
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
// first ticket named them; the access and list each ask carries; the
// ticket it is read on, and the bytes that ticket has brought on every
// download, those of reads that completed among them; the providers whose
// nodes failed it, each once, the failures counted toward
// Options.HotProviders, and whether each provider's last failure was down
// (no answer); and since when, and how often, the read has waited out a down
// node the relayer named again, or a node's 429 on the ticket. Reads of
// one file may run at once, but mu
// is held across a renewal's ask of the relayer, and a wait before it, so
// the others' downloads wait for it (and a stall cut resumes them).
type hotFile struct {
	c               *Client
	hash            []byte
	access          Access
	list            []byte
	size, chunkSize int64

	mu        sync.Mutex
	t         relaywire.HotTicket
	got       int64
	avoid     []uint64
	failures  int
	down      map[uint64]bool
	waitSince time.Time
	waits     int
	busySince time.Time
	busy      int
}

func (f *hotFile) Size() int64 { return f.size }

// ReadRange writes bytes [offset, offset+length) of the file to w as the
// ticket's node streams them: the whole file checked against the data hash,
// a part of it by the nodes alone, chunk by chunk (§11.3). A download cut
// short resumes where it was cut, against the first answer's ETag, on the
// same node or, when that one fails, on the next in rank.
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

// ticketBytes is the body of a GET on the ticket whose URL is at,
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
			b.f.waitSince, b.f.busySince = time.Time{}, time.Time{}
		}
		b.f.mu.Unlock()
	}
	return n, err
}

// failed decides what follows a failed request (§3.5), if the first answer
// named an ETag to resume against. A download the node cut, having brought
// bytes, resumes against the same URL at once. A node that cut one before
// a byte, answered nothing, refused the ticket (401) or answered what may
// pass later (a 503, say) is left: the read resumes on a new ticket for
// the next node in rank, which avoids every provider that failed it, until
// Options.HotProviders failures are counted. A node that answered a
// refusal is live, and counts each time the relayer names it again, so a
// read against a node that answers takes at most that many tickets. A ticket refused as expired once it brought
// bytes, or once the signing clock (the relayer's, as best known) has
// passed its expiry, is renewed for the same node, which is not counted
// as failing; so is one refused as spent (416 TICKET_EXHAUSTED) once it
// brought bytes, as downloads on one ticket share its cap (D21). The bytes
// counted are those of every download on the ticket, a read that completed
// among them (next counts them), so a re-read of the file renews too. A
// fresh ticket refused as spent, before it brought a byte, is the node's
// failure and left as above. A new ticket naming a provider the read
// asked to avoid means the layout ignored avoid, as for an outside reader
// (private-reads-design.md §8.1, §12.1): while that node is down, giving
// no answer, as it was when first left, its failures are not counted; the
// read backs off, at least the last Retry-After, from Options.Backoff
// doubling to Options.MaxBackoff, and asks again, until another provider
// is named or Options.HotWait passes since the first such wait
// (ErrHotUnavailable); bytes from the ticket's node end the wait. A
// node's 429, the reader at its download cap, is waited out for its
// Retry-After, or the backoff if longer, and the same ticket asked again
// until Options.HotWait passes since the first 429 in a row; then it
// counts as that node's failure. The read fails on any other refusal (a 404,
// say); on a node's answer other than the one asked for (a status other
// than 200 or 206, another length, another ETag on a resume, or a body
// past its range); on the writer's own error; on a download cut with no
// ETag to resume against; once Options.HotProviders failures are counted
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
	if refused && e.Status == http.StatusTooManyRequests {
		// The node holds the reader at its download cap (§9.1): the same
		// ticket is asked again after the answer's Retry-After until the
		// hot wait ends, and then counts as the node's failure.
		if f.busySince.IsZero() {
			f.busySince, f.busy = time.Now(), 0
		}
		pause := max(f.c.opts.backoff(f.busy), e.RetryAfter)
		if time.Since(f.busySince)+pause <= f.c.opts.HotWait {
			f.busy++
			return pause, nil
		}
	}
	f.busySince = time.Time{}
	expired := refused && e.Reason == "TICKET_EXPIRED" && (f.got > 0 || f.c.signedAt() >= uint64(f.t.ExpiresAt))
	spent := refused && e.Reason == "TICKET_EXHAUSTED" && f.got > 0
	if !expired && !spent {
		p := uint64(f.t.ProviderID)
		down := s.cut || e.Status == 0 // cut before a byte: one that brought bytes resumed above
		if down && f.down[p] && slices.Contains(f.avoid, p) {
			// The relayer named a node again that the read asked to avoid,
			// as the layout does for an outside reader until the node's
			// live_secs pass; while it answers nothing it is not counted.
			if f.waitSince.IsZero() {
				f.waitSince, f.waits = time.Now(), 0
			}
			pause := f.c.opts.backoff(f.waits)
			if e != nil {
				pause = max(pause, e.RetryAfter)
			}
			if time.Since(f.waitSince)+pause > f.c.opts.HotWait {
				return 0, fmt.Errorf("%w: hot node %d named again past the %s hot wait, the last failing: %w", ErrHotUnavailable, p, f.c.opts.HotWait, err)
			}
			f.waits++
			if err := waitFor(ctx, pause); err != nil {
				return 0, err
			}
		} else {
			f.waitSince = time.Time{}
			if f.down == nil {
				f.down = map[uint64]bool{}
			}
			f.down[p] = down
			if !slices.Contains(f.avoid, p) {
				f.avoid = append(f.avoid, p)
			}
			if f.failures++; f.failures >= f.c.opts.HotProviders {
				return 0, fmt.Errorf("%w: hot node failures: %d, the last: %w", ErrHotUnavailable, f.failures, err)
			}
		}
	}
	t, err := f.c.ticket(ctx, hotAsk{hash: f.hash, avoid: f.avoid, access: f.access, list: f.list})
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
