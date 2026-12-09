package transfer

import (
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// paced makes every unit's Writes take delay, counted in g.
func paced(delay time.Duration, g *inFlight, stripes ...[3]*fakeUnit) {
	for _, stripe := range stripes {
		for _, u := range stripe {
			u.writeDelay, u.writes = delay, g
		}
	}
}

// An upload keeps UploadConcurrency chunks in flight, never more: each chunk
// still written head→tail, and each at its own position, in chunk order.
func TestWriteChunks_KeepsAWindowOfChunksInFlight(t *testing.T) {
	_, s0, s1 := newStripes()
	g := &inFlight{}
	paced(20*time.Millisecond, g, s0, s1)
	conn, _ := startClusterConn(t, 64, s0, s1)
	opts := insecureOpts
	opts.UploadConcurrency = 3
	c := newTestClient(t, conn, opts)
	data := mkData(12 * 64)

	up := Upload{FileID: 7, ChunkSize: 64, FileSize: int64(len(data))}
	w, err := c.WriteChunks(context.Background(), nil, up, 0, leavesOf(t, data, 64), bytes.NewReader(data))
	if err != nil {
		t.Fatalf("WriteChunks: %v", err)
	}
	if want := (Written{Stored: []ChunkRange{{0, 12}}}); !reflect.DeepEqual(w, want) {
		t.Fatalf("WriteChunks = %+v, want %+v: every chunk at its own position", w, want)
	}
	if most := g.most.Load(); most != 3 {
		t.Errorf("at most %d Writes were in flight, want the window of 3", most)
	}
	for pos := uint64(0); pos < 12; pos++ {
		stripe := stripeOf(pos, s0, s1)
		head, mid, tail := firstSeqAt(stripe[0], pos), firstSeqAt(stripe[1], pos), firstSeqAt(stripe[2], pos)
		if !(head < mid && mid < tail) {
			t.Errorf("pos %d was written head %d, mid %d, tail %d: not head→tail", pos, head, mid, tail)
		}
		if got, _ := stripe[2].stored(pos); !bytes.Equal(got, partOf(data, 64, int(pos), int(pos)+1)) {
			t.Errorf("pos %d does not hold chunk %d", pos, pos)
		}
	}
}

// firstSeqAt is the seq of u's first Write of pos, or -1.
func firstSeqAt(u *fakeUnit, pos uint64) int64 {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, c := range u.calls {
		if c.method == "Write" && c.pos == pos {
			return c.seq
		}
	}
	return -1
}

// A chunk failing hard mid-window starts no chunk after it, but the chunks
// already in flight finish: the part answers what committed, which is not a
// prefix of it, and every chunk that moved on the way.
func TestWriteChunks_AHardFailureMidWindowAnswersWhatCommitted(t *testing.T) {
	_, s0, s1 := newStripes()
	paced(20*time.Millisecond, &inFlight{}, s0, s1)
	conn, srv := startClusterConn(t, 64, s0, s1)
	srv.nextStart.Store(100)
	s1[0].mu.Lock()
	s1[0].store[1] = []byte("another upload's chunk") // chunk 1 fails: its position holds other bytes
	s1[0].mu.Unlock()
	s0[1].mu.Lock()
	s0[1].holes[2] = true // chunk 2's position is fenced: it moves
	s0[1].mu.Unlock()
	opts := insecureOpts
	opts.UploadConcurrency = 4
	c := newTestClient(t, conn, opts)
	data := mkData(6 * 64)

	up := Upload{FileID: 7, ChunkSize: 64, FileSize: int64(len(data))}
	w, err := c.WriteChunks(context.Background(), nil, up, 0, leavesOf(t, data, 64), bytes.NewReader(data))
	if err == nil || !strings.Contains(err.Error(), "corruption") {
		t.Fatalf("WriteChunks = %v, want chunk 1's corruption", err)
	}
	if want := (Written{Stored: []ChunkRange{{0, 1}, {2, 4}}, Moved: map[int]uint64{2: 100}}); !reflect.DeepEqual(w, want) {
		t.Errorf("WriteChunks = %+v, want %+v", w, want)
	}
	for _, u := range allUnits(s0, s1) {
		if n := u.countAt("Write", 4) + u.countAt("Write", 5); n != 0 {
			t.Errorf("a chunk after the failure started: %d Writes of positions 4 and 5", n)
		}
	}
}

// A part whose ctx ends, a server's deadline or drain, starts no chunk after
// it, and answers what committed before: every chunk it names is on its
// tail, and the error is ctx's.
func TestWriteChunks_APartWhoseCtxEndsAnswersWhatCommitted(t *testing.T) {
	_, s0, s1 := newStripes()
	paced(20*time.Millisecond, &inFlight{}, s0, s1)
	conn, _ := startClusterConn(t, 64, s0, s1)
	opts := insecureOpts
	opts.UploadConcurrency = 2
	c := newTestClient(t, conn, opts)
	data := mkData(12 * 64)

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	up := Upload{FileID: 7, ChunkSize: 64, FileSize: int64(len(data))}
	w, err := c.WriteChunks(ctx, nil, up, 0, leavesOf(t, data, 64), bytes.NewReader(data))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WriteChunks = %v, want the deadline", err)
	}
	committed := 0
	for _, r := range w.Stored {
		for i := r.From; i < r.To; i++ {
			committed++
			if got, ok := stripeOf(uint64(i), s0, s1)[2].stored(uint64(i)); !ok || !bytes.Equal(got, partOf(data, 64, i, i+1)) {
				t.Errorf("chunk %d is in Stored but not on its tail", i)
			}
		}
	}
	if committed == 0 || committed == 12 {
		t.Errorf("%d chunks committed by the deadline, want some but not all", committed)
	}
	time.Sleep(100 * time.Millisecond)
	for _, u := range allUnits(s0, s1) {
		if n := u.countAt("Write", 11); n != 0 {
			t.Errorf("chunk 11 was written after the deadline")
		}
	}
}

