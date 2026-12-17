package relayclient

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/internal/relayfake"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
)

// An object is stored, read and deleted through the relayer a file at a
// time, by the object code a direct client runs: the list, then each piece,
// each its own upload; the list and the pieces read hot, a range across a
// piece edge from both pieces; every piece deleted, then the list, which the
// delete read hot first.
func TestObjectsThroughTheRelayer(t *testing.T) {
	f := relayfake.New(t)
	f.AddHotNode(t, 7)
	c := client(t, f.URL())
	b := data(150, 3)
	o, err := transfer.UploadObject(context.Background(), c, bytes.NewReader(b), int64(len(b)), 64) // 16 chunks of 4 bytes
	if err != nil || o.Pieces != 3 || o.Size != int64(len(b)) {
		t.Fatalf("UploadObject = %+v, %v; want 3 pieces", o, err)
	}
	var out bytes.Buffer
	if err := transfer.DownloadObject(context.Background(), c.Hot(), o.ID, 0, int64(len(b)), &out); err != nil || !bytes.Equal(out.Bytes(), b) {
		t.Fatalf("DownloadObject of the whole object = %d bytes, %v", out.Len(), err)
	}
	out.Reset()
	if err := transfer.DownloadObject(context.Background(), c.Hot(), o.ID, 60, 10, &out); err != nil || !bytes.Equal(out.Bytes(), b[60:70]) {
		t.Fatalf("DownloadObject across a piece edge = %q, %v", out.Bytes(), err)
	}
	d, err := transfer.DeleteObject(context.Background(), c, c.Hot(), o.ID)
	if err != nil || !d.List.DeletedNow || len(d.Pieces) != 3 || !d.Pieces[2].DeletedNow {
		t.Fatalf("DeleteObject = %+v, %v; want the list and its three pieces deleted now", d, err)
	}
	for id := uint64(1); id <= 4; id++ {
		if u := f.Upload(id); u == nil || !u.Deleted {
			t.Fatalf("file %d: %+v, want every file of the object deleted", id, u)
		}
	}
	if got := f.Calls(); slices.Contains(got, "download") || slices.Contains(got, "file info") {
		t.Fatalf("calls %v; want no read through the relayer itself", got)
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

// An object read through HotWith asks for its list with the grant alone,
// and for each piece with the grant and the list's stored bytes, which
// open the piece under the object's grant (private-reads-design.md §6.3);
// a piece's renewal after its node fails keeps both.
func TestObjectReadWithReadObjectGrant(t *testing.T) {
	f := relayfake.New(t)
	f.AddHotNode(t, 7)
	f.AddHotNode(t, 8)
	c := client(t, f.URL())
	b := data(150, 3)
	o, err := transfer.UploadObject(context.Background(), c, bytes.NewReader(b), int64(len(b)), 64) // 16 chunks of 4 bytes
	if err != nil {
		t.Fatal(err)
	}
	info, err := transfer.ObjectByID(context.Background(), c.Hot(), o.ID)
	if err != nil {
		t.Fatal(err)
	}
	list := info.List.Encode()
	hung := false
	f.OnHotGet = func(u *relayfake.Upload, p uint64) *relayfake.DownloadPlan {
		if u.FileID == 3 && p == 7 && !hung {
			hung = true
			return &relayfake.DownloadPlan{Refuse: &relayfake.Refusal{Status: 503, Code: "Unavailable", Reason: "AT_CAPACITY"}}
		}
		return nil
	}
	before := len(f.TicketAsks())
	var out bytes.Buffer
	if err := transfer.DownloadObject(context.Background(), c.HotWith(Access{Grant: grantG}), o.ID, 0, int64(len(b)), &out); err != nil || !bytes.Equal(out.Bytes(), b) {
		t.Fatalf("DownloadObject with a grant = %d bytes, %v", out.Len(), err)
	}
	asks := f.TicketAsks()[before:]
	if len(asks) != 5 {
		t.Fatalf("%d asks; want 5: the list's, each piece's and a renewal", len(asks))
	}
	if asks[0].Grant != grantG || asks[0].ObjectList != nil {
		t.Errorf("the list's ask %+v; want the grant and no list", asks[0])
	}
	for i, a := range asks[1:] {
		if a.Grant != grantG || !bytes.Equal(a.ObjectList, list) {
			t.Errorf("piece ask %d: grant %t, list %t; want both", i, a.Grant == grantG, bytes.Equal(a.ObjectList, list))
		}
	}
	if !slices.Equal(asks[3].Avoid, []uint64{7}) {
		t.Errorf("the renewal avoided %v; want node 7", asks[3].Avoid)
	}
}

// A piece the relayer will not hand a ticket for (404) fails an object
// read as that piece missing, saying it may not be readable with this key
// or grant.
func TestPrivatePieceReadsAsMissingOrUnreadable(t *testing.T) {
	f := relayfake.New(t)
	f.AddHotNode(t, 7)
	c := client(t, f.URL())
	b := data(150, 3)
	o, err := transfer.UploadObject(context.Background(), c, bytes.NewReader(b), int64(len(b)), 64)
	if err != nil {
		t.Fatal(err)
	}
	f.OnTicket = func(u *relayfake.Upload, _ relayfake.TicketAsk) *relayfake.Refusal {
		if u.FileID == 3 {
			return &relayfake.Refusal{Status: 404, Code: "NotFound"}
		}
		return nil
	}
	err = transfer.DownloadObject(context.Background(), c.HotWith(Access{Grant: grantG}), o.ID, 0, int64(len(b)), &bytes.Buffer{})
	var missing transfer.ErrPieceMissing
	if !errors.As(err, &missing) || missing.Index != 1 || !strings.Contains(err.Error(), "not readable with this key or grant") || strings.Contains(err.Error(), grantG) {
		t.Fatalf("DownloadObject = %v; want piece 1 missing, not readable with this key or grant, the grant unshown", err)
	}
}
