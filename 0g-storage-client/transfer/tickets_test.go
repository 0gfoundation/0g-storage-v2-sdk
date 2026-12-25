package transfer

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// tk is a read ticket over [start, start+count) whose token is token. Tokens
// are opaque to transfer: any bytes do.
func tk(start, count uint64, token string, expiresAt uint64) *layoutv1.ReadTicket {
	return &layoutv1.ReadTicket{StartPos: start, Count: count, Token: []byte(token), ExpiresAt: expiresAt}
}

// byHashFile computes data's chunk hashes in 64-byte chunks and answers the
// GetFileByHashResponse of its copies, whose positions and tickets the test
// fills in, and its data hash.
func byHashFile(t *testing.T, data []byte, copies ...*layoutv1.FileCopy) (*layoutv1.GetFileByHashResponse, []byte) {
	t.Helper()
	sum, err := datahash.Compute(bytes.NewReader(data), int64(len(data)), 64)
	if err != nil {
		t.Fatal(err)
	}
	return &layoutv1.GetFileByHashResponse{
		FileSize: int64(len(data)), ChunkSize: 64, ChunkHashes: datahash.Pack(sum.Leaves), Copies: copies,
	}, sum.DataHash[:]
}

// FileByHash keeps each copy's read tickets with that copy, sorted by their
// start, and a ticket covers the positions of its range and no other
// (spec §10.3).
func TestFileByHash_KeepsEachCopysTickets(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	c := newTestClient(t, conn, insecureOpts)
	resp, hash := byHashFile(t, mkData(3*64+10),
		// copy 100: its reservation [10, 14) after a retry moved chunk 2 to 40
		&layoutv1.FileCopy{FileId: 100, Positions: []uint64{10, 11, 40, 13}, Tickets: []*layoutv1.ReadTicket{tk(40, 1, "b", 9), tk(10, 4, "a", 9)}},
		&layoutv1.FileCopy{FileId: 101, Positions: []uint64{200, 201, 202, 203}, Tickets: []*layoutv1.ReadTicket{tk(200, 4, "c", 9)}})
	srv.serveByHash(hash, resp)

	f, err := c.FileByHash(context.Background(), hash, nil)
	if err != nil {
		t.Fatalf("FileByHash: %v", err)
	}
	if len(f.tickets) != 2 || f.tickets[0].fileID != 100 || f.tickets[1].fileID != 101 {
		t.Fatalf("tickets = %v, want one set per copy, 100 then 101", f.tickets)
	}
	for _, w := range []struct {
		copy  int
		pos   uint64
		token string
	}{{0, 10, "a"}, {0, 13, "a"}, {0, 40, "b"}, {1, 203, "c"}} {
		if got := f.tickets[w.copy].covering(w.pos); string(got.GetToken()) != w.token {
			t.Errorf("copy %d covering(%d) = %q, want %q", w.copy, w.pos, got.GetToken(), w.token)
		}
	}
	for _, pos := range []uint64{9, 14, 39, 41} {
		if got := f.tickets[0].covering(pos); got != nil {
			t.Errorf("copy 100 covering(%d) = %q, want none", pos, got.GetToken())
		}
	}
	if !bytes.Equal(f.tickets[0].dataHash, hash) {
		t.Errorf("the copy's data hash = %x, want the file's", f.tickets[0].dataHash)
	}
}

// Copies an insecure layout answers carry no tickets: their sets are nil,
// which read with no ticket.
func TestFileByHash_ACopyWithoutTicketsReadsWithout(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	c := newTestClient(t, conn, insecureOpts)
	resp, hash := byHashFile(t, mkData(64),
		&layoutv1.FileCopy{FileId: 100, Positions: []uint64{10}},
		&layoutv1.FileCopy{FileId: 101, Positions: []uint64{20}})
	srv.serveByHash(hash, resp)

	f, err := c.FileByHash(context.Background(), hash, nil)
	if err != nil {
		t.Fatalf("FileByHash: %v", err)
	}
	if len(f.tickets) != 2 || f.tickets[0] != nil || f.tickets[1] != nil {
		t.Errorf("tickets = %v, want two nil sets", f.tickets)
	}
}

// An empty file's copy has no range and no ticket (spec §10.3): reading it
// reads no node.
func TestFileByHash_AnEmptyFileNeedsNoTickets(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	c := newTestClient(t, conn, insecureOpts)
	resp, hash := byHashFile(t, nil, &layoutv1.FileCopy{FileId: 100})
	srv.serveByHash(hash, resp)

	f, err := c.FileByHash(context.Background(), hash, nil)
	if err != nil {
		t.Fatalf("FileByHash: %v", err)
	}
	if len(f.tickets) != 1 || f.tickets[0] != nil {
		t.Fatalf("tickets = %v, want one nil set", f.tickets)
	}
	var out bytes.Buffer
	if err := c.ReadRange(context.Background(), f, 0, 0, &out); err != nil || out.Len() != 0 {
		t.Fatalf("ReadRange = %d bytes, %v; want nothing", out.Len(), err)
	}
	if n := len(srv.readTicketCalls()); n != 0 {
		t.Errorf("%d GetReadTickets for an empty file, want none", n)
	}
	for _, u := range allUnits(s0, s1) {
		if n := u.count("Read"); n != 0 {
			t.Errorf("a unit served %d Reads of an empty file, want none", n)
		}
	}
}