// heldReader is r, held back until release returns: a slow body.
type heldReader struct {
	release func()
	once    sync.Once
	r       io.Reader
}

func (h *heldReader) Read(p []byte) (int, error) {
	h.once.Do(h.release)
	return h.r.Read(p)
}

// A chunk failing while the part waits on a slow body starts no chunk after
// it: the chunk whose bytes arrive after the failure is not written.
func TestWriteChunks_AFailureWhileAReadBlocksStartsNoChunkAfterIt(t *testing.T) {
	_, s0, s1 := newStripes()
	s0[0].mu.Lock()
	s0[0].store[0] = []byte("another upload's chunk") // chunk 0 fails: its position holds other bytes
	s0[0].mu.Unlock()
	conn, _ := startClusterConn(t, 64, s0, s1)
	c := newTestClient(t, conn, insecureOpts)
	data := mkData(2 * 64)
	body := io.MultiReader(bytes.NewReader(partOf(data, 64, 0, 1)), &heldReader{r: bytes.NewReader(partOf(data, 64, 1, 2)), release: func() {
		// Chunk 1 arrives once chunk 0 has read its position back, and failed.
		waitFor(t, "chunk 0 to read its position back", func() bool { return s0[0].countAt("Read", 0) > 0 })
		time.Sleep(100 * time.Millisecond)
	}})

	up := Upload{FileID: 7, ChunkSize: 64, FileSize: int64(len(data))}
	w, err := c.WriteChunks(context.Background(), nil, up, 0, leavesOf(t, data, 64), body)
	if err == nil || !strings.Contains(err.Error(), "corruption") {
		t.Fatalf("WriteChunks = %v, want chunk 0's corruption", err)
	}
	if w.Stored != nil {
		t.Errorf("stored = %v, want nothing", w.Stored)
	}
	for _, u := range allUnits(s0, s1) {
		if n := u.countAt("Write", 1); n != 0 {
			t.Errorf("chunk 1, read after chunk 0 failed, was written %d times", n)
		}
	}
}

// A node that refuses for want of room costs the chunks it refuses its
// stripe, not their attempts, however many of the window it refuses at once:
// re-tokens are taken in turn, so a chunk's fresh positions are consecutive
// and walk the stripes, as with one chunk in flight.
func TestWriteChunks_ChunksAFullNodeRefusesLeaveItsStripeOnTheirNextReToken(t *testing.T) {
	_, s0, s1 := newStripes()
	s1[2].alwaysFull = true // the tail of every odd position's stripe
	conn, srv := startClusterConn(t, 64, s0, s1)
	var next atomic.Uint64
	next.Store(1000)
	var now, most atomic.Int64
	srv.setOnNextTokens(func(req *layoutv1.NextTokensRequest) (*layoutv1.NextTokensResponse, error) {
		n := now.Add(1)
		defer now.Add(-1)
		for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
		}
		time.Sleep(20 * time.Millisecond) // a layout's round trip: the window's other refusals come within it
		pos := next.Add(uint64(req.Count)) - uint64(req.Count)
		return &layoutv1.NextTokensResponse{StartPos: pos, Epoch: 7, WriteCapability: fakeCap(pos, uint64(req.Count))}, nil
	})
	opts := insecureOpts
	opts.UploadConcurrency = 4
	c := newTestClient(t, conn, opts)
	data := mkData(8 * 64)

	up := Upload{FileID: 7, ChunkSize: 64, FileSize: int64(len(data))}
	w, err := c.WriteChunks(context.Background(), nil, up, 0, leavesOf(t, data, 64), bytes.NewReader(data))
	if err != nil {
		t.Fatalf("WriteChunks: %v", err)
	}
	if len(w.Moved) != 4 {
		t.Fatalf("moved = %v, want the 4 chunks of odd positions", w.Moved)
	}
	for chunk, pos := range w.Moved {
		if pos%2 == 1 {
			t.Errorf("chunk %d landed at pos %d, on the full node's stripe", chunk, pos)
		}
	}
	if m := most.Load(); m != 1 {
		t.Errorf("%d re-tokens were under way at once, want 1: a chunk's fresh positions must be consecutive", m)
	}
	if n := srv.tokenCalls.Load(); n > 8 {
		t.Errorf("re-tokens = %d, want at most 2 for each of the 4 refused chunks", n)
	}
}
