package relayclient

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/internal/relayfake"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/layout"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relaywire"
)

// hotFake is a fake relayer handing tickets for hot nodes of providers,
// and the data hash of data stored on it.
func hotFake(t *testing.T, data []byte, providers ...uint64) (*relayfake.Relayer, []byte) {
	t.Helper()
	f := relayfake.New(t)
	for _, p := range providers {
		f.AddHotNode(t, p)
	}
	return f, uploaded(t, f, data)
}

// hotAsked are the providers each hot GET went to.
func hotAsked(f *relayfake.Relayer) []uint64 {
	var ps []uint64
	for _, a := range f.Asked() {
		ps = append(ps, a.Provider)
	}
	return ps
}

// A hot file is opened on a ticket signed as the user's HotDownload, which
// names its size, and read from the ticket's node: the whole file checked
// against its data hash, a node sending other bytes an error.
func TestHotDownloadWholeAndChecked(t *testing.T) {
	data := []byte("the quick brown fox jumps over")
	f, h := hotFake(t, data, 7)
	c := client(t, f.URL())
	file, err := c.Hot().Open(context.Background(), h)
	if err != nil || file.Size() != int64(len(data)) {
		t.Fatalf("Open = %v; want the %d-byte file", err, len(data))
	}
	user := crypto.PubkeyToAddress(testKey(t).PublicKey)
	if got := f.TicketAsks(); len(got) != 1 || got[0].User != user || got[0].Avoid != nil {
		t.Fatalf("ticket requests %+v; want one signed by %s, avoiding none", got, user.Hex())
	}
	var out bytes.Buffer
	if err := file.ReadRange(context.Background(), 0, file.Size(), &out); err != nil || !bytes.Equal(out.Bytes(), data) {
		t.Fatalf("ReadRange of the whole file = %q, %v", out.Bytes(), err)
	}
	if got := f.Asked(); len(got) != 1 || got[0] != (relayfake.Asked{Provider: 7}) {
		t.Fatalf("asked %+v; want the whole file of node 7", got)
	}
	f.Corrupt = true
	if err := file.ReadRange(context.Background(), 0, file.Size(), &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "hashing to") {
		t.Fatalf("ReadRange of other bytes = %v, want a hash mismatch", err)
	}
	if got := f.Calls(); slices.Contains(got, "download") || slices.Contains(got, "file info") {
		t.Fatalf("calls %v; want nothing read through the relayer itself", got)
	}
}

// Hot is a transfer.FileReader that reads hot: Open asks for a ticket signed
// by the client's key and reads the ticket's node, never the relayer itself.
func TestHotOpenIsAKeyedHotRead(t *testing.T) {
	data := []byte("the quick brown fox jumps over")
	f, h := hotFake(t, data, 7)
	var files transfer.FileReader = client(t, f.URL()).Hot()
	file, err := files.Open(context.Background(), h)
	if err != nil || file.Size() != int64(len(data)) {
		t.Fatalf("Open = %v; want the %d-byte file", err, len(data))
	}
	var out bytes.Buffer
	if err := file.ReadRange(context.Background(), 0, file.Size(), &out); err != nil || !bytes.Equal(out.Bytes(), data) {
		t.Fatalf("ReadRange = %q, %v", out.Bytes(), err)
	}
	user := crypto.PubkeyToAddress(testKey(t).PublicKey)
	if asks := f.TicketAsks(); len(asks) != 1 || asks[0].User != user {
		t.Fatalf("ticket asks %+v; want one signed by %s", asks, user.Hex())
	}
	if got := f.Calls(); slices.Contains(got, "download") || slices.Contains(got, "file info") {
		t.Fatalf("calls %v; want nothing read through the relayer itself", got)
	}
}

// A ticket the client cannot read by is the relayer's malformed answer: a
// chunk size the protocol never uses, a negative size, or a URL that would
// carry the ticket in the clear, or nowhere. The error never shows the
// ticket.
func TestHotTicketMalformed(t *testing.T) {
	f, h := hotFake(t, []byte("the quick brown fox"), 7)
	for name, change := range map[string]func(a *relaywire.HotTicket){
		"no chunk size":     func(a *relaywire.HotTicket) { a.ChunkSize = 0 },
		"too large a chunk": func(a *relaywire.HotTicket) { a.ChunkSize = layout.MaxChunkSize + 1 },
		"a negative size":   func(a *relaywire.HotTicket) { a.FileSize = -1 },
		"cleartext":         func(a *relaywire.HotTicket) { a.URL = "http://hot.example/v1/files/x?ticket=" + a.Ticket },
		"relative":          func(a *relaywire.HotTicket) { a.URL = "/v1/files/x?ticket=" + a.Ticket },
		"not a URL":         func(a *relaywire.HotTicket) { a.URL = "%zz?ticket=" + a.Ticket },
	} {
		f.OnTicketed = change
		_, err := client(t, f.URL()).Hot().Open(context.Background(), h)
		if !errors.Is(err, ErrMalformedAnswer) || strings.Contains(err.Error(), "ticket-") {
			t.Errorf("%s: Open = %v; want a malformed answer, the ticket unshown", name, err)
		}
	}
}

// A download the node cuts midway is resumed against the same ticket URL,
// from the byte it reached, if it is still the content the first answer's
// ETag names; a range resumes for the rest of the range alone.
func TestHotDownloadResumesOnTheSameNode(t *testing.T) {
	data := []byte("the quick brown fox jumps over")
	f, h := hotFake(t, data, 7, 8)
	file, err := client(t, f.URL()).Hot().Open(context.Background(), h)
	if err != nil {
		t.Fatal(err)
	}
	gets := 0
	f.OnHotGet = func(*relayfake.Upload, uint64) *relayfake.DownloadPlan {
		if gets++; gets%2 == 1 {
			return &relayfake.DownloadPlan{CutAt: 10}
		}
		return nil
	}
	var out bytes.Buffer
	if err := file.ReadRange(context.Background(), 0, file.Size(), &out); err != nil || !bytes.Equal(out.Bytes(), data) {
		t.Fatalf("ReadRange cut at byte 10 = %q, %v; want the file whole", out.Bytes(), err)
	}
	out.Reset()
	if err := file.ReadRange(context.Background(), 4, 15, &out); err != nil || out.String() != "quick brown fox" {
		t.Fatalf("ReadRange(4, 15) cut at byte 10 = %q, %v; want the range whole", out.String(), err)
	}
	etag := `"` + hex.EncodeToString(h) + `"`
	want := []relayfake.Asked{{Provider: 7}, {Provider: 7, Range: "bytes=10-", IfMatch: etag},
		{Provider: 7, Range: "bytes=4-18"}, {Provider: 7, Range: "bytes=10-18", IfMatch: etag}}
	if got := f.Asked(); !slices.Equal(got, want) {
		t.Fatalf("asked %+v; want %+v: each cut resumed on node 7", got, want)
	}
	if got := len(f.TicketAsks()); got != 1 {
		t.Fatalf("%d ticket requests; want the one, the node kept", got)
	}
}