// A ticket with no positions or no token is not kept; a copy whose every
// ticket is so has no set.
func TestFileByHash_DropsUnusableTickets(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	c := newTestClient(t, conn, insecureOpts)
	resp, hash := byHashFile(t, mkData(2*64),
		&layoutv1.FileCopy{FileId: 100, Positions: []uint64{20, 21}, Tickets: []*layoutv1.ReadTicket{tk(10, 0, "a", 9), tk(14, 2, "", 9), tk(20, 2, "z", 9)}},
		&layoutv1.FileCopy{FileId: 101, Positions: []uint64{30, 31}, Tickets: []*layoutv1.ReadTicket{tk(30, 0, "a", 9), tk(30, 2, "", 9)}})
	srv.serveByHash(hash, resp)

	f, err := c.FileByHash(context.Background(), hash, nil)
	if err != nil {
		t.Fatalf("FileByHash: %v", err)
	}
	for _, pos := range []uint64{10, 14, 15} {
		if got := f.tickets[0].covering(pos); got != nil {
			t.Errorf("covering(%d) = %q, want none", pos, got.GetToken())
		}
	}
	if got := f.tickets[0].covering(21); string(got.GetToken()) != "z" {
		t.Errorf("covering(21) = %q, want z", got.GetToken())
	}
	if f.tickets[1] != nil {
		t.Errorf("copy 101's set = %v, want nil: none of its tickets is usable", f.tickets[1])
	}
}

// covering is the held ticket whose range holds the position, whatever order
// the layout answered them in; a nil set covers nothing.
func TestCoveringIsTheRangeHoldingThePosition(t *testing.T) {
	c := newTestClient(t, serveLayout(t, &fakeLayout{}), insecureOpts)
	set := newCopyTickets(c, 1, []byte{1}, []*layoutv1.ReadTicket{tk(90, 1, "c", 9), tk(10, 6, "a", 9), tk(40, 2, "b", 9)})
	for pos, want := range map[uint64]string{10: "a", 15: "a", 40: "b", 41: "b", 90: "c", 0: "", 16: "", 39: "", 42: "", 91: ""} {
		if got := set.covering(pos); string(got.GetToken()) != want {
			t.Errorf("covering(%d) = %q, want %q", pos, got.GetToken(), want)
		}
	}
	var none *copyTickets
	if got := none.covering(10); got != nil {
		t.Errorf("a nil set's covering(10) = %v, want nil", got)
	}
}

// byHashOf is the GetFileByHashResponse of m's one copy, file id 100, with no
// ticket yet.
func byHashOf(m stored) *layoutv1.GetFileByHashResponse {
	return &layoutv1.GetFileByHashResponse{FileSize: m.FileSize, ChunkSize: m.ChunkSize, ChunkHashes: m.ChunkHashes,
		Copies: []*layoutv1.FileCopy{{FileId: 100, Positions: slices.Clone(m.positions)}}}
}

// sentAt is the ticket the Reads of pos carried on any unit, nil for none.
func sentAt(units []*fakeUnit, pos uint64) []byte {
	var sent []byte
	for _, u := range units {
		if tok := u.ticketAt(pos); tok != nil {
			sent = tok
		}
	}
	return sent
}

// Every Read of a copy carries the ticket covering its position (spec §9.2,
// §10.3): here the reservation's for its first four chunks, a second
// ticket's for the last two.
func TestReadRange_SendsTheTicketCoveringEachPosition(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	c := newTestClient(t, conn, insecureOpts)
	data, m, hash := rangeFile(t, c, srv) // six chunks at m's positions
	later := uint64(time.Now().Add(time.Hour).Unix())
	resp := byHashOf(m)
	resp.Copies[0].Tickets = []*layoutv1.ReadTicket{tk(m.positions[0], 4, "reservation", later), tk(m.positions[4], 2, "run", later)}
	srv.serveByHash(hash, resp)
	f, err := c.FileByHash(context.Background(), hash, nil)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := c.ReadRange(context.Background(), f, 0, f.FileSize, &out); err != nil || !bytes.Equal(out.Bytes(), data) {
		t.Fatalf("ReadRange = %d bytes, %v; want the file", out.Len(), err)
	}
	for i, pos := range m.positions {
		want := "reservation"
		if i >= 4 {
			want = "run"
		}
		if sent := sentAt(allUnits(s0, s1), pos); string(sent) != want {
			t.Errorf("chunk %d at %d was read with %q, want %q", i, pos, sent, want)
		}
	}
}

