package transfer

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// FileByHash answers a stored file's size, chunk size and every copy the
// layout lists, its chunk hashes checked against the hash asked for.
func TestFileByHash_AnswersTheFileAndItsCopies(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	c := newTestClient(t, conn, insecureOpts)
	data := mkData(3*64 + 10)
	m1, m2 := clientUpload(t, c, data), clientUpload(t, c, data)
	srv.serveFileByHash(m1, m2)
	hash, err := hex.DecodeString(m1.DataHash)
	if err != nil {
		t.Fatal(err)
	}

	f, err := c.FileByHash(context.Background(), hash, nil)
	if err != nil {
		t.Fatalf("FileByHash: %v", err)
	}
	if f.FileSize != int64(len(data)) || f.ChunkSize != 64 || !reflect.DeepEqual(f.FileIDs, []uint64{100, 101}) {
		t.Errorf("FileByHash = size %d, chunk size %d, copies %v; want %d, 64 and both copies", f.FileSize, f.ChunkSize, f.FileIDs, len(data))
	}
}

// A stored file answers its leaves, one per chunk in order, as a copy: a
// caller that changes them changes nothing FileByHash answered.
func TestFileByHash_AnswersItsLeavesAsACopy(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	c := newTestClient(t, conn, insecureOpts)
	data, _, hash := rangeFile(t, c, srv)
	f, err := c.FileByHash(context.Background(), hash, nil)
	if err != nil {
		t.Fatalf("FileByHash: %v", err)
	}
	leaves := f.Leaves()
	if len(leaves) != 6 {
		t.Fatalf("%d leaves, want one per chunk, 6", len(leaves))
	}
	for i, leaf := range leaves {
		if want := datahash.Leaf(data[i*64 : min((i+1)*64, len(data))]); leaf != want {
			t.Errorf("leaf %d = %x, want chunk %d's %x", i, leaf, i, want)
		}
	}
	leaves[0] = datahash.Hash{}
	if f.Leaves()[0] == (datahash.Hash{}) {
		t.Error("changing the leaves answered changed the file's")
	}
}

// rangeFile uploads a file of five 64-byte chunks and a 10-byte one through
// c, serves it by hash, and answers its bytes and data hash.
func rangeFile(t *testing.T, c *Client, srv *fakeLayout) ([]byte, stored, []byte) {
	t.Helper()
	data := mkData(5*64 + 10)
	m := clientUpload(t, c, data)
	srv.serveFileByHash(m)
	hash, err := hex.DecodeString(m.DataHash)
	if err != nil {
		t.Fatal(err)
	}
	return data, m, hash
}

// reads counts the Reads of each chunk's position on every unit.
func reads(m stored, units []*fakeUnit) []int {
	out := make([]int, len(m.positions))
	for i, pos := range m.positions {
		for _, u := range units {
			out[i] += u.countAt("Read", pos)
		}
	}
	return out
}

// readRange writes bytes [offset, offset+length) of the stored file with
// dataHash to w as a hot node reads them: FileByHash, then ReadRange.
func readRange(ctx context.Context, c *Client, dataHash []byte, offset, length int64, w io.Writer) error {
	f, err := c.FileByHash(ctx, dataHash, nil)
	if err != nil {
		return err
	}
	return c.ReadRange(ctx, f, offset, length, w)
}

// A range reads the chunks it covers and no other, each whole, and writes
// exactly its bytes: inside a chunk, a chunk at its edges, across an edge, to
// the file's short end, its last byte, and nothing at all.
func TestReadRange_ReadsTheChunksItCoversAndTrims(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	c := newTestClient(t, conn, insecureOpts)
	data, m, hash := rangeFile(t, c, srv)
	units := allUnits(s0, s1)

	for _, tc := range []struct {
		name           string
		offset, length int64
		chunks         []int
	}{
		{"inside a chunk", 70, 20, []int{1}},
		{"a chunk at its edges", 64, 64, []int{1}},
		{"across an edge", 60, 10, []int{0, 1}},
		{"from an edge to the end", 256, 74, []int{4, 5}},
		{"the last byte", 329, 1, []int{5}},
		{"the whole file", 0, 330, []int{0, 1, 2, 3, 4, 5}},
		{"nothing, at the end", 330, 0, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := reads(m, units)
			var got bytes.Buffer
			if err := readRange(context.Background(), c, hash, tc.offset, tc.length, &got); err != nil {
				t.Fatalf("read: %v", err)
			}
			if want := data[tc.offset : tc.offset+tc.length]; !bytes.Equal(got.Bytes(), want) {
				t.Fatalf("the read wrote %d bytes, want the range's %d", got.Len(), len(want))
			}
			after := reads(m, units)
			read := map[int]bool{}
			for _, i := range tc.chunks {
				read[i] = true
			}
			for i := range after {
				if n := after[i] - before[i]; (n > 0) != read[i] {
					t.Errorf("chunk %d was read %d times, want it read only if the range covers it", i, n)
				}
			}
		})
	}
}

