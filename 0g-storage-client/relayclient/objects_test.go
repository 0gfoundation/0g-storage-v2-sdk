package relayclient

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/internal/relayfake"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
)

// An object is stored, read and deleted through the relayer a file at a
// time, by the object code a direct client runs: the list, then each piece,
// each its own upload; a range across a piece edge read from both pieces;
// every piece deleted, then the list.
func TestObjectsThroughTheRelayer(t *testing.T) {
	f := relayfake.New(t)
	c := client(t, f.URL())
	b := data(150, 3)
	o, err := transfer.UploadObject(context.Background(), c, bytes.NewReader(b), int64(len(b)), 64) // 16 chunks of 4 bytes
	if err != nil || o.Pieces != 3 || o.Size != int64(len(b)) {
		t.Fatalf("UploadObject = %+v, %v; want 3 pieces", o, err)
	}
	var out bytes.Buffer
	if err := transfer.DownloadObject(context.Background(), c, o.ID, 0, int64(len(b)), &out); err != nil || !bytes.Equal(out.Bytes(), b) {
		t.Fatalf("DownloadObject of the whole object = %d bytes, %v", out.Len(), err)
	}
	out.Reset()
	if err := transfer.DownloadObject(context.Background(), c, o.ID, 60, 10, &out); err != nil || !bytes.Equal(out.Bytes(), b[60:70]) {
		t.Fatalf("DownloadObject across a piece edge = %q, %v", out.Bytes(), err)
	}
	d, err := transfer.DeleteObject(context.Background(), c, o.ID)
	if err != nil || !d.List.DeletedNow || len(d.Pieces) != 3 || !d.Pieces[2].DeletedNow {
		t.Fatalf("DeleteObject = %+v, %v; want the list and its three pieces deleted now", d, err)
	}
	for id := uint64(1); id <= 4; id++ {
		if u := f.Upload(id); u == nil || !u.Deleted {
			t.Fatalf("file %d: %+v, want every file of the object deleted", id, u)
		}
	}
}

// A piece an object read covers whole is read as its whole file, trailer and
// all, and so checked against its data hash as a file read through the
// relayer is: a relayer sending other bytes for it fails the read, the
// whole object's and a range's covering it. A part of a piece is a range,
// which the relayer checks chunk by chunk.
func TestObjectsThroughTheRelayerCheckWholePieces(t *testing.T) {
	f := relayfake.New(t)
	c := client(t, f.URL())
	b := data(150, 3)
	o, err := transfer.UploadObject(context.Background(), c, bytes.NewReader(b), int64(len(b)), 64)
	if err != nil {
		t.Fatal(err)
	}
	// File 1 is the list, read whole and checked; 2 to 4 are the pieces.
	f.OnDownload = func(u *relayfake.Upload) *relayfake.DownloadPlan {
		if u.FileID == 1 {
			return nil
		}
		return &relayfake.DownloadPlan{Flip: true}
	}
	for _, r := range [][2]int64{{0, int64(len(b))}, {0, 64}, {10, 128}} {
		if err := transfer.DownloadObject(context.Background(), c, o.ID, r[0], r[1], &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "hashing to") {
			t.Errorf("DownloadObject of bytes %d+%d, its pieces' bytes flipped = %v, want a piece's hash mismatch", r[0], r[1], err)
		}
	}
}

// An object is read hot piece by piece, the list included, each file on a
// ticket of its own, and each whole piece checked against its data hash;
// a range across a piece edge is read from both pieces. Nothing is read
// through the relayer itself.
func TestObjectsReadHot(t *testing.T) {
	f := relayfake.New(t)
	f.AddHotNode(t, 7)
	c := client(t, f.URL())
	b := data(150, 3)
	o, err := transfer.UploadObject(context.Background(), c, bytes.NewReader(b), int64(len(b)), 64) // 16 chunks of 4 bytes
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := transfer.DownloadObject(context.Background(), c.Hot(), o.ID, 0, int64(len(b)), &out); err != nil || !bytes.Equal(out.Bytes(), b) {
		t.Fatalf("DownloadObject hot = %d bytes, %v", out.Len(), err)
	}
	if got := len(f.TicketAsks()); got != 4 {
		t.Fatalf("%d tickets; want 4, the list's and each piece's", got)
	}
	out.Reset()
	if err := transfer.DownloadObject(context.Background(), c.Hot(), o.ID, 60, 10, &out); err != nil || !bytes.Equal(out.Bytes(), b[60:70]) {
		t.Fatalf("DownloadObject hot across a piece edge = %q, %v", out.Bytes(), err)
	}
	f.OnHotGet = func(u *relayfake.Upload, _ uint64) *relayfake.DownloadPlan {
		return &relayfake.DownloadPlan{Flip: u.FileID != 1}
	}
	if err := transfer.DownloadObject(context.Background(), c.Hot(), o.ID, 0, int64(len(b)), &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "hashing to") {
		t.Fatalf("DownloadObject hot, its pieces' bytes flipped = %v; want a piece's hash mismatch", err)
	}
	if slices.Contains(f.Calls(), "download") {
		t.Fatalf("calls %v; want no read through the relayer", f.Calls())
	}
}