// avoids are the providers each ticket request avoided.
func avoids(f *relayfake.Relayer) [][]uint64 {
	var as [][]uint64
	for _, a := range f.TicketAsks() {
		as = append(as, a.Avoid)
	}
	return as
}

// A node that fails a read is left for the next in rank, on a new ticket
// avoiding it, and the read resumes there from the byte it reached against
// the first answer's ETag: a node that dies mid-download (cut, then no answer
// to the resume), one at capacity (503), one at the downloader's cap (429,
// once the hot wait ends), one refusing the ticket (401), one answering the
// headers and then nothing.
func TestHotDownloadReticketsWhenANodeFails(t *testing.T) {
	data := []byte("the quick brown fox jumps over")
	refuse := func(status int, reason string) *relayfake.DownloadPlan {
		return &relayfake.DownloadPlan{Refuse: &relayfake.Refusal{Status: status, Code: "Unavailable", Reason: reason}}
	}
	for name, first := range map[string][]*relayfake.DownloadPlan{
		"dies mid-download":                {{CutAt: 10}, {HangUp: true}},
		"at capacity":                      {refuse(503, "AT_CAPACITY")},
		"at the downloader's download cap": {{Refuse: &relayfake.Refusal{Status: 429, Code: "ResourceExhausted", Reason: "RATE_LIMITED", Retry: true}}},
		"refuses the ticket":               {refuse(401, "TICKET_INVALID")},
		"stalls before a byte":             {{Stall: true}},
	} {
		f, h := hotFake(t, data, 7, 8)
		gets := 0
		f.OnHotGet = func(_ *relayfake.Upload, p uint64) *relayfake.DownloadPlan {
			if p != 7 {
				return nil
			}
			gets++
			return first[min(gets, len(first))-1]
		}
		c := client(t, f.URL(), func(o *Options) { o.BodyIdle = 100 * time.Millisecond })
		file, err := c.Hot().Open(context.Background(), h)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := file.ReadRange(context.Background(), 0, file.Size(), &out); err != nil || !bytes.Equal(out.Bytes(), data) {
			t.Errorf("%s: ReadRange = %q, %v; want the file whole", name, out.Bytes(), err)
			continue
		}
		if got := avoids(f); !slices.EqualFunc(got, [][]uint64{nil, {7}}, slices.Equal) {
			t.Errorf("%s: tickets avoided %v; want none, then provider 7", name, got)
		}
		if strings.HasSuffix(name, "download cap") && gets < 2 {
			t.Errorf("%s: node 7 asked %d times; want its 429 waited out on the one ticket until the hot wait ended", name, gets)
		}
		asked := f.Asked()
		last := asked[len(asked)-1]
		wantFrom := ""
		if strings.HasPrefix(name, "dies") {
			wantFrom = "bytes=10-"
		}
		if last.Provider != 8 || last.Range != wantFrom || (wantFrom != "") != (last.IfMatch != "") {
			t.Errorf("%s: asked %+v; want node 8 last, from where node 7 left off", name, asked)
		}
	}
}

// A ticket that expires after it brought bytes, or once the client's own
// clock has passed its expiry, is renewed for the same node, which is not
// counted as failing; one refused as expired before a byte came, and
// before its expiry, is the node's failure, as any refused ticket is.
func TestHotDownloadReticketsAnExpiredTicket(t *testing.T) {
	data := []byte("the quick brown fox jumps over")
	expired := &relayfake.DownloadPlan{Refuse: &relayfake.Refusal{Status: 401, Code: "PermissionDenied", Reason: "TICKET_EXPIRED"}}
	f, h := hotFake(t, data, 7, 8)
	plans := []*relayfake.DownloadPlan{{CutAt: 10}, expired, nil}
	f.OnHotGet = func(*relayfake.Upload, uint64) *relayfake.DownloadPlan {
		p := plans[0]
		plans = plans[1:]
		return p
	}
	file, err := client(t, f.URL()).Hot().Open(context.Background(), h)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := file.ReadRange(context.Background(), 0, file.Size(), &out); err != nil || !bytes.Equal(out.Bytes(), data) {
		t.Fatalf("ReadRange = %q, %v; want the file whole", out.Bytes(), err)
	}
	if got := avoids(f); !slices.EqualFunc(got, [][]uint64{nil, nil}, slices.Equal) || !slices.Equal(hotAsked(f), []uint64{7, 7, 7}) {
		t.Fatalf("tickets avoided %v, asked of %v; want a new ticket for node 7, avoiding none", got, hotAsked(f))
	}

	f, h = hotFake(t, data, 7, 8)
	f.OnHotGet = func(_ *relayfake.Upload, p uint64) *relayfake.DownloadPlan {
		if p == 7 {
			return expired
		}
		return nil
	}
	if file, err = client(t, f.URL()).Hot().Open(context.Background(), h); err != nil {
		t.Fatal(err)
	}
	if err := file.ReadRange(context.Background(), 0, file.Size(), &bytes.Buffer{}); err != nil || !slices.Equal(hotAsked(f), []uint64{7, 8}) {
		t.Fatalf("ReadRange = %v, asked of %v; want node 8 after node 7 refused its fresh ticket", err, hotAsked(f))
	}

	// A file read two hours after it was opened: its ticket expired by the
	// client's clock too, so the wait was the caller's, not the node's.
	f, h = hotFake(t, data, 7, 8)
	var later time.Duration
	c := client(t, f.URL(), func(o *Options) { o.Now = func() time.Time { return time.Now().Add(later) } })
	if file, err = c.Hot().Open(context.Background(), h); err != nil {
		t.Fatal(err)
	}
	plans = []*relayfake.DownloadPlan{expired, nil}
	f.OnHotGet = func(*relayfake.Upload, uint64) *relayfake.DownloadPlan {
		p := plans[0]
		plans = plans[1:]
		return p
	}
	later = 2 * time.Hour
	if err := file.ReadRange(context.Background(), 0, file.Size(), &bytes.Buffer{}); err != nil || !slices.Equal(hotAsked(f), []uint64{7, 7}) {
		t.Fatalf("ReadRange two hours on = %v, asked of %v; want a new ticket for node 7", err, hotAsked(f))
	}
	if got := avoids(f); !slices.EqualFunc(got, [][]uint64{nil, nil}, slices.Equal) {
		t.Fatalf("tickets avoided %v; want none", got)
	}
}

