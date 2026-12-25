package relayclient

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/internal/relayfake"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/placement"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// Grantees the tests grant uploads to.
const (
	granteeA = "0193a8f0-6c1e-7a00-8000-00000000000a"
	granteeB = "0193a8f0-6c1e-7a00-8000-00000000000b"
)

// GR-27: a grant and a revoke sign their statements, which the fake
// recovers to the client's key, and decode the answer: a grant its cap and
// when it was made, a repeat keeping that, a revoke whether there was one.
func TestGrantAndRevokeOverTheRelayer(t *testing.T) {
	f := relayfake.New(t)
	c := client(t, f.URL())
	ctx := context.Background()
	g, err := c.GrantUpload(ctx, granteeB, []byte("zg-kv"), 1<<20)
	if err != nil || g.Grantee != granteeB || string(g.Label) != "zg-kv" || g.DailyByteCap != 1<<20 || g.CreatedAt == 0 {
		t.Fatalf("GrantUpload = %+v, %v; want zg-kv to %s capped at 1 MiB, with when it was made", g, err, granteeB)
	}
	again, err := c.GrantUpload(ctx, granteeB, []byte("zg-kv"), 0)
	if err != nil || again.DailyByteCap != 0 || again.CreatedAt != g.CreatedAt {
		t.Fatalf("a repeat grant = %+v, %v; want uncapped, made at %d", again, err, g.CreatedAt)
	}
	user := crypto.PubkeyToAddress(testKey(t).PublicKey)
	if got := f.UploadGrants(user); len(got) != 1 || got[0].Grantee != granteeB || got[0].DailyByteCap != 0 {
		t.Fatalf("the fake holds %+v for %s, want the client's key's uncapped grant", got, user.Hex())
	}
	for _, wantRevoked := range []bool{true, false} {
		if revoked, err := c.RevokeUpload(ctx, granteeB, []byte("zg-kv")); err != nil || revoked != wantRevoked {
			t.Fatalf("RevokeUpload = %v, %v; want %v", revoked, err, wantRevoked)
		}
	}
	if got := f.UploadGrants(user); len(got) != 0 {
		t.Fatalf("after the revoke the fake holds %+v, want none", got)
	}
}

// GR-27: a listing signs each page's statement and walks every page, in
// (grantee, label) order.
func TestListUploadGrantsOverTheRelayer(t *testing.T) {
	f := relayfake.New(t)
	f.GrantsPage = 1
	c := client(t, f.URL())
	ctx := context.Background()
	b, err := c.GrantUpload(ctx, granteeB, []byte("zg-kv"), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	a, err := c.GrantUpload(ctx, granteeA, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := []transfer.UploadGrant{
		{Grantee: granteeA, Label: []byte{}, CreatedAt: a.CreatedAt},
		{Grantee: granteeB, Label: []byte("zg-kv"), DailyByteCap: 1 << 20, CreatedAt: b.CreatedAt},
	}
	got, err := c.ListUploadGrants(ctx)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("ListUploadGrants = %+v, %v; want %+v, over two pages", got, err, want)
	}
	if calls := f.Calls(); calls[len(calls)-1] != "grants" || calls[len(calls)-2] != "grants" {
		t.Errorf("calls %v, want the two pages last", calls)
	}
}

// A grant to a malformed grantee is the relayer's 400, InvalidArgument,
// made once.
func TestGrantUploadRefused(t *testing.T) {
	f := relayfake.New(t)
	_, err := client(t, f.URL()).GrantUpload(context.Background(), "ABC", nil, 0)
	var e *Error
	if !errors.As(err, &e) || e.Status != http.StatusBadRequest || e.Transient() {
		t.Fatalf("GrantUpload(ABC) = %v, want a final 400", err)
	}
}

// GR-26: a begin past its grant's daily cap, 429 UPLOAD_GRANT_CAP, not
// retried, carrying when the cap lifts, is not made again: the cap lifts at
// resetsAt, not in the client's wait. Its status carries resets_at.
func TestUploadPastTheGrantCapIsNotRetried(t *testing.T) {
	url, n := scriptSigned(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"code":"ResourceExhausted","reason":"UPLOAD_GRANT_CAP","message":"past the cap","retry":false,"resetsAt":1766102400}`))
	})
	_, err := client(t, url, func(o *Options) { o.Wait = time.Minute }).UploadLabelled(context.Background(), granteeA, []byte("zg-kv"), strings.NewReader("data"), 4)
	var e *Error
	if !errors.As(err, &e) || e.Status != http.StatusTooManyRequests || e.Transient() || n.Load() != 1 {
		t.Fatalf("UploadLabelled = %v after %d requests, want the final cap refusal, made once", err, n.Load())
	}
	if r, ok := placement.RefusalOf(err); !ok || r.GetReason() != layoutv1.RefusalReason_REFUSAL_REASON_UPLOAD_GRANT_CAP || r.GetResetsAt() != 1766102400 {
		t.Errorf("the refusal's status carries %v, want UPLOAD_GRANT_CAP until 1766102400", r)
	}
}
