package relayclient

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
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

// A stream the node cuts midway is resumed against the same ticket URL,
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
// the first answer's ETag: a node that dies mid-stream (cut, then no answer
// to the resume), one at capacity (503), one refusing the ticket (401), one
// answering the headers and then nothing.
func TestHotDownloadReticketsWhenANodeFails(t *testing.T) {
	data := []byte("the quick brown fox jumps over")
	refuse := func(status int, reason string) *relayfake.DownloadPlan {
		return &relayfake.DownloadPlan{Refuse: &relayfake.Refusal{Status: status, Code: "Unavailable", Reason: reason}}
	}
	for name, first := range map[string][]*relayfake.DownloadPlan{
		"dies mid-stream":                {{CutAt: 10}, {HangUp: true}},
		"at capacity":                    {refuse(503, "AT_CAPACITY")},
		"holds the downloader's streams": {{Refuse: &relayfake.Refusal{Status: 429, Code: "ResourceExhausted", Reason: "RATE_LIMITED", Retry: true}}},
		"refuses the ticket":             {refuse(401, "TICKET_INVALID")},
		"stalls before a byte":           {{Stall: true}},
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

// A ticket the relayer refuses is no hot download, naming why: an account
// refusal for a verdict's stop (402), no hot node to try (503
// NO_HOT_NODE), at Open or when a read needs a new ticket; nothing is read
// in its place. A file the relayer does not serve is transfer.ErrNoSuchFile,
// and a client without a key asks for no ticket.
func TestHotDownloadRefused(t *testing.T) {
	data := []byte("the quick brown fox jumps over")
	for _, reason := range []string{"no_funds", "account_budget"} {
		f, h := hotFake(t, data, 7)
		f.OnTicket = func(*relayfake.Upload, []uint64) *relayfake.Refusal {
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
	if _, err := client(t, f.URL()).Hot().Open(context.Background(), make([]byte, 32)); !errors.Is(err, transfer.ErrNoSuchFile) {
		t.Errorf("Open of no file = %v; want transfer.ErrNoSuchFile", err)
	}
	keyless, err := New(f.URL(), nil, relayfake.Domain, fast)
	if err != nil {
		t.Fatal(err)
	}
	before := len(f.TicketAsks())
	if _, err := keyless.Hot().Open(context.Background(), h); err == nil || len(f.TicketAsks()) != before {
		t.Errorf("Open without a key = %v after %d requests; want it refused before any", err, len(f.TicketAsks())-before)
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