// A copy the layout answered without tickets is read with none.
func TestReadRange_ACopyWithoutTicketsSendsNone(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	c := newTestClient(t, conn, insecureOpts)
	data, m, hash := rangeFile(t, c, srv)
	f, err := c.FileByHash(context.Background(), hash, nil)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := c.ReadRange(context.Background(), f, 0, f.FileSize, &out); err != nil || !bytes.Equal(out.Bytes(), data) {
		t.Fatalf("ReadRange = %d bytes, %v; want the file", out.Len(), err)
	}
	for i, pos := range m.positions {
		if n := reads(m, allUnits(s0, s1))[i]; n == 0 {
			t.Fatalf("chunk %d was not read", i)
		}
		if sent := sentAt(allUnits(s0, s1), pos); sent != nil {
			t.Errorf("chunk %d at %d was read with %q, want no ticket", i, pos, sent)
		}
	}
}

// Each copy is read with its own tickets: a chunk the first copy cannot
// serve is read from the second with the second's.
func TestReadRange_EachCopySendsItsOwnTickets(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	c := newTestClient(t, conn, insecureOpts)
	data, m, hash := rangeFile(t, c, srv)
	later := uint64(time.Now().Add(time.Hour).Unix())
	resp := byHashOf(m)
	// Copy 0 lists positions no unit holds, so every chunk comes from copy 1.
	empty := []uint64{5000, 5001, 5002, 5003, 5004, 5005}
	resp.Copies = []*layoutv1.FileCopy{
		{FileId: 100, Positions: empty, Tickets: []*layoutv1.ReadTicket{tk(5000, 6, "zero", later)}},
		{FileId: 101, Positions: m.positions, Tickets: []*layoutv1.ReadTicket{tk(m.positions[0], 6, "one", later)}},
	}
	srv.serveByHash(hash, resp)
	f, err := c.FileByHash(context.Background(), hash, nil)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := c.ReadRange(context.Background(), f, 0, f.FileSize, &out); err != nil || !bytes.Equal(out.Bytes(), data) {
		t.Fatalf("ReadRange = %d bytes, %v; want the file", out.Len(), err)
	}
	for i := range m.positions {
		if sent := sentAt(allUnits(s0, s1), empty[i]); string(sent) != "zero" {
			t.Errorf("copy 0's chunk %d was read with %q, want zero", i, sent)
		}
		if sent := sentAt(allUnits(s0, s1), m.positions[i]); string(sent) != "one" {
			t.Errorf("copy 1's chunk %d was read with %q, want one", i, sent)
		}
	}
}

// merge adds the answered tickets to the held ones, an answer replacing the
// held ticket of its start, all kept sorted.
func TestMergeKeepsEveryAnsweredRange(t *testing.T) {
	c := newTestClient(t, serveLayout(t, &fakeLayout{}), insecureOpts)
	set := newCopyTickets(c, 1, []byte{1}, []*layoutv1.ReadTicket{tk(90, 1, "c", 9), tk(10, 6, "old", 9)})
	set.merge([]*layoutv1.ReadTicket{tk(40, 2, "b", 9), tk(10, 6, "new", 9)})
	var got []string
	for _, h := range set.held {
		got = append(got, fmt.Sprintf("%d+%d:%s", h.StartPos, h.Count, h.Token))
	}
	if want := []string{"10+6:new", "40+2:b", "90+1:c"}; !slices.Equal(got, want) {
		t.Errorf("held = %v, want %v", got, want)
	}
}

// askReadTickets names the copy and the position, keeps the usable tickets
// of the answer, and an early ask is one call however it fails.
func TestAskReadTicketsKeepsUsableTicketsAndNamesTheCopy(t *testing.T) {
	srv := &fakeLayout{}
	c := newTestClient(t, serveLayout(t, srv), insecureOpts)
	srv.setOnReadTickets(func(*layoutv1.GetReadTicketsRequest) (*layoutv1.GetReadTicketsResponse, error) {
		return &layoutv1.GetReadTicketsResponse{Tickets: []*layoutv1.ReadTicket{tk(10, 6, "a", 9), tk(40, 0, "b", 9), tk(90, 1, "", 9)}}, nil
	})
	got, err := c.askReadTickets(context.Background(), 21, []byte("H"), 12, false)
	if err != nil || len(got) != 1 || string(got[0].Token) != "a" {
		t.Fatalf("askReadTickets = %v, %v; want the one usable ticket", got, err)
	}
	if calls := srv.readTicketCalls(); len(calls) != 1 || calls[0].FileId != 21 || string(calls[0].DataHash) != "H" || calls[0].Position != 12 {
		t.Fatalf("GetReadTickets calls = %v, want one for file 21, H, position 12", calls)
	}

	srv.setOnReadTickets(func(*layoutv1.GetReadTicketsRequest) (*layoutv1.GetReadTicketsResponse, error) {
		return nil, status.Error(codes.Unavailable, "layout restarting")
	})
	if _, err := c.askReadTickets(context.Background(), 21, []byte("H"), 12, true); status.Code(err) != codes.Unavailable {
		t.Fatalf("an early ask's error = %v, want the layout's Unavailable", err)
	}
	if n := len(srv.readTicketCalls()); n != 2 {
		t.Errorf("%d GetReadTickets calls, want 2: an early ask is not retried", n)
	}
}

