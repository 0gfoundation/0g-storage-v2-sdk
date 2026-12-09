package transfer

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// Open finds a stored file by its hash: its size, and verified reads of its
// ranges. A hash no available file has is ErrNoSuchFile.
func TestOpen_IsTheStoredFileWithTheHash(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	c := newTestClient(t, conn, insecureOpts)
	data, _, hash := rangeFile(t, c, srv)

	f, err := c.Open(context.Background(), hash)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if f.Size() != int64(len(data)) {
		t.Fatalf("Size = %d, want %d", f.Size(), len(data))
	}
	var got bytes.Buffer
	if err := f.ReadRange(context.Background(), 60, 10, &got); err != nil || !bytes.Equal(got.Bytes(), data[60:70]) {
		t.Fatalf("ReadRange(60, 10) = %d bytes, %v; want the range's bytes", got.Len(), err)
	}
	if _, err := c.Open(context.Background(), bytes.Repeat([]byte{0xab}, 32)); !errors.Is(err, ErrNoSuchFile) {
		t.Fatalf("Open of a hash no file has = %v, want ErrNoSuchFile", err)
	}
}

// A user's Files upload a file that must hash to the data hash given: bytes
// that hash otherwise are ErrChanged, refused before SubmitUpload, so nothing
// is billed. Bytes that hash to it are uploaded for the user.
func TestFiles_UploadRefusesBytesOfAnotherHashBeforeSubmitting(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	files := newTestClient(t, conn, insecureOpts).Files(testUser)
	data := mkData(3*64 + 10)
	sum, err := datahash.Compute(bytes.NewReader(data), int64(len(data)), 64)
	if err != nil {
		t.Fatal(err)
	}

	other := sum.DataHash
	other[0] ^= 1
	if err := files.Upload(context.Background(), bytes.NewReader(data), int64(len(data)), other[:]); !errors.Is(err, ErrChanged) {
		t.Fatalf("Upload against another hash = %v, want ErrChanged", err)
	}
	if n := srv.submitCallCount(); n != 0 {
		t.Fatalf("%d SubmitUpload calls, want none: refused before anything is submitted", n)
	}
	if err := files.Upload(context.Background(), bytes.NewReader(data), int64(len(data)), sum.DataHash[:]); err != nil {
		t.Fatalf("Upload: %v", err)
	}
	if req := srv.lastSubmit(); req.GetUser() != testUser || !bytes.Equal(req.GetDataHash(), sum.DataHash[:]) || srv.completeCallCount() == 0 {
		t.Fatalf("SubmitUpload %v, %d completions; want the user's upload of the hash, completed", req, srv.completeCallCount())
	}
}

// A user's Files' limits are the layout's chunk size and largest file.
func TestFiles_LimitsAreTheLayouts(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	srv.mu.Lock()
	srv.maxFileSize = 4096
	srv.mu.Unlock()
	chunkSize, maxFileSize, err := newTestClient(t, conn, insecureOpts).Files(testUser).Limits(context.Background())
	if err != nil || chunkSize != 64 || maxFileSize != 4096 {
		t.Fatalf("Limits = %d, %d, %v; want 64 and 4096", chunkSize, maxFileSize, err)
	}
}

// A user's Files delete the user's own file, with no statement to carry:
// the user's connection presents the user's identity.
func TestFiles_DeleteIsTheUsersDelete(t *testing.T) {
	hash := bytes.Repeat([]byte{0xab}, 32)
	l := &deleteLayout{answers: []deleteAnswer{
		{resp: &layoutv1.DeleteFileResponse{FileId: 4109, DeletedAt: 1_793_354_400, DeletedNow: true, Erasing: 2}},
		{err: status.Error(codes.NotFound, "no file with this hash")},
	}}
	files := newTestClient(t, serveDeletes(t, l), deleteOpts).Files("0xabc")
	d, err := files.Delete(context.Background(), hash)
	if want := (Deletion{FileID: 4109, DeletedAt: time.Unix(1_793_354_400, 0).UTC(), DeletedNow: true, Erasing: 2}); err != nil || d != want {
		t.Fatalf("Delete = %+v, %v; want %+v", d, err, want)
	}
	if req := l.reqs[0]; req.GetUser() != "0xabc" || !bytes.Equal(req.GetDataHash(), hash) || req.GetAuthorization() != nil {
		t.Fatalf("request = %v, want the user's, without a statement", req)
	}
	if _, err := files.Delete(context.Background(), hash); !errors.Is(err, ErrNoSuchFile) {
		t.Fatalf("Delete of a file gone = %v, want ErrNoSuchFile", err)
	}
}
