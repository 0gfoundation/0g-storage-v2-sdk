package transfer

import (
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"

	"google.golang.org/protobuf/proto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// runs turns a part's per-chunk outcomes into the ascending half-open ranges
// a part answers, numbered from the part's first chunk.
func TestRuns(t *testing.T) {
	for _, tc := range []struct {
		from int
		set  []bool
		want []ChunkRange
	}{
		{0, nil, nil},
		{3, []bool{false, false}, nil},
		{0, []bool{true, true, true}, []ChunkRange{{0, 3}}},
		{5, []bool{true, false, true, true, false}, []ChunkRange{{5, 6}, {7, 9}}},
		{2, []bool{false, true}, []ChunkRange{{3, 4}}},
	} {
		if got := runs(tc.from, tc.set); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("runs(%d, %v) = %v, want %v", tc.from, tc.set, got, tc.want)
		}
	}
}

// partOf returns the chunks [from, to) of data, cut at chunkSize.
func partOf(data []byte, chunkSize int64, from, to int) []byte {
	return data[int64(from)*chunkSize : min(int64(to)*chunkSize, int64(len(data)))]
}

// leavesOf hashes data at chunkSize, failing the test on an error.
func leavesOf(t *testing.T, data []byte, chunkSize int64) []datahash.Hash {
	t.Helper()
	sum, err := datahash.Compute(bytes.NewReader(data), int64(len(data)), chunkSize)
	if err != nil {
		t.Fatal(err)
	}
	return sum.Leaves
}

// testAuth is a relayer's authorization, opaque to the client: it rides on
// the layout calls a step makes.
func testAuth(signedAt uint64) *layoutv1.RelayAuthorization {
	return &layoutv1.RelayAuthorization{DataHash: make([]byte, 32), FileSize: 1, SignedAt: signedAt, Signature: make([]byte, 65)}
}

// A part is written by a process that did not begin the upload: from the
// file id, start, chunk size, size and permission alone, its chunks land at
// their reservation positions under that permission, and only they are
// written.
func TestWriteChunks_WritesAPartFromWhatAClientCarries(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, _ := startClusterConn(t, 64, s0, s1)
	c := newTestClient(t, conn, insecureOpts)
	data := mkData(5*64 + 10)
	up := Upload{FileID: 7, StartPos: 10, ChunkSize: 64, FileSize: int64(len(data)), Capability: fakeCap(10, 6)}

	w, err := c.WriteChunks(context.Background(), nil, up, 2, leavesOf(t, data, 64), bytes.NewReader(partOf(data, 64, 2, 4)))
	if err != nil {
		t.Fatalf("WriteChunks: %v", err)
	}
	if want := (Written{Stored: []ChunkRange{{2, 4}}}); !reflect.DeepEqual(w, want) {
		t.Fatalf("WriteChunks = %+v, want %+v", w, want)
	}
	for _, u := range allUnits(s0, s1) {
		u.mu.Lock()
		for pos, carried := range u.caps {
			if pos != 12 && pos != 13 {
				t.Errorf("pos %d was written; the part is chunks 2 and 3, at 12 and 13", pos)
			} else if carried != string(up.Capability) {
				t.Errorf("the write of pos %d carried %q, want the upload's permission", pos, carried)
			}
		}
		u.mu.Unlock()
	}
	for i, pos := range []uint64{12, 13} {
		if got, ok := stripeOf(pos, s0, s1)[2].stored(pos); !ok || !bytes.Equal(got, partOf(data, 64, 2+i, 3+i)) {
			t.Errorf("chunk %d is not at pos %d", 2+i, pos)
		}
	}
}