// A ticket refused as spent once it brought bytes is renewed for the same
// node, not counted as the node failing; a fresh ticket refused so before a
// byte is the node's failure, and the read moves on; a ticket capped below
// its file is malformed.
func TestHotDownloadReticketsASpentTicket(t *testing.T) {
	data := []byte("the quick brown fox jumps over")
	spent := &relayfake.DownloadPlan{Refuse: &relayfake.Refusal{Status: 416, Code: "ResourceExhausted", Reason: "TICKET_EXHAUSTED"}}
	f, h := hotFake(t, data, 7, 8)
	plans := []*relayfake.DownloadPlan{{CutAt: 10}, spent, nil}
	f.OnHotGet = func(*relayfake.Upload, uint64) *relayfake.DownloadPlan {
		p := plans[0]
		plans = plans[1:]
		return p
	}
	file, err := client(t, f.URL()).Hot().Open(context.Background(), h)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := file.ReadRange(context.Background(), 0, file.Size(), &out); err != nil || !bytes.Equal(out.Bytes(), data) {
		t.Fatalf("ReadRange = %q, %v; want the file whole", out.Bytes(), err)
	}
	if got := avoids(f); !slices.EqualFunc(got, [][]uint64{nil, nil}, slices.Equal) || !slices.Equal(hotAsked(f), []uint64{7, 7, 7}) {
		t.Fatalf("tickets avoided %v, asked of %v; want a new ticket for node 7, avoiding none", got, hotAsked(f))
	}

	// The bytes of a read that completed count as the ticket's too: a
	// re-read refused as spent before a byte renews it for the same node.
	f, h = hotFake(t, data, 7, 8)
	plans = []*relayfake.DownloadPlan{nil, spent, nil}
	f.OnHotGet = func(*relayfake.Upload, uint64) *relayfake.DownloadPlan {
		p := plans[0]
		plans = plans[1:]
		return p
	}
	if file, err = client(t, f.URL()).Hot().Open(context.Background(), h); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		out.Reset()
		if err := file.ReadRange(context.Background(), 0, file.Size(), &out); err != nil || !bytes.Equal(out.Bytes(), data) {
			t.Fatalf("ReadRange = %q, %v; want the file whole", out.Bytes(), err)
		}
	}
	if got := avoids(f); !slices.EqualFunc(got, [][]uint64{nil, nil}, slices.Equal) || !slices.Equal(hotAsked(f), []uint64{7, 7, 7}) {
		t.Fatalf("tickets avoided %v, asked of %v; want a re-read's new ticket for node 7, avoiding none", got, hotAsked(f))
	}

	f, h = hotFake(t, data, 7, 8)
	f.OnHotGet = func(_ *relayfake.Upload, p uint64) *relayfake.DownloadPlan {
		if p == 7 {
			return spent
		}
		return nil
	}
	if file, err = client(t, f.URL()).Hot().Open(context.Background(), h); err != nil {
		t.Fatal(err)
	}
	if err := file.ReadRange(context.Background(), 0, file.Size(), &bytes.Buffer{}); err != nil || !slices.Equal(hotAsked(f), []uint64{7, 8}) {
		t.Fatalf("ReadRange = %v, asked of %v; want node 8 after node 7 refused a fresh ticket as spent", err, hotAsked(f))
	}

	f, h = hotFake(t, data, 7, 8)
	f.OnTicketed = func(a *relaywire.HotTicket) { a.MaxBytes = a.FileSize - 1 }
	if _, err := client(t, f.URL()).Hot().Open(context.Background(), h); !errors.Is(err, ErrMalformedAnswer) {
		t.Fatalf("Open with a ticket capped below its file = %v, want ErrMalformedAnswer", err)
	}
	// A cap of the file's bytes (ticket_reads 1) reads it whole; a 0-byte
	// file's ticket is capped at 0.
	f, h = hotFake(t, data, 7, 8)
	f.OnTicketed = func(a *relaywire.HotTicket) { a.MaxBytes = a.FileSize }
	if file, err = client(t, f.URL()).Hot().Open(context.Background(), h); err != nil {
		t.Fatalf("Open with a ticket capped at its file = %v", err)
	}
	out.Reset()
	if err := file.ReadRange(context.Background(), 0, file.Size(), &out); err != nil || !bytes.Equal(out.Bytes(), data) {
		t.Fatalf("ReadRange on a ticket capped at its file = %q, %v; want the file whole", out.Bytes(), err)
	}
	if err := checkTicket(relaywire.HotTicket{URL: "https://hot.example/v1/files/x?ticket=y", ChunkSize: 256}); err != nil {
		t.Fatalf("a 0-byte file's ticket capped at 0 = %v, want accepted", err)
	}
}

// A read tries at most Options.HotProviders nodes, then fails as no hot
// download, naming the last node's failure; the next node is never asked.
func TestHotDownloadGivesUpAfterHotProviders(t *testing.T) {
	data := []byte("the quick brown fox jumps over")
	// HotProviders 0 is the default, 3.
	for n, tries := range map[int][]uint64{0: {7, 8, 9}, 2: {7, 8}} {
		f, h := hotFake(t, data, 7, 8, 9, 10)
		f.OnHotGet = func(*relayfake.Upload, uint64) *relayfake.DownloadPlan {
			return &relayfake.DownloadPlan{Refuse: &relayfake.Refusal{Status: 503, Code: "Unavailable", Reason: "AT_CAPACITY"}}
		}
		file, err := client(t, f.URL(), func(o *Options) { o.HotProviders = n }).Hot().Open(context.Background(), h)
		if err != nil {
			t.Fatal(err)
		}
		err = file.ReadRange(context.Background(), 0, file.Size(), &bytes.Buffer{})
		if !errors.Is(err, ErrHotUnavailable) || !strings.Contains(err.Error(), "AT_CAPACITY") || !slices.Equal(hotAsked(f), tries) {
			t.Errorf("HotProviders %d: ReadRange = %v after asking %v; want no hot download after %v", n, err, hotAsked(f), tries)
		}
		if got := len(f.TicketAsks()); got != len(tries) {
			t.Errorf("HotProviders %d: %d tickets asked for; want %d", n, got, len(tries))
		}
	}
}

// A node that never answers its headers is left for the next in rank once
// Options.HotHeaderTimeout passes, not the relayer's Timeout, which a
// relayed part needs long.
func TestHotHeaderTimeout(t *testing.T) {
	data := []byte("the quick brown fox jumps over")
	f, h := hotFake(t, data, 7, 8)
	f.OnHotGet = func(_ *relayfake.Upload, p uint64) *relayfake.DownloadPlan {
		return &relayfake.DownloadPlan{Mute: p == 7}
	}
	c := client(t, f.URL(), func(o *Options) { o.Timeout, o.HotHeaderTimeout = time.Hour, 200*time.Millisecond })
	file, err := c.Hot().Open(context.Background(), h)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	start := time.Now()
	var out bytes.Buffer
	err = file.ReadRange(ctx, 0, file.Size(), &out)
	if took := time.Since(start); err != nil || !bytes.Equal(out.Bytes(), data) || took > 3*time.Second || !slices.Equal(hotAsked(f), []uint64{7, 8}) {
		t.Fatalf("ReadRange = %q, %v after %v, asking %v; want the file from node 8 once node 7 was silent 200 ms", out.Bytes(), err, took, hotAsked(f))
	}
}

