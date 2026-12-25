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
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// dedupLayout answers every SubmitUpload as a dedup hit on file 5. A dedup
// needs no lookup: GetFile fails the test.
type dedupLayout struct {
	layoutv1.UnimplementedLayoutServiceServer
	t *testing.T
}

func (*dedupLayout) GetLayout(context.Context, *layoutv1.GetLayoutRequest) (*layoutv1.GetLayoutResponse, error) {
	return &layoutv1.GetLayoutResponse{Epoch: 1, ChunkSize: 64}, nil
}

func (*dedupLayout) SubmitUpload(context.Context, *layoutv1.SubmitUploadRequest) (*layoutv1.SubmitUploadResponse, error) {
	return &layoutv1.SubmitUploadResponse{FileId: 5, ChunkSize: 64, Dedup: true}, nil
}

func (l *dedupLayout) GetFile(context.Context, *layoutv1.GetFileRequest) (*layoutv1.GetFileResponse, error) {
	l.t.Error("a dedup looked the stored file up")
	return nil, status.Error(codes.NotFound, "fake: no lookup")
}

// otherManifest is a manifest of other content than any test uploads.
var otherManifest = transfer.Manifest{ChunkSize: 64, FileSize: 1, DataHash: strings.Repeat("ef", 32)}

// dedupUpload uploads content as a dedup hit with -manifest path, handing
// the stored file to after, and returns the line printed and the exit code.
func dedupUpload(t *testing.T, content []byte, path string, after afterUpload) (line string, code int) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	gs := grpc.NewServer()
	layoutv1.RegisterLayoutServiceServer(gs, &dedupLayout{t: t})
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)
	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { conn.Close() })

	src := filepath.Join(t.TempDir(), "file")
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
	c, err := transfer.NewClient(conn, transfer.Options{InsecureTransport: true})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	code = runUploadFile(context.Background(), c, "0xabc", f, int64(len(content)), transfer.As{}, path, after)
	os.Stdout = stdout
	w.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(out), code
}

// clientManifest is the manifest the client computes for content at the
// fake's chunk size.
func clientManifest(t *testing.T, content []byte) transfer.Manifest {
	t.Helper()
	sum, err := datahash.Compute(bytes.NewReader(content), int64(len(content)), 64)
	if err != nil {
		t.Fatal(err)
	}
	return transfer.Manifest{ChunkSize: 64, FileSize: int64(len(content)), DataHash: hex.EncodeToString(sum.DataHash[:]), ChunkHashes: datahash.Pack(sum.Leaves)}
}

// sameContent reports whether m describes the content want does: its
// chunking and hashes.
func sameContent(m, want transfer.Manifest) bool {
	return m.ChunkSize == want.ChunkSize && m.FileSize == want.FileSize && m.DataHash == want.DataHash && bytes.Equal(m.ChunkHashes, want.ChunkHashes)
}

// A dedup hit saves at -manifest the manifest the client computed while
// hashing, which the data hash proves the stored file's, with no layout
// lookup, whatever was at the path before: another content's manifest, this
// content's, or nothing. The dedup line names the data hash.
func TestDedupSavesTheClientsManifestWithoutALookup(t *testing.T) {
	content := []byte(strings.Repeat("dedup me ", 20))
	want := clientManifest(t, content)
	for name, existing := range map[string]*transfer.Manifest{"another content's": &otherManifest, "this content's": &want, "none": nil} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "file.manifest.json")
			if existing != nil {
				if err := existing.Save(path); err != nil {
					t.Fatal(err)
				}
			}
			line, code := dedupUpload(t, content, path, nil)
			m, err := transfer.LoadManifest(path)
			if err != nil || !sameContent(m, want) {
				t.Fatalf("manifest = %+v, %v; want the client's %+v", m, err, want)
			}
			if code != 0 || !strings.Contains(line, "fileId=5 dedup (identical file already stored)") || !strings.Contains(line, "dataHash="+want.DataHash) {
				t.Errorf("dedup line = %q, want the dedup and its data hash", line)
			}
		})
	}
}

// A dedup's manifest that cannot be saved (its directory does not exist)
// leaves nothing there; the upload still prints the dedup.
func TestDedupWhoseManifestCannotBeSavedStillPrintsIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing", "file.manifest.json")
	line, _ := dedupUpload(t, []byte("dedup me"), path, nil)
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("stat %s = %v, want nothing created", path, err)
	}
	if !strings.Contains(line, "fileId=5 dedup") {
		t.Errorf("dedup line = %q, want the dedup", line)
	}
}

// The dedup line carries the data hash, the one thing anyone downloads by.
func TestDescribeDedupCarriesTheDataHash(t *testing.T) {
	m := transfer.Manifest{ChunkSize: 64, FileSize: 1, DataHash: strings.Repeat("cd", 32), Dedup: true}
	got := describeDedup(42, m)
	if !strings.Contains(got, "fileId=42 dedup") || !strings.Contains(got, "dataHash="+strings.Repeat("cd", 32)) {
		t.Errorf("describeDedup = %q, want fileId=42, dedup and the data hash", got)
	}
}

// A direct dedup hands the stored file's data hash to after once, as a
// file, and the upload exits with after's code.
func TestUploadPublicDirectDedupPublishesOnce(t *testing.T) {
	content := []byte("dedup me, then publish")
	var got [][]byte
	after := func(hash []byte, object bool) int {
		if object {
			t.Errorf("after(%x, object true); want a file", hash)
		}
		got = append(got, hash)
		return 7
	}
	if _, code := dedupUpload(t, content, filepath.Join(t.TempDir(), "m.json"), after); code != 7 ||
		len(got) != 1 || hex.EncodeToString(got[0]) != clientManifest(t, content).DataHash {
		t.Fatalf("exit %d, after called with %x; want 7, once with the data hash", code, got)
	}
}