// Each chunk a range covers is checked whole against its leaf: a byte
// outside the range, inside a covered chunk, differing on every replica fails
// the read. No byte of that chunk reaches the writer.
func TestReadRange_ChecksEveryChunkItCoversWhole(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	c := newTestClient(t, conn, insecureOpts)
	_, m, hash := rangeFile(t, c, srv)
	for _, u := range stripeOf(m.positions[1], s0, s1) {
		u.mu.Lock()
		u.store[m.positions[1]][0] ^= 0xff // file byte 64, outside the range below
		u.mu.Unlock()
	}

	var got bytes.Buffer
	err := readRange(context.Background(), c, hash, 70, 20, &got)
	var unavailable ErrChunkUnavailable
	if !errors.As(err, &unavailable) || unavailable.Index != 1 {
		t.Fatalf("read = %v, want chunk 1 unavailable", err)
	}
	if got.Len() != 0 {
		t.Errorf("%d bytes reached the writer, want none", got.Len())
	}
}

// A range not within the file is refused before any read.
func TestReadRange_ARangeOutsideTheFileIsNotSatisfiable(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	c := newTestClient(t, conn, insecureOpts)
	_, m, hash := rangeFile(t, c, srv)
	units := allUnits(s0, s1)
	before := reads(m, units)

	for _, r := range [][2]int64{{320, 11}, {-1, 5}, {0, 331}, {331, 0}, {10, -1}} {
		if err := readRange(context.Background(), c, hash, r[0], r[1], io.Discard); !errors.Is(err, ErrRangeNotSatisfiable) {
			t.Errorf("read(%d, %d) = %v, want ErrRangeNotSatisfiable", r[0], r[1], err)
		}
	}
	after := reads(m, units)
	for i := range after {
		if after[i] != before[i] {
			t.Errorf("chunk %d was read for a range outside the file", i)
		}
	}
}

// A hot node's reads look the file up by hash every time, never cached, and
// place it from the layout the Client holds: no GetLayout of their own.
func TestFileByHash_LooksTheFileUpEachTimeAndTheLayoutNever(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	c := newTestClient(t, conn, insecureOpts)
	_, _, hash := rangeFile(t, c, srv)
	layouts := srv.layoutCalls.Load()

	for range 2 {
		if err := readRange(context.Background(), c, hash, 0, 64, io.Discard); err != nil {
			t.Fatalf("read: %v", err)
		}
	}
	if got := srv.layoutCalls.Load(); got != layouts {
		t.Errorf("GetLayout calls = %d more, want none", got-layouts)
	}
	srv.mu.Lock()
	srv.byHash = nil // the file is deleted
	srv.mu.Unlock()
	if err := readRange(context.Background(), c, hash, 0, 64, io.Discard); err == nil {
		t.Error("a read of a deleted file succeeded: its lookup was cached")
	}
}

// ReadRange reads only a file FileByHash answered, whose chunk hashes cover
// its chunks: a hand-built FileInfo, or one whose chunk count was changed
// since, is refused before any read, as no chunk of it could be checked.
func TestReadRange_RefusesAFileWhoseLeavesDoNotCoverItsChunks(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	c := newTestClient(t, conn, insecureOpts)
	_, m, hash := rangeFile(t, c, srv)
	f, err := c.FileByHash(context.Background(), hash, nil)
	if err != nil {
		t.Fatalf("FileByHash: %v", err)
	}
	units := allUnits(s0, s1)
	before := reads(m, units)

	resized := f
	resized.ChunkSize = 32
	for name, fi := range map[string]FileInfo{
		"hand-built":         {DataHash: hash, FileSize: f.FileSize, ChunkSize: f.ChunkSize},
		"chunk size changed": resized,
	} {
		err := c.ReadRange(context.Background(), fi, 0, fi.FileSize, io.Discard)
		var unavailable ErrChunkUnavailable
		if err == nil || errors.As(err, &unavailable) || !strings.Contains(err.Error(), "not a file FileByHash answered") {
			t.Errorf("%s: ReadRange = %v, want it refused as not a file FileByHash answered", name, err)
		}
	}
	after := reads(m, units)
	for i := range after {
		if after[i] != before[i] {
			t.Errorf("chunk %d was read for a FileInfo FileByHash did not answer", i)
		}
	}
}

// A FileInfo whose chunk size was changed but whose chunk count was not reads
// chunks of other lengths than its sizes give them: the first is refused
// before any of its bytes reach w.
func TestReadRange_RefusesAChunkOfAnotherLength(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	c := newTestClient(t, conn, insecureOpts)
	_, _, hash := rangeFile(t, c, srv)
	f, err := c.FileByHash(context.Background(), hash, nil)
	if err != nil {
		t.Fatalf("FileByHash: %v", err)
	}
	f.ChunkSize = 65 // 330 bytes are still 6 chunks

	var out bytes.Buffer
	err = c.ReadRange(context.Background(), f, 65, 10, &out)
	if err == nil || !strings.Contains(err.Error(), "download chunk 1: length 64, want 65") {
		t.Fatalf("ReadRange = %v, want chunk 1's length refused", err)
	}
	if out.Len() != 0 {
		t.Errorf("ReadRange wrote %d bytes of a chunk of the wrong length", out.Len())
	}
}