// ticketed is a file of one copy whose first chunks sit in its reservation
// and whose last ones were each moved to a position of its own, so each is a
// range of its own (spec §10.3), and the test clock its tickets are timed by.
type ticketed struct {
	c     *Client
	srv   *fakeLayout
	f     FileInfo
	units []*fakeUnit
	spans [][2]uint64   // each range's start and count, in position order
	clock *atomic.Int64 // the Client's now, in Unix seconds
}

// ticketedFile serves a file of n chunks in ranges ranges (its last
// ranges-1 chunks moved), whose lookup answers tickets for the first lookup
// ranges, each expiring at expires with token "t<start>@lookup". The clock
// starts at expires.
func ticketedFile(t *testing.T, n, ranges, lookup int, expires time.Time) *ticketed {
	t.Helper()
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	x := &ticketed{srv: srv, units: allUnits(s0, s1), clock: new(atomic.Int64)}
	x.clock.Store(expires.Unix())
	x.c = newTestClient(t, conn, testRetry(Options{InsecureTransport: true, ControlPlaneBackoff: 10 * time.Millisecond, DownloadConcurrency: 4}))
	x.c.now = func() time.Time { return time.Unix(x.clock.Load(), 0) }
	const start = 100
	data := mkData(n * 64)
	var positions []uint64
	x.spans = [][2]uint64{{start, uint64(n)}}
	for i := range n {
		pos := uint64(start + i)
		if i > n-ranges {
			pos = uint64(start + 1000 + 2*i)
			x.spans = append(x.spans, [2]uint64{pos, 1})
		}
		positions = append(positions, pos)
	}
	for i, pos := range positions {
		for _, u := range x.units {
			u.mu.Lock()
			u.store[pos] = slices.Clone(data[i*64 : (i+1)*64])
			u.mu.Unlock()
		}
	}
	resp, hash := byHashFile(t, data, &layoutv1.FileCopy{FileId: 100, Positions: positions,
		Tickets: x.answer(start, lookup, expires, "lookup").Tickets})
	srv.serveByHash(hash, resp)
	var err error
	if x.f, err = x.c.FileByHash(context.Background(), hash, nil); err != nil {
		t.Fatal(err)
	}
	return x
}

// answer is GetReadTickets' answer for pos: up to max ranges from the one
// holding pos, expiring at expires, each token "t<start>@<tag>".
func (x *ticketed) answer(pos uint64, max int, expires time.Time, tag string) *layoutv1.GetReadTicketsResponse {
	resp := &layoutv1.GetReadTicketsResponse{}
	for _, s := range x.spans {
		if len(resp.Tickets) == max {
			break
		}
		if len(resp.Tickets) > 0 || (pos >= s[0] && pos < s[0]+s[1]) {
			resp.Tickets = append(resp.Tickets, tk(s[0], s[1], fmt.Sprintf("t%d@%s", s[0], tag), uint64(expires.Unix())))
		}
	}
	return resp
}

// readChunk reads chunk i of the file through ReadRange.
func (x *ticketed) readChunk(i int) error {
	var b bytes.Buffer
	return x.c.ReadRange(context.Background(), x.f, int64(i)*64, 1, &b)
}

// A read whose position no held ticket covers asks GetReadTickets for that
// position, once, and reads with the answer (spec §9.2).
func TestFillAsksForARangePastItsLookupTickets(t *testing.T) {
	expires := time.Unix(1_800_000_900, 0)
	x := ticketedFile(t, 33, 33, 32, expires)
	x.clock.Store(expires.Unix() - 600)
	x.srv.setOnReadTickets(func(req *layoutv1.GetReadTicketsRequest) (*layoutv1.GetReadTicketsResponse, error) {
		return x.answer(req.Position, 32, time.Unix(x.clock.Load()+900, 0), "renewed"), nil
	})
	if err := x.readChunk(0); err != nil {
		t.Fatalf("read chunk 0: %v", err)
	}
	if n := len(x.srv.readTicketCalls()); n != 0 {
		t.Fatalf("a covered chunk: %d GetReadTickets, want 0", n)
	}
	if err := x.readChunk(32); err != nil {
		t.Fatalf("read chunk 32: %v", err)
	}
	pos := x.f.copies[0][32]
	calls := x.srv.readTicketCalls()
	if len(calls) != 1 || calls[0].FileId != 100 || !bytes.Equal(calls[0].DataHash, x.f.DataHash) || calls[0].Position != pos {
		t.Fatalf("33rd range: GetReadTickets %v, want one asking for position %d", calls, pos)
	}
	if sent := sentAt(x.units, pos); string(sent) != fmt.Sprintf("t%d@renewed", pos) {
		t.Errorf("chunk 32 was read with %q, want the renewal's ticket", sent)
	}
}