// A deployment without hot storage serves no downloads: the relayer's 501
// (the layout's Unimplemented) is ErrNoDownloads, asked once and saying so,
// and is no ErrHotUnavailable, which says a download may be made later.
func TestHotDownloadOfADeploymentWithoutHotStorage(t *testing.T) {
	f, h := hotFake(t, []byte("the quick brown fox"), 7)
	f.OnTicket = func(*relayfake.Upload, relayfake.TicketAsk) *relayfake.Refusal {
		return &relayfake.Refusal{Status: 501, Code: "Unimplemented"}
	}
	_, err := client(t, f.URL()).Hot().Open(context.Background(), h)
	if !errors.Is(err, ErrNoDownloads) || errors.Is(err, ErrHotUnavailable) || !strings.Contains(err.Error(), "this deployment serves no downloads") || len(f.TicketAsks()) != 1 {
		t.Fatalf("Open = %v after %d asks; want ErrNoDownloads alone, asked once", err, len(f.TicketAsks()))
	}
}

// A ticket the relayer refuses is no hot download, naming why: an account
// refusal for a verdict's stop (402), no hot node to try (503
// NO_HOT_NODE), at Open or when a read needs a new ticket; nothing is read
// in its place. A file the relayer does not serve is transfer.ErrNoSuchFile,
// saying the key may not read it, and a client without a key asks
// anonymously.
func TestHotDownloadRefused(t *testing.T) {
	data := []byte("the quick brown fox jumps over")
	for _, reason := range []string{"no_funds", "account_budget"} {
		f, h := hotFake(t, data, 7)
		f.OnTicket = func(*relayfake.Upload, relayfake.TicketAsk) *relayfake.Refusal {
			return &relayfake.Refusal{Status: 402, Code: "FailedPrecondition", Reason: "ACCOUNT", AccountReason: reason, ConsoleURL: "https://console.example"}
		}
		if _, err := client(t, f.URL()).Hot().Open(context.Background(), h); !errors.Is(err, ErrHotUnavailable) || !strings.Contains(err.Error(), reason) || len(f.TicketAsks()) != 1 {
			t.Errorf("Open refused %s = %v after %d requests; want no hot download naming it, asked once", reason, err, len(f.TicketAsks()))
		}
	}

	// NO_HOT_NODE says retry, yet the relayer has no node left to offer:
	// it is final here, not ridden out for Options.Wait.
	f, h := hotFake(t, data)
	start := time.Now()
	_, err := client(t, f.URL(), func(o *Options) { o.Wait = time.Minute }).Hot().Open(context.Background(), h)
	if !errors.Is(err, ErrHotUnavailable) || !strings.Contains(err.Error(), "NO_HOT_NODE") || len(f.TicketAsks()) != 1 || time.Since(start) > 5*time.Second {
		t.Errorf("Open with no hot node = %v after %d requests, %v; want no hot download naming NO_HOT_NODE, asked once", err, len(f.TicketAsks()), time.Since(start))
	}
	if _, err := client(t, f.URL()).Hot().Open(context.Background(), make([]byte, 32)); !errors.Is(err, transfer.ErrNoSuchFile) || !strings.Contains(err.Error(), "not found, or not readable with this key or grant") {
		t.Errorf("Open of no file = %v; want transfer.ErrNoSuchFile, saying the key may not read it", err)
	}
	// A client without a key asks anonymously: one ask, signed by none,
	// and no /v1/info, since it signs nothing under a domain.
	kf, kh := hotFake(t, data, 7)
	infos := infoCalls(kf)
	if _, err := keyless(t, kf.URL()).Hot().Open(context.Background(), kh); err != nil {
		t.Errorf("Open without a key = %v; want an anonymous ticket", err)
	}
	if asks := kf.TicketAsks(); len(asks) != 1 || !asks[0].Anonymous || infoCalls(kf) != infos {
		t.Errorf("asks %+v, calls %v; want one anonymous ask and no info", asks, kf.Calls())
	}

	f, h = hotFake(t, data, 7)
	file, err := client(t, f.URL()).Hot().Open(context.Background(), h)
	if err != nil {
		t.Fatal(err)
	}
	f.OnHotGet = func(*relayfake.Upload, uint64) *relayfake.DownloadPlan { return &relayfake.DownloadPlan{HangUp: true} }
	if err := file.ReadRange(context.Background(), 0, file.Size(), &bytes.Buffer{}); !errors.Is(err, ErrHotUnavailable) || !strings.Contains(err.Error(), "NO_HOT_NODE") {
		t.Errorf("ReadRange after the last node failed = %v; want no hot download naming NO_HOT_NODE", err)
	}
	if slices.Contains(f.Calls(), "download") {
		t.Errorf("calls %v; want nothing read through the relayer in its place", f.Calls())
	}
}

// A hot node's failure is named as the node's, by its host, and never
// shows the ticket its URL carries, which bills the user to whoever sees
// it.
func TestHotNodeErrorsNameTheNodeNotTheTicket(t *testing.T) {
	for name, plan := range map[string]*relayfake.DownloadPlan{
		"no answer":   {HangUp: true},
		"a refusal":   {Refuse: &relayfake.Refusal{Status: 503, Code: "Unavailable", Reason: "AT_CAPACITY"}},
		"silent long": {Mute: true},
	} {
		f, h := hotFake(t, []byte("the quick brown fox"), 7)
		f.OnHotGet = func(*relayfake.Upload, uint64) *relayfake.DownloadPlan { return plan }
		c := client(t, f.URL(), func(o *Options) { o.HotProviders, o.HotHeaderTimeout = 1, 100*time.Millisecond })
		file, err := c.Hot().Open(context.Background(), h)
		if err != nil {
			t.Fatal(err)
		}
		err = file.ReadRange(context.Background(), 0, file.Size(), &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "hot node 127.0.0.1:") || strings.Contains(err.Error(), "relayer did not answer") || strings.Contains(err.Error(), "ticket-") {
			t.Errorf("%s: ReadRange = %v; want the hot node named by its host, and no ticket", name, err)
		}
	}
}

// grantG is a read grant as a test carries it: 152 characters, which the
// fake never checks.
var grantG = strings.Repeat("Gr4nt_", 25) + "Gr"

// infoCalls counts the /v1/info calls f has served: the upload that stored
// a test's file asks one.
func infoCalls(f *relayfake.Relayer) int {
	n := 0
	for _, c := range f.Calls() {
		if c == "info" {
			n++
		}
	}
	return n
}