// A part may end at the file's end inside a chunk, its short last chunk; it
// may not end before the file's end inside a chunk, the last one included,
// hold bytes past the file's end, or start past it. Each is refused, and
// nothing from the refused chunk on is written.
func TestWriteChunks_APartIsWholeChunksOfTheFile(t *testing.T) {
	data := mkData(3*64 + 10)
	for _, tc := range []struct {
		name   string
		from   int
		part   []byte
		stored []ChunkRange
		err    error
		says   string
	}{
		{"the file's short last chunk", 2, partOf(data, 64, 2, 4), []ChunkRange{{2, 4}}, nil, ""},
		{"ending inside a chunk", 1, partOf(data, 64, 1, 3)[:100], []ChunkRange{{1, 2}}, ErrPartMisaligned, "inside chunk 2, before the file's end"},
		{"ending inside the last chunk", 3, partOf(data, 64, 3, 4)[:5], nil, ErrPartMisaligned, "inside chunk 3, before the file's end"},
		{"bytes past the end", 3, append(partOf(data, 64, 3, 4), 0), []ChunkRange{{3, 4}}, ErrPartMisaligned, ""},
		{"starting past the end", 5, nil, nil, ErrPartMisaligned, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, s0, s1 := newStripes()
			conn, _ := startClusterConn(t, 64, s0, s1)
			c := newTestClient(t, conn, insecureOpts)
			up := Upload{FileID: 7, StartPos: 0, ChunkSize: 64, FileSize: int64(len(data))}
			w, err := c.WriteChunks(context.Background(), nil, up, tc.from, leavesOf(t, data, 64), bytes.NewReader(tc.part))
			if !errors.Is(err, tc.err) || (tc.err == nil) != (err == nil) {
				t.Fatalf("WriteChunks = %v, want %v", err, tc.err)
			}
			if tc.says != "" && !strings.Contains(err.Error(), tc.says) {
				t.Errorf("WriteChunks = %v, want it to say %q", err, tc.says)
			}
			if !reflect.DeepEqual(w.Stored, tc.stored) {
				t.Errorf("stored = %v, want %v", w.Stored, tc.stored)
			}
			for _, u := range allUnits(s0, s1) {
				if n := u.count("Write"); n > 0 && tc.stored == nil {
					t.Errorf("a unit got %d Writes for a part refused before its first chunk", n)
				}
			}
		})
	}
}

// A reader that fails ends the part with ErrPartRead wrapping its own error,
// not a misaligned part's, so a caller tells a body that failed from a node
// that did: net/http's body returns io.ErrUnexpectedEOF when its connection
// ends before Content-Length, at a chunk's edge, inside a chunk or with a
// chunk's last bytes; a body idle past the server's deadline fails as the
// server says. The whole chunks read before the chunk it failed in are
// written, and nothing from that chunk on.
func TestWriteChunks_AReaderThatFailsEndsThePartWithItsError(t *testing.T) {
	data := mkData(4*64 + 10)
	errIdle := errors.New("the body sent nothing for body_idle_secs")
	cut := func(part []byte, err error) io.Reader {
		return io.MultiReader(bytes.NewReader(part), iotest.ErrReader(err))
	}
	for _, tc := range []struct {
		name   string
		from   int
		r      io.Reader
		err    error
		stored []ChunkRange
	}{
		{"cut at a chunk's edge", 0, cut(partOf(data, 64, 0, 2), io.ErrUnexpectedEOF), io.ErrUnexpectedEOF, []ChunkRange{{0, 2}}},
		{"cut inside a chunk", 0, cut(partOf(data, 64, 0, 3)[:2*64+10], io.ErrUnexpectedEOF), io.ErrUnexpectedEOF, []ChunkRange{{0, 2}}},
		{"cut with a chunk's last bytes", 0, iotest.DataErrReader(cut(partOf(data, 64, 0, 3), io.ErrUnexpectedEOF)), io.ErrUnexpectedEOF, []ChunkRange{{0, 2}}},
		{"idle after two chunks", 1, cut(partOf(data, 64, 1, 3), errIdle), errIdle, []ChunkRange{{1, 3}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, s0, s1 := newStripes()
			conn, _ := startClusterConn(t, 64, s0, s1)
			c := newTestClient(t, conn, insecureOpts)
			up := Upload{FileID: 7, StartPos: 0, ChunkSize: 64, FileSize: int64(len(data))}

			w, err := c.WriteChunks(context.Background(), nil, up, tc.from, leavesOf(t, data, 64), tc.r)
			if !errors.Is(err, tc.err) || !errors.Is(err, ErrPartRead) || errors.Is(err, ErrPartMisaligned) {
				t.Fatalf("WriteChunks = %v, want ErrPartRead wrapping the reader's error, not a misaligned part", err)
			}
			if !reflect.DeepEqual(w.Stored, tc.stored) {
				t.Errorf("stored = %v, want %v", w.Stored, tc.stored)
			}
			next := uint64(tc.stored[0].To)
			for _, u := range allUnits(s0, s1) {
				if n := u.countAt("Write", next); n != 0 {
					t.Errorf("chunk %d, which the reader failed in, was written %d times", next, n)
				}
			}
		})
	}
}