// A renewal with no ticket to fall back on rides out a layout restart.
func TestRenewalRidesOutALayoutRestartWhenNoTicketIsHeld(t *testing.T) {
	expires := time.Unix(1_800_000_900, 0)
	x := ticketedFile(t, 33, 33, 32, expires)
	x.clock.Store(expires.Unix() - 600)
	var calls atomic.Int64
	x.srv.setOnReadTickets(func(req *layoutv1.GetReadTicketsRequest) (*layoutv1.GetReadTicketsResponse, error) {
		if calls.Add(1) <= 3 {
			return nil, status.Error(codes.Unavailable, "layout restarting")
		}
		return x.answer(req.Position, 32, expires, "renewed"), nil
	})
	if err := x.readChunk(32); err != nil {
		t.Fatalf("read chunk 32: %v", err)
	}
	if n := len(x.srv.readTicketCalls()); n != 4 {
		t.Errorf("%d GetReadTickets, want 4: three refused, then the answer", n)
	}
}

// A renewal whose answer does not cover the position fails the read after
// that one call, naming the position: it never loops.
func TestARenewalThatMissesThePositionFailsOnce(t *testing.T) {
	expires := time.Unix(1_800_000_900, 0)
	x := ticketedFile(t, 33, 33, 32, expires)
	x.clock.Store(expires.Unix() - 600)
	x.srv.setOnReadTickets(func(*layoutv1.GetReadTicketsRequest) (*layoutv1.GetReadTicketsResponse, error) {
		return x.answer(x.spans[0][0], 32, expires, "other"), nil // ranges 1–32 only
	})
	pos := x.f.copies[0][32]
	err := x.readChunk(32)
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("no ticket covering position %d", pos)) {
		t.Fatalf("read chunk 32 = %v, want it to fail naming position %d", err, pos)
	}
	if n := len(x.srv.readTicketCalls()); n != 1 {
		t.Errorf("%d GetReadTickets, want 1", n)
	}
}

// A held token the caller names stale is renewed as a missing one is, and
// the answer replaces it.
func TestAStaleTokenIsRenewedLikeAMissingOne(t *testing.T) {
	srv := &fakeLayout{}
	c := newTestClient(t, serveLayout(t, srv), insecureOpts)
	now := time.Unix(1_800_000_000, 0)
	c.now = func() time.Time { return now }
	set := newCopyTickets(c, 1, []byte{1}, []*layoutv1.ReadTicket{tk(10, 6, "a", uint64(now.Unix()+3600))})
	srv.setOnReadTickets(func(*layoutv1.GetReadTicketsRequest) (*layoutv1.GetReadTicketsResponse, error) {
		return &layoutv1.GetReadTicketsResponse{Tickets: []*layoutv1.ReadTicket{tk(10, 6, "b", uint64(now.Unix()+900))}}, nil
	})
	got, err := set.ticketFor(context.Background(), 12, now, []byte("a"))
	if err != nil || string(got) != "b" {
		t.Fatalf("ticketFor = %q, %v; want the renewed b", got, err)
	}
	if calls := srv.readTicketCalls(); len(calls) != 1 || calls[0].Position != 12 {
		t.Errorf("GetReadTickets calls = %v, want one for position 12", calls)
	}
	if got := set.covering(12); string(got.GetToken()) != "b" {
		t.Errorf("covering(12) = %q, want b", got.GetToken())
	}
}

// A renewal answering the stale token again, as a re-mint in the same second
// does, sends it: the replica's second refusal is its failure, not the
// read's (spec §9.2).
func TestARenewalAnsweringTheStaleTokenSendsIt(t *testing.T) {
	srv := &fakeLayout{}
	c := newTestClient(t, serveLayout(t, srv), insecureOpts)
	now := time.Unix(1_800_000_000, 0)
	c.now = func() time.Time { return now }
	set := newCopyTickets(c, 1, []byte{1}, []*layoutv1.ReadTicket{tk(10, 6, "a", uint64(now.Unix()+900))})
	srv.setOnReadTickets(func(*layoutv1.GetReadTicketsRequest) (*layoutv1.GetReadTicketsResponse, error) {
		return &layoutv1.GetReadTicketsResponse{Tickets: []*layoutv1.ReadTicket{tk(10, 6, "a", uint64(now.Unix()+900))}}, nil
	})
	got, err := set.ticketFor(context.Background(), 12, now, []byte("a"))
	if err != nil || string(got) != "a" {
		t.Fatalf("ticketFor = %q, %v; want the re-minted a", got, err)
	}
	if n := len(srv.readTicketCalls()); n != 1 {
		t.Errorf("GetReadTickets calls = %d, want 1", n)
	}
}