// keyless is a client of url without a key, over fast.
func keyless(t *testing.T, url string) *Client {
	t.Helper()
	c, err := New(url, nil, relayfake.Domain, fast)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Without a key a hot ticket request carries no signature headers and the
// download still completes.
func TestHotAnonymousSendsNoSignature(t *testing.T) {
	data := []byte("the quick brown fox jumps over")
	f, h := hotFake(t, data, 7)
	var mu sync.Mutex
	var headers []http.Header
	f.OnRequest = func(r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		headers = append(headers, r.Header.Clone())
	}
	infos := infoCalls(f)
	file, err := keyless(t, f.URL()).Hot().Open(context.Background(), h)
	if err != nil {
		t.Fatalf("anonymous Open = %v", err)
	}
	var out bytes.Buffer
	if err := file.ReadRange(context.Background(), 0, file.Size(), &out); err != nil || !bytes.Equal(out.Bytes(), data) {
		t.Fatalf("anonymous ReadRange = %q, %v", out.Bytes(), err)
	}
	if asks := f.TicketAsks(); len(asks) != 1 || !asks[0].Anonymous {
		t.Fatalf("asks %+v; want one anonymous", asks)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, hd := range headers {
		if hd.Get("X-0G-Signature") != "" || hd.Get("X-0G-Signed-At") != "" {
			t.Fatalf("an anonymous client sent %v", hd)
		}
	}
	if infoCalls(f) != infos {
		t.Fatal("an anonymous ticket asked /v1/info: it signs nothing, so it checks no domain")
	}
}

// HotWith sends its grant and owner on the first ticket ask and on every
// renewal, which avoids the node that failed.
func TestHotSendsGrantOwnerAndRenewalKeepsThem(t *testing.T) {
	data := []byte("the quick brown fox jumps over")
	f, h := hotFake(t, data, 7, 8)
	hung := false
	f.OnHotGet = func(_ *relayfake.Upload, p uint64) *relayfake.DownloadPlan {
		if p == 7 && !hung {
			hung = true
			return &relayfake.DownloadPlan{HangUp: true}
		}
		return nil
	}
	owner := "11111111-2222-4333-8444-555555555555"
	file, err := client(t, f.URL()).HotWith(Access{Grant: grantG, Owner: owner}).Open(context.Background(), h)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := file.ReadRange(context.Background(), 0, file.Size(), &out); err != nil || !bytes.Equal(out.Bytes(), data) {
		t.Fatalf("ReadRange = %q, %v; want the file whole", out.Bytes(), err)
	}
	asks := f.TicketAsks()
	if len(asks) != 2 || !slices.Equal(asks[1].Avoid, []uint64{7}) {
		t.Fatalf("asks %+v; want two, the second avoiding node 7", asks)
	}
	for i, a := range asks {
		if a.Grant != grantG || a.Owner != owner || a.Anonymous || a.ObjectList != nil {
			t.Errorf("ask %d %+v; want the grant and owner, signed, no list", i, a)
		}
	}
}

// LG-19: a read naming one file by id sends the owner and the id on every
// ask, the first and the renewal after a node fails (kv-replay design S6).
func TestHotSendsTheFileIDOnEveryAsk(t *testing.T) {
	data := []byte("the quick brown fox jumps over")
	f, h := hotFake(t, data, 7, 8)
	hung := false
	f.OnHotGet = func(_ *relayfake.Upload, p uint64) *relayfake.DownloadPlan {
		if p == 7 && !hung {
			hung = true
			return &relayfake.DownloadPlan{HangUp: true}
		}
		return nil
	}
	owner := "11111111-2222-4333-8444-555555555555"
	file, err := client(t, f.URL()).HotWith(Access{Owner: owner, FileID: 42}).Open(context.Background(), h)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := file.ReadRange(context.Background(), 0, file.Size(), &out); err != nil || !bytes.Equal(out.Bytes(), data) {
		t.Fatalf("ReadRange = %q, %v; want the file whole", out.Bytes(), err)
	}
	asks := f.TicketAsks()
	if len(asks) != 2 {
		t.Fatalf("asks %+v; want two", asks)
	}
	for i, a := range asks {
		if a.FileID != 42 || a.Owner != owner || a.Anonymous {
			t.Errorf("ask %d %+v; want file 42 of %s, signed", i, a, owner)
		}
	}
}

// No refusal of a read with a grant shows the grant, which opens the file
// to whoever reads the error.
func TestHotErrorsNeverShowTheGrant(t *testing.T) {
	data := []byte("the quick brown fox jumps over")
	for _, r := range []*relayfake.Refusal{
		{Status: 401, Code: "PermissionDenied", Reason: "READ_GRANT_INVALID"},
		{Status: 404, Code: "NotFound"},
		{Status: 402, Code: "FailedPrecondition", Reason: "OWNER_CANNOT_PAY"},
		{Status: 503, Code: "Unavailable", Reason: "HOT_BUSY", Retry: true},
	} {
		f, h := hotFake(t, data, 7)
		f.OnTicket = func(*relayfake.Upload, relayfake.TicketAsk) *relayfake.Refusal { return r }
		_, err := keyless(t, f.URL()).HotWith(Access{Grant: grantG}).Open(context.Background(), h)
		if err == nil || strings.Contains(err.Error(), grantG) {
			t.Errorf("%d %s: Open = %v; want a failure that does not show the grant", r.Status, r.Reason, err)
		}
	}
}

// Each refusal of a download maps to its own error, none naming a free
// path: an owner that cannot pay is no refusal of the reader's own
// account; a grant refused as invalid names the deployment's
// grant_max_secs among its causes.
func TestClientsMapEachDownloadRefusal(t *testing.T) {
	data := []byte("the quick brown fox jumps over")
	for name, c := range map[string]struct {
		refuse  *relayfake.Refusal
		is, not error
		says    string
	}{
		"owner cannot pay": {&relayfake.Refusal{Status: 402, Code: "FailedPrecondition", Reason: "OWNER_CANNOT_PAY"}, ErrOwnerCannotPay, ErrHotUnavailable,
			"the file's owner, or the account paying for its downloads, cannot pay now"},
		"no funds":       {&relayfake.Refusal{Status: 402, Code: "FailedPrecondition", Reason: "ACCOUNT", AccountReason: "no_funds"}, ErrHotUnavailable, ErrOwnerCannotPay, "no_funds"},
		"not found":      {&relayfake.Refusal{Status: 404, Code: "NotFound"}, transfer.ErrNoSuchFile, nil, "not found, or not readable with this key or grant"},
		"no hot storage": {&relayfake.Refusal{Status: 501, Code: "Unimplemented"}, ErrNoDownloads, ErrHotUnavailable, "this deployment serves no downloads"},
		"grant invalid":  {&relayfake.Refusal{Status: 401, Code: "PermissionDenied", Reason: "READ_GRANT_INVALID"}, nil, ErrHotUnavailable, "grant_max_secs"},
		"readers pay":    {&relayfake.Refusal{Status: 401, Code: "Unauthenticated", Reason: "READER_PAYS"}, nil, ErrOwnerCannotPay, "READER_PAYS"},
	} {
		f, h := hotFake(t, data, 7)
		f.OnTicket = func(*relayfake.Upload, relayfake.TicketAsk) *relayfake.Refusal { return c.refuse }
		_, err := client(t, f.URL()).HotWith(Access{Grant: grantG}).Open(context.Background(), h)
		var e *Error
		if err == nil || (c.is != nil && !errors.Is(err, c.is)) || errors.Is(err, c.not) || !errors.As(err, &e) || e.Reason != c.refuse.Reason ||
			!strings.Contains(err.Error(), c.says) || strings.Contains(err.Error(), "free") {
			t.Errorf("%s: Open = %v; want %v saying %q, naming no free path", name, err, c.is, c.says)
		}
	}
}

// A refusal's changedAt, an AUTHORIZATION_MISMATCH's, is read into the
// Error.
func TestErrorCarriesChangedAt(t *testing.T) {
	f, h := hotFake(t, []byte("the quick brown fox"), 7)
	f.OnTicket = func(*relayfake.Upload, relayfake.TicketAsk) *relayfake.Refusal {
		return &relayfake.Refusal{Status: 401, Code: "PermissionDenied", Reason: "AUTHORIZATION_MISMATCH", ChangedAt: 1_700_000_123}
	}
	_, err := client(t, f.URL()).Hot().Open(context.Background(), h)
	if e := (*Error)(nil); !errors.As(err, &e) || e.ChangedAt != 1_700_000_123 {
		t.Fatalf("Open = %v; want an Error with changedAt 1700000123", err)
	}
}

// A first ticket answered NO_HOT_NODE, as from a restarted layout before
// any hot node has reported, is asked again, backing off, within
// Options.HotWait; past it, or when the next pause would pass it, the read
// is no hot download naming NO_HOT_NODE.
func TestFirstTicketWaitsForALiveHotNode(t *testing.T) {
	data := []byte("the quick brown fox jumps over")
	noNode := func(retryAfter int) *relayfake.Refusal {
		return &relayfake.Refusal{Status: 503, Code: "Unavailable", Reason: "NO_HOT_NODE", Retry: true, RetryAfter: retryAfter}
	}
	f, h := hotFake(t, data, 7)
	until := time.Now().Add(1500 * time.Millisecond)
	f.OnTicket = func(*relayfake.Upload, relayfake.TicketAsk) *relayfake.Refusal {
		if time.Now().Before(until) {
			return noNode(1)
		}
		return nil
	}
	if _, err := client(t, f.URL(), func(o *Options) { o.HotWait = 5 * time.Second }).Hot().Open(context.Background(), h); err != nil {
		t.Fatalf("Open while no hot node is live for 1.5 s = %v; want a ticket once one is", err)
	}

	f, h = hotFake(t, data, 7)
	f.OnTicket = func(*relayfake.Upload, relayfake.TicketAsk) *relayfake.Refusal { return noNode(0) }
	start := time.Now()
	_, err := client(t, f.URL(), func(o *Options) {
		o.Backoff, o.MaxBackoff, o.HotWait = 50*time.Millisecond, 100*time.Millisecond, 300*time.Millisecond
	}).
		Hot().Open(context.Background(), h)
	if took := time.Since(start); !errors.Is(err, ErrHotUnavailable) || !strings.Contains(err.Error(), "NO_HOT_NODE") || len(f.TicketAsks()) < 2 || took < 200*time.Millisecond || took > time.Second {
		t.Fatalf("Open = %v after %d asks, %v; want no hot download naming NO_HOT_NODE, asked again within the 300 ms hot wait", err, len(f.TicketAsks()), took)
	}

	// The next ask, a Retry-After of 1 s on, would fall past the hot wait:
	// the read gives up at once.
	f, h = hotFake(t, data, 7)
	f.OnTicket = func(*relayfake.Upload, relayfake.TicketAsk) *relayfake.Refusal { return noNode(1) }
	start = time.Now()
	_, err = client(t, f.URL()).Hot().Open(context.Background(), h)
	if !errors.Is(err, ErrHotUnavailable) || len(f.TicketAsks()) != 1 || time.Since(start) > 500*time.Millisecond {
		t.Fatalf("Open = %v after %d asks, %v; want no hot download at once, asked once", err, len(f.TicketAsks()), time.Since(start))
	}
}

// A renewal that avoids a provider and is answered NO_HOT_NODE is final at
// once, however long the hot wait (§12.1): the relayer has no node left to
// offer, so the read is not held for Options.HotWait.
func TestRenewalAvoidingAProviderEndsAtNoHotNode(t *testing.T) {
	f, h := hotFake(t, []byte("the quick brown fox jumps over"), 7)
	f.OnHotGet = func(*relayfake.Upload, uint64) *relayfake.DownloadPlan { return hangUp }
	f.OnTicket = func(_ *relayfake.Upload, a relayfake.TicketAsk) *relayfake.Refusal {
		if len(a.Avoid) > 0 {
			return &relayfake.Refusal{Status: 503, Code: "Unavailable", Reason: "NO_HOT_NODE", Retry: true}
		}
		return nil
	}
	c := client(t, f.URL(), func(o *Options) { o.HotWait = 5 * time.Second })
	start := time.Now()
	err := hotRead(context.Background(), c, h, &bytes.Buffer{})
	if took := time.Since(start); !errors.Is(err, ErrHotUnavailable) || !strings.Contains(err.Error(), "NO_HOT_NODE") || len(f.TicketAsks()) != 2 || took > time.Second {
		t.Fatalf("read = %v after %d asks, %v; want no hot download naming NO_HOT_NODE after 2 asks, at once", err, len(f.TicketAsks()), took)
	}
}

// A relayer's HOT_BUSY (an owner's outside admissions full) and AT_CAPACITY
// (its tickets in flight full) are asked again after their Retry-After,
// avoiding no node, until Options.Wait ends; then the read fails naming
// HOT_BUSY, as no missing file nor an owner that cannot pay.
func TestHotBusyAndInstanceCapacityAreRetriedAfterRetryAfter(t *testing.T) {
	data := []byte("the quick brown fox jumps over")
	busy := &relayfake.Refusal{Status: 503, Code: "Unavailable", Reason: "HOT_BUSY", Retry: true, RetryAfter: 1}
	full := &relayfake.Refusal{Status: 503, Code: "Unavailable", Reason: "AT_CAPACITY", Retry: true, RetryAfter: 1}
	f, h := hotFake(t, data, 7)
	plans := []*relayfake.Refusal{busy, full, nil}
	f.OnTicket = func(*relayfake.Upload, relayfake.TicketAsk) *relayfake.Refusal {
		p := plans[0]
		plans = plans[1:]
		return p
	}
	if _, err := client(t, f.URL(), func(o *Options) { o.Wait = 30 * time.Second }).Hot().Open(context.Background(), h); err != nil {
		t.Fatalf("Open = %v; want a ticket after HOT_BUSY and AT_CAPACITY", err)
	}
	asks := f.TicketAsks()
	if len(asks) != 3 {
		t.Fatalf("%d asks; want 3", len(asks))
	}
	for i := 1; i < len(asks); i++ {
		if gap := asks[i].At.Sub(asks[i-1].At); gap < time.Second || asks[i].Avoid != nil {
			t.Errorf("ask %d came %v after the last, avoiding %v; want at least its Retry-After, avoiding none", i, gap, asks[i].Avoid)
		}
	}

	f, h = hotFake(t, data, 7)
	f.OnTicket = func(*relayfake.Upload, relayfake.TicketAsk) *relayfake.Refusal { return busy }
	start := time.Now()
	_, err := client(t, f.URL(), func(o *Options) { o.Wait = 1500 * time.Millisecond }).Hot().Open(context.Background(), h)
	var e *Error
	if !errors.As(err, &e) || e.Reason != "HOT_BUSY" || errors.Is(err, transfer.ErrNoSuchFile) || errors.Is(err, ErrOwnerCannotPay) || time.Since(start) > 3*time.Second {
		t.Fatalf("Open = %v after %v; want HOT_BUSY once the wait ends", err, time.Since(start))
	}
}

// A grant-capped ticket that ends mid-download is renewed once; the
// renewal refused READ_GRANT_EXPIRED fails the read with that refusal, the
// first half written and no hash checked against a part.
func TestAGrantCappedTicketEndingMidDownloadFailsOnceWithReadGrantExpired(t *testing.T) {
	data := []byte("the quick brown fox jumps over")
	f, h := hotFake(t, data, 7, 8)
	gets := 0
	f.OnHotGet = func(*relayfake.Upload, uint64) *relayfake.DownloadPlan {
		if gets++; gets == 1 {
			return &relayfake.DownloadPlan{CutAt: int64(len(data) / 2)}
		}
		return &relayfake.DownloadPlan{Refuse: &relayfake.Refusal{Status: 401, Code: "PermissionDenied", Reason: "TICKET_EXPIRED"}}
	}
	f.OnTicket = func(*relayfake.Upload, relayfake.TicketAsk) *relayfake.Refusal {
		if gets > 0 {
			return &relayfake.Refusal{Status: 401, Code: "PermissionDenied", Reason: "READ_GRANT_EXPIRED"}
		}
		return nil
	}
	file, err := keyless(t, f.URL()).HotWith(Access{Grant: grantG}).Open(context.Background(), h)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err = file.ReadRange(context.Background(), 0, file.Size(), &out)
	var e *Error
	if !errors.As(err, &e) || e.Status != 401 || e.Reason != "READ_GRANT_EXPIRED" || errors.Is(err, ErrHotUnavailable) || strings.Contains(err.Error(), "hashing to") {
		t.Fatalf("ReadRange = %v; want the 401 READ_GRANT_EXPIRED", err)
	}
	if asks := f.TicketAsks(); len(asks) != 2 || asks[0].Grant != grantG || asks[1].Grant != grantG {
		t.Fatalf("asks %+v; want 2, each carrying the grant", asks)
	}
	if !bytes.Equal(out.Bytes(), data[:len(data)/2]) {
		t.Fatalf("wrote %q; want the first half", out.Bytes())
	}
}

// hangUp is a hot node that hangs up with no answer, as a dead one does.
var hangUp = &relayfake.DownloadPlan{HangUp: true}

// An outside reader whose ranked node has died waits until the layout,
// which ignores its avoid, names another: the dead node's renewed tickets
// count once toward HotProviders, and the read resumes where the dead node
// stopped.
func TestAnOutsideReaderWaitsOutItsDeadTopNode(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789abcdef"), 1<<12) // 64 KiB: 16384 of the fake's 4-byte chunks
	f, h := hotFake(t, data, 7, 8)
	var died atomic.Int64 // unix nanos; 0 while node 7 lives
	f.OnPick = func(_ *relayfake.Upload, _ relayfake.TicketAsk, now time.Time) uint64 {
		if d := died.Load(); d != 0 && now.Sub(time.Unix(0, d)) > 3*time.Second { // node 7's live_secs
			return 8
		}
		return 7
	}
	f.OnHotGet = func(_ *relayfake.Upload, p uint64) *relayfake.DownloadPlan {
		if p != 7 {
			return nil
		}
		if died.CompareAndSwap(0, time.Now().UnixNano()) {
			return &relayfake.DownloadPlan{CutAt: int64(len(data) / 4)}
		}
		return hangUp
	}
	c, err := New(f.URL(), nil, relayfake.Domain, Options{Wait: 30 * time.Second, Backoff: 200 * time.Millisecond, MaxBackoff: 2 * time.Second, HotWait: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	file, err := c.Hot().Open(context.Background(), h)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := file.ReadRange(context.Background(), 0, file.Size(), &out); err != nil || !bytes.Equal(out.Bytes(), data) {
		t.Fatalf("ReadRange = %d bytes, %v; want the whole file, hashing to its data hash", out.Len(), err)
	}
	after := 0
	for _, a := range f.TicketAsks() {
		if a.At.UnixNano() > died.Load() {
			after++
		}
	}
	if after < 2 {
		t.Fatalf("%d asks after node 7 died; want at least 2, answered with node 7, then node 8", after)
	}
	if got := f.Asked(); got[len(got)-1].Provider != 8 || !strings.HasPrefix(got[len(got)-1].Range, fmt.Sprintf("bytes=%d-", len(data)/4)) {
		t.Fatalf("last GET %+v; want node 8 resuming from byte %d", got[len(got)-1], len(data)/4)
	}
}

// An outside reader whose home node is dead from the start waits for the
// layout to name the next, its asks bounded by the backoff's schedule
// (time scaled 1/100: live_secs 1.2 s, backoff 2 ms to 20 ms).
func TestAnOutsideReaderWaitsOutADeadHomeNode(t *testing.T) {
	data := []byte("the quick brown fox jumps over")
	f, h := hotFake(t, data, 7, 8)
	start := time.Now()
	named8 := 0
	f.OnPick = func(_ *relayfake.Upload, _ relayfake.TicketAsk, now time.Time) uint64 {
		if now.Sub(start) > 1200*time.Millisecond {
			named8++
			return 8
		}
		return 7
	}
	f.OnHotGet = func(_ *relayfake.Upload, p uint64) *relayfake.DownloadPlan {
		if p == 7 {
			return hangUp
		}
		return nil
	}
	c, err := New(f.URL(), nil, relayfake.Domain, Options{Wait: 3 * time.Second, Backoff: 2 * time.Millisecond, MaxBackoff: 20 * time.Millisecond, HotWait: 3 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := hotRead(context.Background(), c, h, &out); err != nil || !bytes.Equal(out.Bytes(), data) {
		t.Fatalf("read = %q, %v; want the file from node 8", out.Bytes(), err)
	}
	if before := len(f.TicketAsks()) - named8; before > 60+4+3 {
		t.Fatalf("%d asks before node 8 was named; want at most 67", before)
	}
}

// An outside reader whose ranked node is out for a second reads from it
// once it is back, never reaching HotProviders.
func TestAnOutsideReaderWaitsForItsRankedNode(t *testing.T) {
	data := []byte("the quick brown fox jumps over")
	f, h := hotFake(t, data, 7, 8)
	f.OnPick = func(*relayfake.Upload, relayfake.TicketAsk, time.Time) uint64 { return 7 }
	back := time.Now().Add(time.Second)
	f.OnHotGet = func(*relayfake.Upload, uint64) *relayfake.DownloadPlan {
		if time.Now().Before(back) {
			return hangUp
		}
		return nil
	}
	c := client(t, f.URL(), func(o *Options) { o.HotWait, o.MaxBackoff = 5*time.Second, 50*time.Millisecond })
	var out bytes.Buffer
	if err := hotRead(context.Background(), c, h, &out); err != nil || !bytes.Equal(out.Bytes(), data) {
		t.Fatalf("read = %q, %v; want the file from node 7 once it is back", out.Bytes(), err)
	}
	if slices.Contains(hotAsked(f), 8) {
		t.Fatalf("asked %v; want node 7 alone", hotAsked(f))
	}
}

// A dead node the layout keeps naming is waited out until Options.HotWait
// ends, then the read is no hot download naming the node's last failure.
func TestDeadNodeWaitEndsAtHotWait(t *testing.T) {
	data := []byte("the quick brown fox jumps over")
	f, h := hotFake(t, data, 7, 8)
	f.OnPick = func(*relayfake.Upload, relayfake.TicketAsk, time.Time) uint64 { return 7 }
	f.OnHotGet = func(*relayfake.Upload, uint64) *relayfake.DownloadPlan { return hangUp }
	c := client(t, f.URL(), func(o *Options) { o.HotWait = 500 * time.Millisecond })
	start := time.Now()
	err := hotRead(context.Background(), c, h, &bytes.Buffer{})
	if took := time.Since(start); !errors.Is(err, ErrHotUnavailable) || !strings.Contains(err.Error(), "did not answer") || took > time.Second || took < 400*time.Millisecond {
		t.Fatalf("read = %v after %v; want no hot download naming the node's silence once the 500 ms hot wait ends", err, took)
	}
}

// A node that answers a refusal is live, so each of its refusals counts,
// even named again for an outside reader: a read against a full node takes
// at most HotProviders tickets on the owner's funds, avoiding it once.
func TestOutsideReadAgainstAFullNodeTakesAtMostHotProvidersTickets(t *testing.T) {
	data := []byte("the quick brown fox jumps over")
	f, h := hotFake(t, data, 7, 8)
	f.OnPick = func(*relayfake.Upload, relayfake.TicketAsk, time.Time) uint64 { return 7 }
	f.OnHotGet = func(*relayfake.Upload, uint64) *relayfake.DownloadPlan {
		return &relayfake.DownloadPlan{Refuse: &relayfake.Refusal{Status: 503, Code: "Unavailable", Reason: "AT_CAPACITY", Retry: true, RetryAfter: 1}}
	}
	err := hotRead(context.Background(), keyless(t, f.URL()), h, &bytes.Buffer{})
	if !errors.Is(err, ErrHotUnavailable) || !strings.Contains(err.Error(), "AT_CAPACITY") {
		t.Fatalf("read = %v; want no hot download naming AT_CAPACITY", err)
	}
	if got := avoids(f); !slices.EqualFunc(got, [][]uint64{nil, {7}, {7}}, slices.Equal) {
		t.Fatalf("asks avoided %v; want 3 asks, the 2nd and 3rd avoiding node 7 once", got)
	}
}

// A hot node's 429, the reader at its download cap, is waited out for its
// Retry-After and the same ticket asked again: no new ticket is asked for.
func TestAHotNodes429IsWaitedOutOnTheSameTicket(t *testing.T) {
	data := []byte("the quick brown fox jumps over")
	f, h := hotFake(t, data, 7, 8)
	var gets []time.Time
	f.OnHotGet = func(*relayfake.Upload, uint64) *relayfake.DownloadPlan {
		if gets = append(gets, time.Now()); len(gets) == 1 {
			return &relayfake.DownloadPlan{Refuse: &relayfake.Refusal{Status: 429, Code: "ResourceExhausted", Reason: "RATE_LIMITED", Retry: true, RetryAfter: 1}}
		}
		return nil
	}
	var out bytes.Buffer
	if err := hotRead(context.Background(), client(t, f.URL(), func(o *Options) { o.HotWait = 5 * time.Second }), h, &out); err != nil || !bytes.Equal(out.Bytes(), data) {
		t.Fatalf("read = %q, %v; want the file whole", out.Bytes(), err)
	}
	if len(gets) != 2 || gets[1].Sub(gets[0]) < time.Second || !slices.Equal(hotAsked(f), []uint64{7, 7}) || len(f.TicketAsks()) != 1 {
		t.Fatalf("GETs of %v, %d asks; want node 7 again on the one ticket at least 1 s after its 429", hotAsked(f), len(f.TicketAsks()))
	}
}

// Bytes between two 429s restart the hot wait: only 429s in a row share
// it, so a 429 later than the hot wait after the first, with bytes between
// them, is waited out on the same ticket like the first.
func TestBytesRestartTheHotWaitOfA429(t *testing.T) {
	data := []byte("the quick brown fox jumps over")
	f, h := hotFake(t, data, 7, 8)
	gets := 0
	f.OnHotGet = func(*relayfake.Upload, uint64) *relayfake.DownloadPlan {
		if gets++; gets == 1 || gets == 3 {
			return &relayfake.DownloadPlan{Refuse: &relayfake.Refusal{Status: 429, Code: "ResourceExhausted", Reason: "RATE_LIMITED", Retry: true}}
		}
		return nil
	}
	c := client(t, f.URL(), func(o *Options) { o.HotWait = time.Second })
	file, err := c.Hot().Open(context.Background(), h)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		if i == 1 {
			time.Sleep(1200 * time.Millisecond)
		}
		var out bytes.Buffer
		if err := file.ReadRange(context.Background(), 0, file.Size(), &out); err != nil || !bytes.Equal(out.Bytes(), data) {
			t.Fatalf("read %d = %q, %v; want the file whole", i+1, out.Bytes(), err)
		}
	}
	if got := hotAsked(f); !slices.Equal(got, []uint64{7, 7, 7, 7}) {
		t.Errorf("GETs went to %v; want node 7 each time, its two 429s waited out", got)
	}
	for _, a := range avoids(f) {
		if len(a) != 0 {
			t.Errorf("asks avoided %v; want none avoiding node 7", avoids(f))
			break
		}
	}
}
