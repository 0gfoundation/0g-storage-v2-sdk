package transfer

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"

	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// newTestClient returns a Client over conn with opts, closed on cleanup.
func newTestClient(t testing.TB, conn grpc.ClientConnInterface, opts Options) *Client {
	t.Helper()
	c, err := NewClient(conn, opts)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// clientUpload uploads data through c, failing the test on an error.
func clientUpload(t *testing.T, c *Client, data []byte) stored {
	t.Helper()
	_, m, positions, err := c.upload(context.Background(), testUser, As{}, bytes.NewReader(data), int64(len(data)), nil)
	if err != nil {
		t.Fatalf("UploadFile: %v", err)
	}
	return stored{Manifest: m, positions: positions}
}

// readWhole serves m's one copy by hash and reads it whole through
// FileByHash and ReadRange, as a hot node does; it fails t unless the bytes
// are data.
func readWhole(t *testing.T, c *Client, srv *fakeLayout, m stored, data []byte) {
	t.Helper()
	srv.serveFileByHash(m)
	hash, err := hex.DecodeString(m.DataHash)
	if err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	if err := readRange(context.Background(), c, hash, 0, m.FileSize, &got); err != nil {
		t.Fatalf("read back: %v", err)
	}
	if !bytes.Equal(got.Bytes(), data) {
		t.Fatal("the read returned other bytes than were uploaded")
	}
}

// Files sent through one Client share its node connections: two uploads and
// their two reads dial each node once, where each package-level upload, a
// Client of its own, dials every node it touches again.
func TestClient_FilesShareTheNodeConnections(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	c := newTestClient(t, conn, insecureOpts)

	files := [][]byte{mkData(3 * 64), mkData(2*64 + 7)} // both span both stripes
	var ms []stored
	for _, data := range files {
		ms = append(ms, clientUpload(t, c, data))
	}
	for i, m := range ms {
		readWhole(t, c, srv, m, files[i])
	}
	for i, u := range allUnits(s0, s1) {
		if got := u.dials.Load(); got != 1 {
			t.Errorf("unit %d was dialed %d times for two files and their reads, want once", i, got)
		}
	}

	for _, data := range files {
		if _, err := uploadForTest(context.Background(), conn, bytes.NewReader(data), int64(len(data)), insecureOpts); err != nil {
			t.Fatalf("package-level UploadFile: %v", err)
		}
	}
	for i, u := range allUnits(s0, s1) {
		if got := u.dials.Load(); got != 3 {
			t.Errorf("unit %d: %d dials after two package-level uploads, want 1+2", i, got)
		}
	}
}

// A Client's connection left idle for IdleConnTimeout is closed, and the next
// file dials it again without its caller noticing. How often is left to the
// clock: a pause past the timeout between two RPCs, which a loaded machine
// makes even inside one file, idles a connection there too.
func TestClient_AFileAfterTheIdleCloseRedials(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	opts := insecureOpts
	opts.IdleConnTimeout = 50 * time.Millisecond
	c := newTestClient(t, conn, opts)

	clientUpload(t, c, mkData(3*64))
	units := allUnits(s0, s1)
	waitFor(t, "every idle connection to close", func() bool {
		for _, u := range units {
			if u.open.Load() != 0 {
				return false
			}
		}
		return true
	})
	idled := make([]int64, len(units))
	for i, u := range units {
		idled[i] = u.dials.Load()
	}
	data := mkData(4 * 64) // spans both stripes: it writes to every unit
	readWhole(t, c, srv, clientUpload(t, c, data), data)
	for i, u := range units {
		if got := u.dials.Load(); got <= idled[i] {
			t.Errorf("unit %d: %d dials, none since its idle close; want the next file to dial it again", i, got)
		}
	}
}

// Concurrent uploads of different users through one Client keep to their own
// capabilities: every write carries the one its own file was issued, which
// names that file's user, and every file reads back. Under -race this also
// proves the shared pool race-free.
func TestClient_ConcurrentUploadsKeepTheirOwnCapabilities(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	var mu sync.Mutex
	issued := make(map[uint64]string) // position -> the capability issued for it
	srv.setOnSubmit(func(req *layoutv1.SubmitUploadRequest) (*layoutv1.SubmitUploadResponse, error) {
		resp, err := srv.allocate(req)
		if err != nil {
			return nil, err
		}
		resp.WriteCapability = append([]byte(req.User+"/"), resp.WriteCapability...)
		n, _ := NumChunks(req.FileSize, 64)
		mu.Lock()
		defer mu.Unlock()
		for i := range uint64(n) {
			issued[resp.StartPos+i] = string(resp.WriteCapability)
		}
		return resp, nil
	})
	// The fake's probe knows only the latest submission's hashes; the
	// downloads below check every file's bytes instead.
	srv.setOnComplete(func(*layoutv1.CompleteUploadRequest) (*layoutv1.CompleteUploadResponse, error) {
		return &layoutv1.CompleteUploadResponse{Status: layoutv1.FileStatus_FILE_STATUS_AVAILABLE}, nil
	})
	c := newTestClient(t, conn, insecureOpts)

	const files = 8
	data, ms, errs := make([][]byte, files), make([]stored, files), make([]error, files)
	var wg sync.WaitGroup
	for i := range files {
		data[i] = bytes.Repeat([]byte{byte(i + 1)}, 3*64+i)
		user := fmt.Sprintf("0x%040x", 0xa0+i)
		wg.Go(func() {
			_, ms[i].Manifest, ms[i].positions, errs[i] = c.upload(context.Background(), user, As{}, bytes.NewReader(data[i]), int64(len(data[i])), nil)
		})
	}
	wg.Wait()
	for i := range files {
		if errs[i] != nil {
			t.Fatalf("upload %d: %v", i, errs[i])
		}
		readWhole(t, c, srv, ms[i], data[i])
	}
	for i, u := range allUnits(s0, s1) {
		u.mu.Lock()
		for pos, got := range u.caps {
			if got != issued[pos] {
				t.Errorf("unit %d: the write of pos %d carried %q, want its file's %q", i, pos, got, issued[pos])
			}
		}
		u.mu.Unlock()
	}
}

// A file's capabilities go with it: once its upload is done the Client holds
// none of them, so they do not pile up over a Client's files, and no later
// file finds one to carry.
func TestClient_KeepsNoCapabilityOnceAFileIsDone(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, _ := startClusterConn(t, 64, s0, s1)
	c := newTestClient(t, conn, insecureOpts)
	var positions []uint64
	for i := range 4 {
		positions = append(positions, clientUpload(t, c, mkData(3*64+i)).positions...)
	}
	for _, pos := range positions {
		head := [2]*fakeUnit{s0[0], s1[0]}[pos%2]
		head.mu.Lock()
		carried := head.caps[pos]
		head.mu.Unlock()
		if carried == "" {
			t.Fatalf("the write of pos %d carried no capability: the files were granted none", pos)
		}
	}
	later := c.pool.op(64)
	for _, pos := range positions {
		if got := later.capability(pos); got != nil {
			t.Errorf("after its file was done the Client still holds %q for pos %d", got, pos)
		}
	}
}

// A Client's uploads follow a replacement: the next one reads the new layout,
// closes the replaced provider's connection, writes to the provider that took
// its slot, and keeps every other connection.
func TestClient_AnUploadAfterAReplacementMovesToTheNewNode(t *testing.T) {
	clk, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	c := newTestClient(t, conn, insecureOpts)
	clientUpload(t, c, mkData(3*64))

	replacement := newFakeUnit(clk)
	srv.replaceNode(0, 1, replacement, startFake(t, replacement))
	data := mkData(4 * 64)
	m := clientUpload(t, c, data)
	waitFor(t, "the replaced provider's connection to close", func() bool { return s0[1].open.Load() == 0 })
	for _, pos := range m.positions {
		if _, ok := replacement.stored(pos); pos%2 == 0 && !ok {
			t.Errorf("stripe 0's pos %d is not on the replacement", pos)
		}
	}
	if got := replacement.dials.Load(); got != 1 {
		t.Errorf("the replacement was dialed %d times, want once", got)
	}
	for i, u := range allUnits(s0, s1) {
		if got := u.dials.Load(); u != s0[1] && got != 1 {
			t.Errorf("unit %d was dialed %d times, want its one connection kept", i, got)
		}
	}
	readWhole(t, c, srv, m, data)
}

// A closed Client fails every operation at once, before any RPC: an upload
// submits no file, which would sit PENDING on the user's allowance, and
// re-tokens nothing; neither read asks the layout or dials a node.
func TestClient_AClosedClientFailsAtOnce(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	c := newTestClient(t, conn, insecureOpts)
	data := mkData(3 * 64)
	m := clientUpload(t, c, data)
	srv.serveFileByHash(m)
	hash, err := hex.DecodeString(m.DataHash)
	if err != nil {
		t.Fatal(err)
	}
	f, err := c.FileByHash(context.Background(), hash, nil)
	if err != nil {
		t.Fatal(err)
	}
	units := allUnits(s0, s1)
	dials := make([]int64, len(units))
	for i, u := range units {
		dials[i] = u.dials.Load()
	}
	submits, layouts := srv.submitCallCount(), srv.layoutCalls.Load()
	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	ctx := context.Background()
	_, _, uerr := c.UploadFile(ctx, testUser, bytes.NewReader(data), int64(len(data)))
	_, ferr := c.FileByHash(ctx, hash, nil)
	for op, err := range map[string]error{
		"UploadFile": uerr,
		"FileByHash": ferr,
		"ReadRange":  c.ReadRange(ctx, f, 0, f.FileSize, io.Discard),
	} {
		if !errors.Is(err, errClientClosed) {
			t.Errorf("%s on a closed Client = %v, want %q", op, err, errClientClosed)
		}
	}
	if got := srv.submitCallCount(); got != submits {
		t.Errorf("a closed Client submitted %d files", got-submits)
	}
	if got := srv.tokenCalls.Load(); got != 0 {
		t.Errorf("a closed Client asked for positions %d times", got)
	}
	if got := srv.layoutCalls.Load(); got != layouts {
		t.Errorf("a closed Client asked for the layout %d times", got-layouts)
	}
	for i, u := range units {
		if got := u.dials.Load(); got != dials[i] {
			t.Errorf("a closed Client dialed unit %d", i)
		}
	}
}

// A chunk whose Client is closed under it fails at once, with the closed
// Client named: no fresh position can be written over it, so it re-tokens
// nothing.
func TestClient_AChunkClosedUnderItReTokensNothing(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	c := newTestClient(t, conn, insecureOpts)
	p := c.pool.op(64)
	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	_, err := uploadChunk(context.Background(), c.pc, p, c.resolver(), 1, 0, 0, mkData(64))
	if !errors.Is(err, errClientClosed) {
		t.Errorf("uploadChunk on a closed Client = %v, want %q", err, errClientClosed)
	}
	if got := srv.tokenCalls.Load(); got != 0 {
		t.Errorf("the chunk re-tokened %d times on a closed Client, want none", got)
	}
}