// A lookup by hash names the label of the files it finds (LB-26).
func TestFileByHashSendsTheLabel(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	c := newTestClient(t, conn, insecureOpts)
	_, _, hash := rangeFile(t, c, srv)

	if _, err := c.FileByHash(context.Background(), hash, []byte("zg-kv")); err != nil {
		t.Fatalf("FileByHash: %v", err)
	}
	if reqs := srv.byHashRequests(); len(reqs) != 1 || string(reqs[0].GetLabel()) != "zg-kv" {
		t.Errorf("GetFileByHash requests = %v, want one naming label %q", reqs, "zg-kv")
	}
}

// listedFile stores a file of four 64-byte chunks in its reservation from
// position 100 and a 10-byte one moved to 205 on every unit, and answers it
// as an Available row a listing names, with the Client reading it and the
// fake layout. GetReadTickets answers both ranges' tickets for any position.
func listedFile(t *testing.T) (*Client, *fakeLayout, []*fakeUnit, ListedUpload, []byte) {
	t.Helper()
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	c := newTestClient(t, conn, insecureOpts)
	data := mkData(4*64 + 10)
	positions := []uint64{100, 101, 102, 103, 205}
	units := allUnits(s0, s1)
	for i, pos := range positions {
		for _, u := range units {
			u.mu.Lock()
			u.store[pos] = slices.Clone(data[i*64 : min((i+1)*64, len(data))])
			u.mu.Unlock()
		}
	}
	sum, err := datahash.Compute(bytes.NewReader(data), int64(len(data)), 64)
	if err != nil {
		t.Fatal(err)
	}
	expires := uint64(time.Now().Add(time.Hour).Unix())
	srv.setOnReadTickets(func(*layoutv1.GetReadTicketsRequest) (*layoutv1.GetReadTicketsResponse, error) {
		return &layoutv1.GetReadTicketsResponse{Tickets: []*layoutv1.ReadTicket{tk(100, 4, "t100", expires), tk(205, 1, "t205", expires)}}, nil
	})
	u := ListedUpload{FileID: 101, StartPos: 100, Available: true, FileSize: int64(len(data)), DataHash: sum.DataHash,
		ChunkHashes: sum.Leaves, Positions: positions}
	return c, srv, units, u, data
}

// A listed Available upload reads through ReadRange from its one copy, each
// chunk with the ticket GetReadTickets answered for its range: the bytes
// uploaded, every Read carrying its range's ticket.
func TestListedFileReadsThroughTickets(t *testing.T) {
	c, srv, units, u, data := listedFile(t)
	f, err := c.ListedFile(context.Background(), u)
	if err != nil {
		t.Fatalf("ListedFile: %v", err)
	}
	if f.FileSize != int64(len(data)) || f.ChunkSize != 64 || !reflect.DeepEqual(f.FileIDs, []uint64{101}) {
		t.Fatalf("ListedFile = size %d, chunk size %d, copies %v; want %d, 64, [101]", f.FileSize, f.ChunkSize, f.FileIDs, len(data))
	}
	var got bytes.Buffer
	if err := c.ReadRange(context.Background(), f, 0, f.FileSize, &got); err != nil || !bytes.Equal(got.Bytes(), data) {
		t.Fatalf("ReadRange = %d bytes, %v; want the upload's %d", got.Len(), err, len(data))
	}
	calls := srv.readTicketCalls()
	if len(calls) == 0 || calls[0].FileId != 101 || !bytes.Equal(calls[0].DataHash, u.DataHash[:]) {
		t.Fatalf("GetReadTickets calls = %v, want file 101 and its data hash", calls)
	}
	for _, pos := range u.Positions {
		want := "t100"
		if pos == 205 {
			want = "t205"
		}
		if sent := sentAt(units, pos); string(sent) != want {
			t.Errorf("position %d was read with %q, want %q", pos, sent, want)
		}
	}
}

// A row ListedFile cannot read as stored is refused before any read: a
// pending one, leaves that do not produce its data hash, a position list not
// one per chunk.
func TestListedFileRefusesARowItCannotRead(t *testing.T) {
	c, srv, _, u, _ := listedFile(t)
	for name, mut := range map[string]func(u *ListedUpload){
		"pending":   func(u *ListedUpload) { u.Available = false },
		"leaves":    func(u *ListedUpload) { u.ChunkHashes = u.ChunkHashes[1:] },
		"data hash": func(u *ListedUpload) { u.DataHash[0] ^= 1 },
		"positions": func(u *ListedUpload) { u.Positions = u.Positions[:4] },
	} {
		row := u
		row.ChunkHashes, row.Positions = slices.Clone(u.ChunkHashes), slices.Clone(u.Positions)
		mut(&row)
		if f, err := c.ListedFile(context.Background(), row); err == nil {
			t.Errorf("%s: ListedFile = %+v, want an error", name, f)
		}
	}
	if n := len(srv.readTicketCalls()); n != 0 {
		t.Errorf("%d GetReadTickets calls, want none", n)
	}
}