// A nil set is a copy read with no ticket: it asks the layout nothing.
func TestTicketForANilSetIsNoTicket(t *testing.T) {
	var set *copyTickets
	if got, err := set.ticketFor(context.Background(), 12, time.Now(), nil); got != nil || err != nil {
		t.Errorf("ticketFor = %q, %v; want no ticket", got, err)
	}
}

// A read a minute or less before its ticket's expiry renews first; 61 s
// before, it does not (spec §9.2).
func TestFillRenewsTicketsAMinuteBeforeExpiry(t *testing.T) {
	expires := time.Unix(1_800_000_900, 0)
	x := ticketedFile(t, 33, 33, 32, expires)
	x.srv.setOnReadTickets(func(req *layoutv1.GetReadTicketsRequest) (*layoutv1.GetReadTicketsResponse, error) {
		return x.answer(req.Position, 32, time.Unix(x.clock.Load()+900, 0), "renewed"), nil
	})
	x.clock.Store(expires.Unix() - 61)
	if err := x.readChunk(0); err != nil {
		t.Fatalf("read chunk 0: %v", err)
	}
	if n := len(x.srv.readTicketCalls()); n != 0 {
		t.Fatalf("61 s before expiry: %d GetReadTickets, want 0", n)
	}
	x.clock.Store(expires.Unix() - 60)
	if err := x.readChunk(0); err != nil {
		t.Fatalf("read chunk 0: %v", err)
	}
	if calls := x.srv.readTicketCalls(); len(calls) != 1 || calls[0].Position != x.f.copies[0][0] {
		t.Fatalf("60 s before expiry: GetReadTickets %v, want one for chunk 0's position", calls)
	}
	if err := x.readChunk(0); err != nil { // the renewed ticket has 900 s left
		t.Fatalf("read chunk 0: %v", err)
	}
	if n := len(x.srv.readTicketCalls()); n != 1 {
		t.Fatalf("after the renewal: %d GetReadTickets, want still 1", n)
	}
}

// Reads of one copy share its renewal: eight reads inside the minute make one
// call. A layout refusal of a renewal fails the read with the layout's code,
// after one call.
func TestFillReticketsOncePerCopy(t *testing.T) {
	expires := time.Unix(1_800_000_900, 0)
	x := ticketedFile(t, 33, 33, 32, expires)
	x.clock.Store(expires.Unix() - 59)
	release := make(chan struct{})
	x.srv.setOnReadTickets(func(req *layoutv1.GetReadTicketsRequest) (*layoutv1.GetReadTicketsResponse, error) {
		<-release // hold the renewal until every read has asked for its ticket
		return x.answer(req.Position, 32, time.Unix(x.clock.Load()+900, 0), "renewed"), nil
	})
	errs := make(chan error, 8)
	for range 8 {
		go func() { errs <- x.readChunk(0) }()
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	for range 8 {
		if err := <-errs; err != nil {
			t.Fatalf("read chunk 0: %v", err)
		}
	}
	if n := len(x.srv.readTicketCalls()); n != 1 {
		t.Fatalf("eight reads of one range: %d GetReadTickets, want 1", n)
	}
	pos := x.f.copies[0][32]
	if err := x.readChunk(32); err != nil {
		t.Fatalf("read chunk 32: %v", err)
	}
	if calls := x.srv.readTicketCalls(); len(calls) != 2 || calls[1].Position != pos {
		t.Fatalf("GetReadTickets %v, want a second one for position %d", calls, pos)
	}

	y := ticketedFile(t, 33, 33, 32, expires)
	y.srv.setOnReadTickets(func(*layoutv1.GetReadTicketsRequest) (*layoutv1.GetReadTicketsResponse, error) {
		return nil, status.Error(codes.NotFound, "not found")
	})
	if err := y.readChunk(32); status.Code(err) != codes.NotFound {
		t.Fatalf("a refused renewal: read = %v, want the layout's NotFound", err)
	}
	if n := len(y.srv.readTicketCalls()); n != 1 {
		t.Errorf("a refused renewal: %d GetReadTickets, want 1", n)
	}
}

// A read that waited on another's renewal never sends a ticket past its
// expiry: when that renewal fails, it renews itself.
func TestAWaiterNeverSendsAnExpiredToken(t *testing.T) {
	expires := time.Unix(1_800_000_900, 0)
	x := ticketedFile(t, 33, 33, 32, expires)
	x.c.opts.ControlPlaneWait = -1 // a failed renewal fails at once
	x.clock.Store(expires.Unix() + 1)
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int64
	x.srv.setOnReadTickets(func(req *layoutv1.GetReadTicketsRequest) (*layoutv1.GetReadTicketsResponse, error) {
		if calls.Add(1) == 1 {
			close(entered)
			<-release
			return nil, status.Error(codes.Unavailable, "layout restarting")
		}
		return x.answer(req.Position, 32, time.Unix(x.clock.Load()+900, 0), "renewed"), nil
	})
	first := make(chan error, 1)
	go func() { first <- x.readChunk(0) }()
	<-entered
	second := make(chan error, 1)
	go func() { second <- x.readChunk(0) }()
	time.Sleep(50 * time.Millisecond) // the second read waits on the first's renewal
	close(release)
	if err := <-first; status.Code(err) != codes.Unavailable {
		t.Fatalf("the renewing read = %v, want the layout's Unavailable", err)
	}
	if err := <-second; err != nil {
		t.Fatalf("the waiting read: %v", err)
	}
	if n := calls.Load(); n != 2 {
		t.Errorf("%d GetReadTickets, want 2: the failed one and the waiter's own", n)
	}
	pos := x.f.copies[0][0]
	if sent := sentAt(x.units, pos); string(sent) != fmt.Sprintf("t%d@renewed", pos) {
		t.Errorf("chunk 0 was read with %q, want the waiter's renewed ticket", sent)
	}
}

// readLog is the ticket of every Read of a ticketed file, in order, each Read
// advancing the clock by a second.
type readLog struct {
	mu      sync.Mutex
	tickets []string
}

// logReads installs l on every unit of x.
func (x *ticketed) logReads(l *readLog) {
	for _, u := range x.units {
		u.mu.Lock()
		u.onRead = func(_ uint64, ticket []byte) {
			l.mu.Lock()
			defer l.mu.Unlock()
			l.tickets = append(l.tickets, string(ticket))
			x.clock.Add(1)
		}
		u.mu.Unlock()
	}
}

func (l *readLog) len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.tickets)
}

