package relayclient

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/internal/relayfake"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
)

// uploaded is data uploaded through f, and its data hash.
func uploaded(t *testing.T, f *relayfake.Relayer, data []byte) []byte {
	t.Helper()
	_, m, err := client(t, f.URL()).UploadFile(context.Background(), bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	h, _ := hex.DecodeString(m.DataHash)
	return h
}

// failingWriter takes n bytes, then fails every write with err.
type failingWriter struct {
	n   int
	err error
}

func (w *failingWriter) Write(p []byte) (int, error) {
	take := min(len(p), w.n)
	w.n -= take
	if take < len(p) {
		return take, w.err
	}
	return take, nil
}

// hotRead opens the file with hash on c's hot nodes and writes it whole to w.
func hotRead(ctx context.Context, c *Client, hash []byte, w *bytes.Buffer) error {
	file, err := c.Hot().Open(ctx, hash)
	if err != nil {
		return err
	}
	return file.ReadRange(ctx, 0, file.Size(), w)
}

// A hot download cut after its last byte, before a chunked answer's end, has
// brought the whole file: nothing is asked for after it.
func TestHotStreamWholeWhenCutAfterItsLastByte(t *testing.T) {
	data := []byte("the quick brown fox jumps over")
	f, h := hotFake(t, data, 7)
	f.OnHotGet = func(*relayfake.Upload, uint64) *relayfake.DownloadPlan {
		return &relayfake.DownloadPlan{Chunked: true, CutLast: true}
	}
	var out bytes.Buffer
	if err := hotRead(context.Background(), client(t, f.URL()), h, &out); err != nil || !bytes.Equal(out.Bytes(), data) {
		t.Fatalf("read = %q, %v; want the file whole", out.Bytes(), err)
	}
	if got := f.Asked(); len(got) != 1 {
		t.Fatalf("asked %+v; want the one GET", got)
	}
}

// A hot download silent for Options.BodyIdle is given up on and resumed on
// the same node, as a cut one is, long before a stalled node would let it
// go.
func TestHotStreamResumesAStalledStream(t *testing.T) {
	data := []byte("the quick brown fox jumps over")
	f, h := hotFake(t, data, 7)
	n := 0
	f.OnHotGet = func(*relayfake.Upload, uint64) *relayfake.DownloadPlan {
		if n++; n == 1 {
			return &relayfake.DownloadPlan{CutAt: 7, Stall: true}
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	start := time.Now()
	var out bytes.Buffer
	err := hotRead(ctx, client(t, f.URL(), func(o *Options) { o.BodyIdle = 200 * time.Millisecond }), h, &out)
	if took := time.Since(start); err != nil || !bytes.Equal(out.Bytes(), data) || took > 3*time.Second {
		t.Fatalf("read = %q, %v after %v; want the file whole, resumed once silent 200 ms", out.Bytes(), err, took)
	}
	etag := `"` + hex.EncodeToString(h) + `"`
	if got := f.Asked(); len(got) != 2 || got[1] != (relayfake.Asked{Provider: 7, Range: "bytes=7-", IfMatch: etag}) {
		t.Fatalf("asked %+v; want a resume on node 7 from byte 7", got)
	}
}

// A hot download is never read past the file: an answer declaring more
// bytes than the rest of it is refused before it is read, even when it sends
// only the rest, and one without a length fails once it runs past the file.
// None is resumed, nor asked of another node.
func TestHotStreamNotReadPastTheFile(t *testing.T) {
	data := []byte("the quick brown fox jumps over")
	f, h := hotFake(t, data, 7, 8)
	for name, plan := range map[string]*relayfake.DownloadPlan{
		"declared":                          {Extra: bytes.Repeat([]byte("x"), 1<<20)},
		"undeclared":                        {Extra: bytes.Repeat([]byte("x"), 1<<20), Chunked: true},
		"declaring a byte the stream lacks": {Overstate: 1},
	} {
		f.OnHotGet = func(*relayfake.Upload, uint64) *relayfake.DownloadPlan { return plan }
		before := len(f.Asked())
		var out bytes.Buffer
		err := hotRead(context.Background(), client(t, f.URL()), h, &out)
		if err == nil || out.Len() > len(data)+1 || len(f.Asked()) != before+1 {
			t.Errorf("%s: read = %v, %d bytes written, %d GETs; want it failed once, at most a byte past the file's %d",
				name, err, out.Len(), len(f.Asked())-before, len(data))
		}
	}
}

// A hot download whose own writer fails, as a full disk under the CLI's
// temporary file does, ends at once with that failure: it is no cut stream,
// and asking a node again could not mend it.
func TestHotStreamEndsWhenItsWriterFails(t *testing.T) {
	data := []byte("the quick brown fox jumps over")
	f, h := hotFake(t, data, 7, 8)
	full := errors.New("no space left on device")
	file, err := client(t, f.URL()).Hot().Open(context.Background(), h)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.ReadRange(context.Background(), 0, file.Size(), &failingWriter{n: 10, err: full}); !errors.Is(err, full) || len(f.Asked()) != 1 {
		t.Fatalf("read = %v after %d GETs; want the writer's failure after one", err, len(f.Asked()))
	}
	if got := len(f.TicketAsks()); got != 1 {
		t.Fatalf("%d ticket requests; want the one", got)
	}
}

// A range of a hot file not within it is transfer.ErrRangeNotSatisfiable,
// before anything is asked of a node.
func TestHotRangePastTheFileRefusedBeforeAnyGet(t *testing.T) {
	data := []byte("the quick brown fox jumps over")
	f, h := hotFake(t, data, 7)
	file, err := client(t, f.URL()).Hot().Open(context.Background(), h)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.ReadRange(context.Background(), 20, 11, &bytes.Buffer{}); !errors.Is(err, transfer.ErrRangeNotSatisfiable) || len(f.Asked()) != 0 {
		t.Fatalf("ReadRange past the file = %v after %d GETs; want ErrRangeNotSatisfiable, none sent", err, len(f.Asked()))
	}
}

// An anonymous reader's whole download is checked against the data hash as
// a keyed one's is: a hot node sending other bytes fails it, naming the
// hot nodes.
func TestAnonymousHotDownloadChecksTheWholeFile(t *testing.T) {
	f := relayfake.New(t)
	f.ChunkSize = 4096
	f.AddHotNode(t, 7)
	h := uploaded(t, f, data(1<<20, 5))
	f.Corrupt = true
	err := hotRead(context.Background(), keyless(t, f.URL()), h, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "the hot nodes sent") || !strings.Contains(err.Error(), "hashing to") {
		t.Fatalf("read of other bytes = %v; want the hot nodes named sending bytes hashing to another hash", err)
	}
	for _, a := range f.TicketAsks() {
		if !a.Anonymous {
			t.Fatalf("ask %+v; want every ask anonymous", a)
		}
	}
}

// An anonymous reader's asks carry only what it holds: no X-0G-* header,
// its grant and owner in the body; an object read under a ReadObject grant
// asks for the list with the grant alone and for each piece with the
// grant and the list, a renewal after a node fails keeping both and
// avoiding the node.
func TestAnonymousAsksCarryOnlyWhatTheReaderHas(t *testing.T) {
	f := relayfake.New(t)
	f.AddHotNode(t, 7)
	f.AddHotNode(t, 8)
	b := data(150, 3)
	o, err := transfer.UploadObject(context.Background(), client(t, f.URL()), bytes.NewReader(b), int64(len(b)), 64)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	signed := 0
	f.OnRequest = func(r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("X-0G-Signature") != "" || r.Header.Get("X-0G-Signed-At") != "" {
			signed++
		}
	}
	failed := false
	f.OnHotGet = func(u *relayfake.Upload, p uint64) *relayfake.DownloadPlan {
		if u.FileID == 2 && p == 7 && !failed {
			failed = true
			return &relayfake.DownloadPlan{Refuse: &relayfake.Refusal{Status: 503, Code: "Unavailable", Reason: "AT_CAPACITY"}}
		}
		return nil
	}
	owner := "22222222-3333-4444-8555-666666666666"
	before := len(f.TicketAsks())
	var out bytes.Buffer
	if err := transfer.DownloadObject(context.Background(), keyless(t, f.URL()).HotWith(Access{Grant: grantG, Owner: owner}), o.ID, 0, int64(len(b)), &out); err != nil || !bytes.Equal(out.Bytes(), b) {
		t.Fatalf("anonymous DownloadObject = %d bytes, %v", out.Len(), err)
	}
	mu.Lock()
	defer mu.Unlock()
	asks := f.TicketAsks()[before:]
	if signed != 0 || len(asks) != 5 {
		t.Fatalf("%d signed requests, %d asks; want none signed, 5 asks: the list's, each piece's and a renewal", signed, len(asks))
	}
	for i, a := range asks {
		if !a.Anonymous || a.Grant != grantG || a.Owner != owner || (i == 0) != (a.ObjectList == nil) {
			t.Errorf("ask %d: anonymous %t, grant %t, owner %q, list %d bytes; want anonymous, the grant and owner, a list for pieces alone",
				i, a.Anonymous, a.Grant == grantG, a.Owner, len(a.ObjectList))
		}
	}
	if !slices.Equal(asks[2].Avoid, []uint64{7}) || !bytes.Equal(asks[2].ObjectList, asks[1].ObjectList) {
		t.Errorf("the renewal %+v; want it avoiding node 7 with the same list", asks[2])
	}
}
