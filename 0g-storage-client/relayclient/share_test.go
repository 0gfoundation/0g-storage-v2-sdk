package relayclient

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/internal/relayfake"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
)

// mustParse is the grant s encodes.
func mustParse(t *testing.T, s string) relayauth.Grant {
	t.Helper()
	g, err := relayauth.ParseGrant(s)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// A share is a Read grant of 24 hours by default, at most 7 days, with its
// link, the hash in lower-case hex without 0x (private-reads-design.md
// §8.2, §12.1).
func TestShareSignsGrantsWithinTheirBounds(t *testing.T) {
	f := relayfake.New(t)
	h := uploaded(t, f, []byte("the quick brown fox"))
	c := client(t, f.URL())
	l, err := c.Share(context.Background(), h, 0)
	if err != nil {
		t.Fatal(err)
	}
	g := mustParse(t, l.Grant)
	if g.Object || !bytes.Equal(g.Hash[:], h) || g.ExpiresAt-g.SignedAt != 86400 || !l.ExpiresAt.Equal(time.Unix(int64(g.ExpiresAt), 0)) {
		t.Fatalf("Share(h, 0) = %+v, %+v; want a Read grant of h for 86400 s", l, g)
	}
	if want := f.URL() + "/v1/files/" + hex.EncodeToString(h) + "?grant=" + l.Grant; l.URL != want || len(l.Grant) != relayauth.GrantEncodedLen {
		t.Fatalf("link %q; want %q with a %d-character grant", l.URL, want, relayauth.GrantEncodedLen)
	}
	if l, err := c.Share(context.Background(), h, relayauth.MaxGrantLife); err != nil || mustParse(t, l.Grant).ExpiresAt-mustParse(t, l.Grant).SignedAt != 604800 {
		t.Fatalf("Share(h, 7 days) = %v; want a week's grant", err)
	}
	before := len(f.Calls())
	for _, d := range []time.Duration{relayauth.MaxGrantLife + time.Second, -time.Second, 500 * time.Millisecond} {
		if _, err := c.Share(context.Background(), h, d); !errors.Is(err, ErrShareExpiry) {
			t.Errorf("Share(h, %s) = %v; want ErrShareExpiry", d, err)
		}
	}
	if len(f.Calls()) != before {
		t.Fatal("a refused expiry asked the relayer")
	}
}

func TestShareObjectIsReadObject(t *testing.T) {
	f := relayfake.New(t)
	id := uploaded(t, f, []byte("an object's piece list"))
	l, err := client(t, f.URL()).ShareObject(context.Background(), id, 0)
	if err != nil {
		t.Fatal(err)
	}
	if g := mustParse(t, l.Grant); !g.Object || !bytes.Equal(g.Hash[:], id) || l.URL != f.URL()+"/v1/files/"+hex.EncodeToString(id)+"?grant="+l.Grant {
		t.Fatalf("ShareObject = %+v, %+v; want a ReadObject grant of the id, linked", l, g)
	}
}

func TestShareDefaultFollowsOptions(t *testing.T) {
	f := relayfake.New(t)
	h := uploaded(t, f, []byte("the quick brown fox"))
	l, err := client(t, f.URL(), func(o *Options) { o.ShareExpiry = time.Hour }).Share(context.Background(), h, 0)
	if err != nil || mustParse(t, l.Grant).ExpiresAt-mustParse(t, l.Grant).SignedAt != 3600 {
		t.Fatalf("Share(h, 0) with ShareExpiry 1 h = %+v, %v; want an hour's grant", l, err)
	}
}

// The link a share answers parses back: one grant parameter, which
// recovers to the sharing key under the client's domain.
func TestShareLinkParsesBack(t *testing.T) {
	f := relayfake.New(t)
	h := uploaded(t, f, []byte("the quick brown fox"))
	l, err := client(t, f.URL()).Share(context.Background(), h, 0)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(l.URL)
	if err != nil || u.Path != "/v1/files/"+hex.EncodeToString(h) || len(u.Query()["grant"]) != 1 {
		t.Fatalf("link %q; want one grant on the file's path", l.URL)
	}
	signer, err := mustParse(t, u.Query().Get("grant")).Signer(relayfake.Domain)
	if err != nil || signer != crypto.PubkeyToAddress(testKey(t).PublicKey) {
		t.Fatalf("the link's grant recovers to %s, %v; want the test key", signer, err)
	}
}

// A share is signed under the client's domain only once the relayer is
// found to name it.
func TestShareChecksTheRelayersDomain(t *testing.T) {
	f := relayfake.New(t)
	other := relayauth.Domain{ChainID: 1, VerifyingContract: relayfake.Domain.VerifyingContract}
	c, err := New(f.URL(), testKey(t), other, fast)
	if err != nil {
		t.Fatal(err)
	}
	if l, err := c.Share(context.Background(), make([]byte, 32), 0); !errors.Is(err, ErrDomainMismatch) || l.Grant != "" {
		t.Fatalf("Share = %+v, %v; want ErrDomainMismatch and no grant", l, err)
	}
}

// A grant for a file is signed past the file's last cutoff from EndLinks,
// so one shared right after it, or by a clock behind the layout's, is not
// dead on arrival (§6.4); another file's is signed at the clock.
func TestGrantsAreSignedAfterTheLastCutoff(t *testing.T) {
	f := relayfake.New(t)
	h := uploaded(t, f, []byte("the quick brown fox"))
	h2 := uploaded(t, f, []byte("jumps over the lazy dog"))
	n := time.Unix(time.Now().Unix(), 0)
	var offset atomic.Int64
	c := client(t, f.URL(), func(o *Options) { o.Now = func() time.Time { return n.Add(time.Duration(offset.Load())) } })
	ctx := context.Background()
	g, err := c.EndLinks(ctx, h)
	if err != nil || g.Cutoff.Unix() != n.Unix() {
		t.Fatalf("EndLinks = %+v, %v; want the cutoff %d", g, err, n.Unix())
	}
	cut := uint64(n.Unix())
	for _, row := range []struct {
		hash   []byte
		offset time.Duration
		want   uint64
	}{{h, -5 * time.Second, cut + 1}, {h, 0, cut + 1}, {h, 10 * time.Second, cut + 10}, {h2, -5 * time.Second, cut - 5}} {
		offset.Store(int64(row.offset))
		l, err := c.Share(ctx, row.hash, 0)
		if err != nil || mustParse(t, l.Grant).SignedAt != row.want {
			t.Fatalf("Share at %s = %v, signed at %d; want %d", row.offset, err, mustParse(t, l.Grant).SignedAt, row.want)
		}
	}
}