// countFrom counts the Reads logged from the i-th on that carried token.
func (l *readLog) countFrom(i int, token string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, tok := range l.tickets[i:] {
		if tok == token {
			n++
		}
	}
	return n
}

// A fill that crosses its tickets' expiry renews once, a minute before it,
// and the Reads after the renewal carry the new ticket but for those whose
// token was taken before it; a renewal answering a ticket that is itself
// inside the minute never makes the fill loop.
func TestAFillCrossingItsTicketsExpiryRenewsOnceAndNeverLoops(t *testing.T) {
	t0 := time.Unix(1_800_000_000, 0)
	x := ticketedFile(t, 64, 1, 1, t0.Add(90*time.Second))
	x.clock.Store(t0.Unix())
	var l readLog
	x.logReads(&l)
	var answeredAt atomic.Int64
	x.srv.setOnReadTickets(func(req *layoutv1.GetReadTicketsRequest) (*layoutv1.GetReadTicketsResponse, error) {
		answeredAt.Store(int64(l.len()))
		return x.answer(req.Position, 32, time.Unix(x.clock.Load()+900, 0), "renewed"), nil
	})
	var out bytes.Buffer
	if err := x.c.ReadRange(context.Background(), x.f, 0, x.f.FileSize, &out); err != nil || out.Len() != 64*64 {
		t.Fatalf("ReadRange = %d bytes, %v; want the file", out.Len(), err)
	}
	calls := x.srv.readTicketCalls()
	if len(calls) != 1 || calls[0].FileId != 100 || !bytes.Equal(calls[0].DataHash, x.f.DataHash) {
		t.Fatalf("GetReadTickets %v, want one for the copy", calls)
	}
	if old := l.countFrom(int(answeredAt.Load()), "t100@lookup"); old > 3 {
		t.Errorf("%d Reads after the renewal answered carried the lookup's ticket, want at most 3 (DownloadConcurrency 4, less the renewing read)", old)
	}
	if renewed := l.countFrom(0, "t100@renewed"); renewed == 0 {
		t.Error("no Read carried the renewed ticket")
	}

	// Every renewal answers a ticket inside the minute: each read renews once
	// and goes on, so the fill ends.
	y := ticketedFile(t, 64, 1, 1, t0.Add(90*time.Second))
	y.clock.Store(t0.Unix())
	y.logReads(new(readLog))
	y.srv.setOnReadTickets(func(req *layoutv1.GetReadTicketsRequest) (*layoutv1.GetReadTicketsResponse, error) {
		return y.answer(req.Position, 32, time.Unix(y.clock.Load()+30, 0), "short"), nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out.Reset()
	if err := y.c.ReadRange(ctx, y.f, 0, y.f.FileSize, &out); err != nil {
		t.Fatalf("ReadRange with short renewals: %v", err)
	}
	if n := len(y.srv.readTicketCalls()); n > 64 {
		t.Errorf("%d GetReadTickets for 64 chunks, want at most one a chunk", n)
	}
}

// Two reads of one copy share its renewals: one call for a range both need,
// and a call for a range of the 80 only when no answer before it covered
// it; each Read carries its own range's ticket.
func TestConcurrentReadsOfOneCopyShareItsRenewals(t *testing.T) {
	t0 := time.Unix(1_800_000_000, 0)
	x := ticketedFile(t, 64, 1, 1, t0.Add(70*time.Second))
	x.clock.Store(t0.Unix() + 15)
	x.logReads(new(readLog))
	x.srv.setOnReadTickets(func(req *layoutv1.GetReadTicketsRequest) (*layoutv1.GetReadTicketsResponse, error) {
		return x.answer(req.Position, 32, time.Unix(x.clock.Load()+900, 0), "renewed"), nil
	})
	errs := make(chan error, 2)
	for _, r := range [][2]int64{{0, x.f.FileSize}, {16 * 64, 16 * 64}} {
		go func() { errs <- x.c.ReadRange(context.Background(), x.f, r[0], r[1], io.Discard) }()
	}
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatalf("ReadRange: %v", err)
		}
	}
	if n := len(x.srv.readTicketCalls()); n != 1 {
		t.Fatalf("two reads of one range: %d GetReadTickets, want 1", n)
	}

	y := ticketedFile(t, 80, 80, 32, t0.Add(time.Hour))
	y.clock.Store(t0.Unix())
	var mu sync.Mutex
	var answered [][2]uint64
	y.srv.setOnReadTickets(func(req *layoutv1.GetReadTicketsRequest) (*layoutv1.GetReadTicketsResponse, error) {
		mu.Lock()
		defer mu.Unlock()
		for _, s := range answered {
			if req.Position >= s[0] && req.Position < s[0]+s[1] {
				t.Errorf("GetReadTickets for position %d, which an earlier answer covered", req.Position)
			}
		}
		resp := y.answer(req.Position, 32, t0.Add(time.Hour), fmt.Sprint(req.Position))
		for _, tk := range resp.Tickets {
			answered = append(answered, [2]uint64{tk.StartPos, tk.Count})
		}
		return resp, nil
	})
	chunks := []int{32, 39, 69} // in ranges 33, 40 and 70
	for _, i := range chunks {
		go func() { errs <- y.readChunk(i) }()
	}
	for range chunks {
		if err := <-errs; err != nil {
			t.Fatalf("read: %v", err)
		}
	}
	if n := len(y.srv.readTicketCalls()); n < 2 || n > 3 {
		t.Errorf("%d GetReadTickets, want 2 or 3 by the order the reads came in", n)
	}
	for _, i := range chunks {
		pos := y.f.copies[0][i]
		if sent := sentAt(y.units, pos); !strings.HasPrefix(string(sent), fmt.Sprintf("t%d@", pos)) {
			t.Errorf("chunk %d was read with %q, want its range's ticket", i, sent)
		}
	}
	for _, s := range answered {
		if y.f.tickets[0].covering(s[0]) == nil {
			t.Errorf("the range at %d an answer held is not kept", s[0])
		}
	}
}