// Each chunk is checked against its leaf before it is written: one that does
// not hash to it ends the part with its index, its bytes on no node. A part
// streams, so the chunks before it are committed, and the part answers them
// and where one moved, as on any failure: a relayer's 409 CHUNK_MISMATCH
// carries stored and moved.
func TestWriteChunks_AChunkNotItsLeafIsWrittenNowhere(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	srv.nextStart.Store(100)
	s1[1].mu.Lock()
	s1[1].holes[1] = true // position 1 is fenced: chunk 1 moves
	s1[1].mu.Unlock()
	c := newTestClient(t, conn, insecureOpts)
	data := mkData(4 * 64)
	part := append([]byte(nil), partOf(data, 64, 0, 4)...)
	part[2*64+5] ^= 0xff // chunk 2 is not the file's

	up := Upload{FileID: 7, StartPos: 0, ChunkSize: 64, FileSize: int64(len(data))}
	w, err := c.WriteChunks(context.Background(), nil, up, 0, leavesOf(t, data, 64), bytes.NewReader(part))
	var mismatch ErrChunkMismatch
	if !errors.As(err, &mismatch) || mismatch.Index != 2 {
		t.Fatalf("WriteChunks = %v, want chunk 2's mismatch", err)
	}
	if want := (Written{Stored: []ChunkRange{{0, 2}}, Moved: map[int]uint64{1: 100}}); !reflect.DeepEqual(w, want) {
		t.Errorf("WriteChunks = %+v, want %+v", w, want)
	}
	for _, u := range allUnits(s0, s1) {
		if n := u.countAt("Write", 2); n != 0 {
			t.Errorf("chunk 2 was written %d times", n)
		}
	}
}

// A chunk that cannot take its reservation position moves: the re-token
// carries the part's authorization, and the answer says where it landed.
func TestWriteChunks_AMovedChunkReTokensWithTheAuthorization(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	srv.nextStart.Store(100)
	s1[1].mu.Lock()
	s1[1].holes[1] = true // position 1 is fenced: chunk 1 moves
	s1[1].mu.Unlock()
	c := newTestClient(t, conn, insecureOpts)
	data := mkData(3 * 64)
	auth := testAuth(1_793_354_400)

	up := Upload{FileID: 7, StartPos: 0, ChunkSize: 64, FileSize: int64(len(data))}
	w, err := c.WriteChunks(context.Background(), auth, up, 0, leavesOf(t, data, 64), bytes.NewReader(data))
	if err != nil {
		t.Fatalf("WriteChunks: %v", err)
	}
	if want := (Written{Stored: []ChunkRange{{0, 3}}, Moved: map[int]uint64{1: 100}}); !reflect.DeepEqual(w, want) {
		t.Fatalf("WriteChunks = %+v, want %+v", w, want)
	}
	reqs := srv.tokenRequests()
	if len(reqs) != 1 || reqs[0].GetFileId() != 7 || !proto.Equal(reqs[0].GetAuthorization(), auth) {
		t.Errorf("NextTokens requests = %v, want one for file 7 carrying the authorization", reqs)
	}
}

// Positions puts each chunk where it is: its reservation position, or where
// the moved map says it moved; a moved chunk the file does not have is
// ErrMovedInvalid.
func TestUpload_PositionsPutsEachChunkWhereItIs(t *testing.T) {
	up := Upload{FileID: 7, StartPos: 40, ChunkSize: 64, FileSize: 3*64 + 1}
	if got, err := up.Positions(nil); err != nil || !reflect.DeepEqual(got, []uint64{40, 41, 42, 43}) {
		t.Errorf("Positions(nil) = %v, %v; want the reservation's", got, err)
	}
	if got, err := up.Positions(map[int]uint64{1: 90, 3: 95}); err != nil || !reflect.DeepEqual(got, []uint64{40, 90, 42, 95}) {
		t.Errorf("Positions with chunks 1 and 3 moved = %v, %v; want them where they moved", got, err)
	}
	for _, i := range []int{4, -1} {
		if _, err := up.Positions(map[int]uint64{i: 90}); !errors.Is(err, ErrMovedInvalid) {
			t.Errorf("Positions moving chunk %d of 4 = %v, want ErrMovedInvalid", i, err)
		}
	}
}
