package relayclient

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"testing"

	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/internal/relayfake"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/placement"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// LG-19: a log-reader grant and a revoke sign their statements, which the
// fake recovers to the client's key, and decode the answer: a grant when it
// was made, a repeat keeping that, a revoke whether there was one.
func TestGrantAndRevokeLogReaderOverTheRelayer(t *testing.T) {
	f := relayfake.New(t)
	c := client(t, f.URL())
	ctx := context.Background()
	g, err := c.GrantLogReader(ctx, granteeB, []byte("zg-kv"))
	if err != nil || g.Reader != granteeB || string(g.Label) != "zg-kv" || g.CreatedAt == 0 {
		t.Fatalf("GrantLogReader = %+v, %v; want zg-kv to %s, with when it was made", g, err, granteeB)
	}
	if again, err := c.GrantLogReader(ctx, granteeB, []byte("zg-kv")); err != nil || again.CreatedAt != g.CreatedAt {
		t.Fatalf("a repeat grant = %+v, %v; want made at %d", again, err, g.CreatedAt)
	}
	user := crypto.PubkeyToAddress(testKey(t).PublicKey)
	if got := f.LogReaders(user); len(got) != 1 || got[0].Reader != granteeB {
		t.Fatalf("the fake holds %+v for %s, want the client's key's grant", got, user.Hex())
	}
	for _, wantRevoked := range []bool{true, false} {
		if revoked, err := c.RevokeLogReader(ctx, granteeB, []byte("zg-kv")); err != nil || revoked != wantRevoked {
			t.Fatalf("RevokeLogReader = %v, %v; want %v", revoked, err, wantRevoked)
		}
	}
	if got := f.LogReaders(user); len(got) != 0 {
		t.Fatalf("after the revoke the fake holds %+v, want none", got)
	}
}

// LG-19: a listing signs each page's statement and walks every page, in
// (reader, label) order.
func TestListLogReadersOverTheRelayer(t *testing.T) {
	f := relayfake.New(t)
	f.LogReadersPage = 1
	c := client(t, f.URL())
	ctx := context.Background()
	b, err := c.GrantLogReader(ctx, granteeB, []byte("zg-kv"))
	if err != nil {
		t.Fatal(err)
	}
	a, err := c.GrantLogReader(ctx, granteeA, []byte("app"))
	if err != nil {
		t.Fatal(err)
	}
	want := []transfer.LogReaderGrant{
		{Reader: granteeA, Label: []byte("app"), CreatedAt: a.CreatedAt},
		{Reader: granteeB, Label: []byte("zg-kv"), CreatedAt: b.CreatedAt},
	}
	got, err := c.ListLogReaders(ctx)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("ListLogReaders = %+v, %v; want %+v, over two pages", got, err, want)
	}
	if calls := f.Calls(); calls[len(calls)-1] != "log readers" || calls[len(calls)-2] != "log readers" {
		t.Errorf("calls %v, want the two pages last", calls)
	}
}

// LG-17: a grant to a malformed reader, or with no label, is the relayer's
// 400, InvalidArgument, made once.
func TestGrantLogReaderRefused(t *testing.T) {
	f := relayfake.New(t)
	for _, c := range []struct {
		reader string
		label  []byte
	}{{"ABC", []byte("zg-kv")}, {granteeA, nil}} {
		_, err := client(t, f.URL()).GrantLogReader(context.Background(), c.reader, c.label)
		var e *Error
		if !errors.As(err, &e) || e.Status != http.StatusBadRequest || e.Transient() {
			t.Fatalf("GrantLogReader(%s, %q) = %v, want a final 400", c.reader, c.label, err)
		}
	}
}

// LG-22: the relayer's 403 NOT_A_LOG_READER is final, made once, and its
// status carries the layout's refusal.
func TestNotALogReaderIsFinal(t *testing.T) {
	url, n := scriptSigned(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"code":"PermissionDenied","reason":"NOT_A_LOG_READER","message":"not a log reader","retry":false}`))
	})
	_, err := client(t, url).ListUploads(context.Background(), []byte("zg-kv"), 0, 0)
	var e *Error
	if !errors.As(err, &e) || e.Status != http.StatusForbidden || e.Transient() || n.Load() != 1 {
		t.Fatalf("ListUploads = %v after %d requests, want the final refusal, made once", err, n.Load())
	}
	if r, ok := placement.RefusalOf(err); !ok || r.GetReason() != layoutv1.RefusalReason_REFUSAL_REASON_NOT_A_LOG_READER || r.GetRetry() {
		t.Errorf("the refusal's status carries %v, want NOT_A_LOG_READER, not retried", r)
	}
}
