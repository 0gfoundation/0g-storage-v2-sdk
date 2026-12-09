package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// dedupLayout answers every SubmitUpload as a dedup hit on file 5, and GetFile
// for it with file, or NotFound when file is nil — after failing the first
// blips calls as Unavailable, as a restarting layout does.
type dedupLayout struct {
	layoutv1.UnimplementedLayoutServiceServer
	file  *layoutv1.GetFileResponse
	blips atomic.Int32
}

func (*dedupLayout) GetLayout(context.Context, *layoutv1.GetLayoutRequest) (*layoutv1.GetLayoutResponse, error) {
	return &layoutv1.GetLayoutResponse{Epoch: 1, ChunkSize: 64}, nil
}

func (*dedupLayout) SubmitUpload(context.Context, *layoutv1.SubmitUploadRequest) (*layoutv1.SubmitUploadResponse, error) {
	return &layoutv1.SubmitUploadResponse{FileId: 5, ChunkSize: 64, Dedup: true}, nil
}

func (l *dedupLayout) GetFile(_ context.Context, req *layoutv1.GetFileRequest) (*layoutv1.GetFileResponse, error) {
	if l.blips.Add(-1) >= 0 {
		return nil, status.Error(codes.Unavailable, "fake: layout restarting")
	}
	if l.file == nil || req.FileId != 5 {
		return nil, status.Error(codes.NotFound, "fake: no such file")
	}
	return l.file, nil
}

// otherManifest is a manifest of other content than any test uploads.
var otherManifest = transfer.Manifest{ChunkSize: 64, FileSize: 1, Positions: []uint64{3}}

// dedupUpload uploads content against l with existing already at the
// returned manifest path, and returns that path and the line printed.
func dedupUpload(t *testing.T, content []byte, l *dedupLayout, existing transfer.Manifest) (path, line string) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	gs := grpc.NewServer()
	layoutv1.RegisterLayoutServiceServer(gs, l)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)
	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { conn.Close() })

	dir := t.TempDir()
	path = filepath.Join(dir, "file.manifest.json")
	if err := existing.Save(path); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, "file")
	if err := os.WriteFile(src, content, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = w
	opts := transfer.Options{InsecureTransport: true}
	c, err := transfer.NewClient(conn, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	runUploadFile(context.Background(), c, conn, "0xabc", f, int64(len(content)), path, opts)
	os.Stdout = stdout
	w.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return path, string(out)
}

// storedFile is the layout's record of content stored at positions 40.., and
// its data hash in hex.
func storedFile(t *testing.T, content []byte) (*layoutv1.GetFileResponse, string) {
	t.Helper()
	sum, err := datahash.Compute(bytes.NewReader(content), int64(len(content)), 64)
	if err != nil {
		t.Fatal(err)
	}
	positions := make([]uint64, len(sum.Leaves))
	for i := range positions {
		positions[i] = 40 + uint64(i)
	}
	return &layoutv1.GetFileResponse{FileSize: int64(len(content)), DataHash: sum.DataHash[:],
		Status: layoutv1.FileStatus_FILE_STATUS_AVAILABLE, Positions: positions, ChunkHashes: datahash.Pack(sum.Leaves)}, hex.EncodeToString(sum.DataHash[:])
}

// A dedup hit leaves at -manifest the manifest of the file stored under this
// content, never the older manifest that was at the path: download by that
// manifest then returns this content, not another file.
func TestUploadDedupHitWritesTheStoredFilesManifest(t *testing.T) {
	content := []byte(strings.Repeat("dedup me ", 20))
	stored, dataHash := storedFile(t, content)

	path, _ := dedupUpload(t, content, &dedupLayout{file: stored}, otherManifest)
	m, err := transfer.LoadManifest(path)
	if err != nil {
		t.Fatalf("load manifest: %v", err)
	}
	if !slices.Equal(m.Positions, stored.Positions) || m.DataHash != dataHash {
		t.Errorf("manifest = %+v, want the stored file's positions %v and data hash", m, stored.Positions)
	}
	if err := m.Validate(); err != nil {
		t.Errorf("manifest does not validate: %v", err)
	}
}

// A layout restarting through the dedup hit's GetFile is ridden out, as the
// upload's own control-plane calls are: the stored file's manifest is saved.
func TestUploadDedupHitRidesOutALayoutRestart(t *testing.T) {
	content := []byte(strings.Repeat("dedup me ", 20))
	stored, _ := storedFile(t, content)
	l := &dedupLayout{file: stored}
	l.blips.Store(1)

	path, _ := dedupUpload(t, content, l, otherManifest)
	if m, err := transfer.LoadManifest(path); err != nil || !slices.Equal(m.Positions, stored.Positions) {
		t.Errorf("manifest = %+v, %v; want the stored file's", m, err)
	}
}

// When the layout cannot describe the stored file, a manifest of other
// content is removed rather than left to describe it.
func TestUploadDedupHitRemovesAManifestItCannotRewrite(t *testing.T) {
	path, _ := dedupUpload(t, []byte("dedup me"), &dedupLayout{}, otherManifest)
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("stat %s = %v, want the stale manifest removed", path, err)
	}
}

// When the layout cannot describe the stored file, a manifest already
// describing this content stays: it is as good as the one GetFile would give.
// The dedup line still names the data hash.
func TestUploadDedupHitKeepsAManifestOfThisContent(t *testing.T) {
	content := []byte(strings.Repeat("dedup me ", 20))
	stored, dataHash := storedFile(t, content)
	mine := transfer.Manifest{ChunkSize: 64, FileSize: stored.FileSize, Positions: stored.Positions,
		DataHash: dataHash, ChunkHashes: stored.ChunkHashes}

	path, line := dedupUpload(t, content, &dedupLayout{}, mine)
	if m, err := transfer.LoadManifest(path); err != nil || !slices.Equal(m.Positions, mine.Positions) || m.DataHash != dataHash {
		t.Errorf("manifest = %+v, %v; want this content's kept", m, err)
	}
	if !strings.Contains(line, "dataHash="+dataHash) {
		t.Errorf("dedup line = %q, want dataHash=%s", line, dataHash)
	}
}

// The dedup line carries the data hash, the one thing anyone downloads by.
func TestDescribeDedupCarriesTheDataHash(t *testing.T) {
	m := transfer.Manifest{ChunkSize: 64, FileSize: 1, Positions: []uint64{3}, DataHash: strings.Repeat("cd", 32)}
	got := describeDedup(42, m)
	if !strings.Contains(got, "fileId=42 dedup") || !strings.Contains(got, "dataHash="+strings.Repeat("cd", 32)) {
		t.Errorf("describeDedup = %q, want fileId=42, dedup and the data hash", got)
	}
}
