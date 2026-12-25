package relayclient

import (
	"bytes"
	"context"
	"net/http"
	"testing"

	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/internal/relayfake"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// LU-17: ListUploads signs a ListUploads statement over the label, which
// the fake recovers to the client's key, and maps the page: the key's
// uploads under the label from the position asked, available with their
// positions, the pointer, the state and the registry id; a page cut short
// at its limit ends complete_through after its last row.
func TestRelayclientListUploads(t *testing.T) {
	f := relayfake.New(t)
	f.RegistryID = [16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	c := client(t, f.URL())
	ctx := context.Background()
	var ids []uint64
	for _, s := range []string{"abcdefgh", "ijkl"} {
		id, err := c.UploadLabelled(ctx, "", []byte("zg-kv"), bytes.NewReader([]byte(s)), int64(len(s)))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if _, err := c.UploadLabelled(ctx, "", []byte("app"), bytes.NewReader([]byte("mnop")), 4); err != nil {
		t.Fatal(err)
	}
	l, err := c.ListUploads(ctx, []byte("zg-kv"), 0, 0)
	if err != nil || len(l.Uploads) != 2 || l.CompleteThrough != 4 || l.State != layoutv1.OwnerState_OWNER_STATE_ACTIVE || l.RegistryID != f.RegistryID {
		t.Fatalf("ListUploads = %+v, %v; want the two zg-kv uploads, complete through 4, active, the fake's registry id", l, err)
	}
	user := crypto.PubkeyToAddress(testKey(t).PublicKey)
	first, second := l.Uploads[0], l.Uploads[1]
	if first.FileID != ids[0] || first.StartPos != 0 || !first.Available || first.UploaderKey != user || first.UploaderAccount != relayfake.AccountID(user) ||
		first.FileSize != 8 || first.DataHash != f.Upload(ids[0]).DataHash || len(first.ChunkHashes) != 2 || first.ChunkHashes[1] != f.Upload(ids[0]).Leaves[1] ||
		len(first.Positions) != 2 || first.Positions[1] != 1 || second.FileID != ids[1] || second.StartPos != 2 {
		t.Fatalf("the rows = %+v; want the first upload at 0 with its leaves and positions, then the second at 2", l.Uploads)
	}
	l, err = c.ListUploads(ctx, []byte("zg-kv"), 1, 1)
	if err != nil || len(l.Uploads) != 1 || l.Uploads[0].FileID != ids[1] || l.CompleteThrough != 4 {
		t.Fatalf("from 1, limit 1 = %+v, %v; want the second upload", l, err)
	}
	if l, err = c.ListUploads(ctx, []byte("zg-kv"), 0, 1); err != nil || len(l.Uploads) != 1 || l.CompleteThrough != 1 {
		t.Fatalf("limit 1 = %+v, %v; want the first upload, complete through 1", l, err)
	}
	if calls := f.Calls(); calls[len(calls)-1] != "uploads" {
		t.Errorf("calls %v, want the listing last", calls)
	}
}

// LU-17: an answer naming a state or a status a listing never names, or a
// registry id that is not 32 lowercase hex digits, is an error, made once.
func TestRelayclientListUploadsRefusesAMalformedPage(t *testing.T) {
	for _, body := range []string{
		`{"uploads":[],"completeThrough":"1","state":"gone","erasedThrough":"0","registryId":"0102030405060708090a0b0c0d0e0f10"}`,
		`{"uploads":[],"completeThrough":"1","state":"active","erasedThrough":"0","registryId":"0102"}`,
		`{"uploads":[{"fileId":"1","startPos":"0","status":"deleted","uploaderAccount":"a","uploaderKey":"0x00000000000000000000000000000000000000b2",` +
			`"fileSize":0,"dataHash":"` + string(bytes.Repeat([]byte("0"), 64)) + `","chunkHashes":"","submittedAt":1,"positions":[]}],` +
			`"completeThrough":"1","state":"active","erasedThrough":"0","registryId":"0102030405060708090a0b0c0d0e0f10"}`,
	} {
		url, n := scriptSigned(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) })
		if l, err := client(t, url).ListUploads(context.Background(), []byte("zg-kv"), 0, 0); err == nil || n.Load() != 1 {
			t.Errorf("%s: ListUploads = %+v, %v after %d requests; want an error, once", body, l, err, n.Load())
		}
	}
}