// An early renewal that fails reads on with the held ticket, which a node
// admits until its expires_at + 300 s: one call a read, no wait for the
// layout, until a renewal answers.
func TestAFailedEarlyRenewalFallsBackToTheHeldTicket(t *testing.T) {
	t0 := time.Unix(1_800_000_000, 0)
	x := ticketedFile(t, 1, 1, 1, t0.Add(900*time.Second))
	x.srv.setOnReadTickets(func(req *layoutv1.GetReadTicketsRequest) (*layoutv1.GetReadTicketsResponse, error) {
		if now := x.clock.Load() - t0.Unix(); now >= 830 && now <= 870 {
			return nil, status.Error(codes.Unavailable, "layout restarting")
		}
		return x.answer(req.Position, 32, time.Unix(x.clock.Load()+900, 0), "renewed"), nil
	})
	for s := int64(800); s <= 900; s++ {
		x.clock.Store(t0.Unix() + s)
		before := len(x.srv.readTicketCalls())
		began := time.Now()
		if err := x.readChunk(0); err != nil {
			t.Fatalf("read at t0+%d: %v", s, err)
		}
		calls, sent := len(x.srv.readTicketCalls())-before, string(sentAt(x.units, 100))
		want, wantCalls := "t100@lookup", 0
		switch {
		case s >= 840 && s <= 870:
			wantCalls = 1
		case s == 871:
			want, wantCalls = "t100@renewed", 1
		case s > 871:
			want = "t100@renewed"
		}
		if calls != wantCalls || sent != want {
			t.Fatalf("read at t0+%d: %d GetReadTickets, sent %q; want %d, %q", s, calls, sent, wantCalls, want)
		}
		if took := time.Since(began); took > time.Second {
			t.Fatalf("read at t0+%d took %v, want no wait for the layout", s, took)
		}
	}
}
