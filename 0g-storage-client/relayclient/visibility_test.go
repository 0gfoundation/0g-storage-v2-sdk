package relayclient

import (
	"context"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/internal/relayfake"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
)

// intoASecond sleeps until 50 ms into the next second, so the calls after
// it sign within one second.
func intoASecond() {
	now := time.Now()
	time.Sleep(now.Truncate(time.Second).Add(time.Second + 50*time.Millisecond).Sub(now))
}

// Publishing answers the owner's link, the hash in lower-case hex without
// 0x (private-reads-design.md §8.2); the statement is a Publish of the hash.
func TestSetPublicReturnsOwnerLink(t *testing.T) {
	f := relayfake.New(t)
	h := uploaded(t, f, []byte("the quick brown fox"))
	c := client(t, f.URL())
	p, err := c.SetPublic(context.Background(), h, true, transfer.OwnerPays)
	acct := relayfake.AccountID(crypto.PubkeyToAddress(testKey(t).PublicKey))
	want := f.URL() + "/v1/files/" + hex.EncodeToString(h) + "?owner=" + acct
	if err != nil || !p.Public || p.Object || p.AccountID != acct || p.PaidBy != acct || p.Link != want {
		t.Fatalf("SetPublic = %+v, %v; want public, account %s paying, link %s", p, err, acct, want)
	}
	if asks := f.VisibilityAsks(); len(asks) != 1 || asks[0].Kind != relayauth.Publish || asks[0].Hash != common.Hash(h) || asks[0].PaidBy != "owner" {
		t.Fatalf("asks %+v; want one Publish of the hash, paid by the owner", asks)
	}
}

// Without a payer each reader pays (paid-by-design.md §3): the statement
// says so, and the answer has no link, since a plain link to such a file is
// refused. A private file has no payer to name.
func TestAPublishWithoutAPayerIsPaidByItsReaders(t *testing.T) {
	f := relayfake.New(t)
	h := uploaded(t, f, []byte("the quick brown fox"))
	c := client(t, f.URL())
	ctx := context.Background()
	for name, publish := range map[string]func() (Published, error){
		"SetPublic":     func() (Published, error) { return c.SetPublic(ctx, h, true) },
		"PublishObject": func() (Published, error) { return c.PublishObject(ctx, h) },
	} {
		p, err := publish()
		if err != nil || !p.Public || p.PaidBy != "" || p.Link != "" || p.AccountID == "" {
			t.Errorf("%s = %+v, %v; want public, no payer, no link, its account", name, p, err)
		}
		if asks := f.VisibilityAsks(); asks[len(asks)-1].PaidBy != "" {
			t.Errorf("%s asked for payer %q", name, asks[len(asks)-1].PaidBy)
		}
	}
	asked := len(f.VisibilityAsks())
	if p, err := c.SetPublic(ctx, h, false, transfer.OwnerPays); err == nil || len(f.VisibilityAsks()) != asked {
		t.Errorf("unpublishing with a payer = %+v, %v; want it refused, nothing asked", p, err)
	}
}

func TestUnpublishIsDelete(t *testing.T) {
	f := relayfake.New(t)
	h := uploaded(t, f, []byte("the quick brown fox"))
	c := client(t, f.URL())
	if _, err := c.SetPublic(context.Background(), h, true); err != nil {
		t.Fatal(err)
	}
	p, err := c.SetPublic(context.Background(), h, false)
	if err != nil || p.Public || p.Object || p.Link != "" {
		t.Fatalf("SetPublic(false) = %+v, %v; want private with no link", p, err)
	}
	if asks := f.VisibilityAsks(); len(asks) != 2 || asks[1].Kind != relayauth.Unpublish {
		t.Fatalf("asks %+v; want a Publish then an Unpublish", asks)
	}
}

func TestPublishObjectSendsObjectTrue(t *testing.T) {
	f := relayfake.New(t)
	id := uploaded(t, f, []byte("an object's piece list"))
	p, err := client(t, f.URL()).PublishObject(context.Background(), id, transfer.OwnerPays)
	if err != nil || !p.Public || !p.Object || p.Link != f.URL()+"/v1/files/"+hex.EncodeToString(id)+"?owner="+p.AccountID {
		t.Fatalf("PublishObject = %+v, %v; want public as an object, with its owner link", p, err)
	}
	if asks := f.VisibilityAsks(); len(asks) != 1 || asks[0].Kind != relayauth.PublishObject {
		t.Fatalf("asks %+v; want one PublishObject", asks)
	}
}

func TestVisibilityOfNoSuchFileIsErrNoSuchFile(t *testing.T) {
	f := relayfake.New(t)
	if _, err := client(t, f.URL()).SetPublic(context.Background(), make([]byte, 32), true); !errors.Is(err, transfer.ErrNoSuchFile) {
		t.Fatalf("SetPublic of no file = %v; want transfer.ErrNoSuchFile", err)
	}
}

// A clock 20 minutes ahead is refused AUTHORIZATION_EXPIRED and corrected
// from the answer's Date; the refused signedAt, never applied, leaves the
// file's clock, so the next statement signs at the corrected clock.
func TestAFileStatementFromAClockAheadSignsAtTheCorrectedClock(t *testing.T) {
	f := relayfake.New(t)
	h := uploaded(t, f, []byte("the quick brown fox"))
	c := client(t, f.URL(), func(o *Options) { o.Now = func() time.Time { return time.Now().Add(20 * time.Minute) } })
	ctx := context.Background()
	if _, err := c.SetPublic(ctx, h, true); err != nil {
		t.Fatal(err)
	}
	if _, err := c.SetPublic(ctx, h, false); err != nil {
		t.Fatal(err)
	}
	asks, now := f.VisibilityAsks(), uint64(time.Now().Unix())
	calls := map[string]int{}
	for _, call := range f.Calls() {
		calls[call]++
	}
	if calls["publish"] != 2 || calls["unpublish"] != 1 {
		t.Fatalf("calls %v; want the Publish twice, refused then corrected, and the Unpublish once", f.Calls())
	}
	if len(asks) != 2 || asks[0].SignedAt > now || asks[1].SignedAt != asks[0].SignedAt+1 {
		t.Fatalf("asks %+v at %d; want the corrected clock, then one past it", asks, now)
	}
}

// Each file's statements carry a strictly increasing signedAt, a file's
// own: another file's starts at the clock (§5.3).
func TestVisibilityStatementsIncreasePerFile(t *testing.T) {
	f := relayfake.New(t)
	h := uploaded(t, f, []byte("the quick brown fox"))
	h2 := uploaded(t, f, []byte("jumps over the lazy dog"))
	c := client(t, f.URL())
	intoASecond()
	ctx := context.Background()
	for _, step := range []struct {
		hash   []byte
		public bool
	}{{h, true}, {h, false}, {h2, true}} {
		if _, err := c.SetPublic(ctx, step.hash, step.public); err != nil {
			t.Fatal(err)
		}
	}
	asks := f.VisibilityAsks()
	if len(asks) != 3 || asks[1].SignedAt != asks[0].SignedAt+1 || asks[2].SignedAt != asks[0].SignedAt {
		t.Fatalf("asks %+v; want H at t, H at t+1, H2 at t", asks)
	}
}

// Two goroutines' statements on one file never share a signedAt, which the
// layout would refuse the second of as out of order.
func TestConcurrentStatementsOnOneFileNeverShareASignedAt(t *testing.T) {
	f := relayfake.New(t)
	h := uploaded(t, f, []byte("the quick brown fox"))
	c := client(t, f.URL())
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = c.SetPublic(context.Background(), h, i%2 == 0)
		}()
	}
	wg.Wait()
	seen := map[uint64]bool{}
	for _, a := range f.VisibilityAsks() {
		if seen[a.SignedAt] {
			t.Fatalf("asks %+v share signedAt %d", f.VisibilityAsks(), a.SignedAt)
		}
		seen[a.SignedAt] = true
	}
}

// A client without a key asks nothing it would have to sign.
func TestKeylessClientSignsNothing(t *testing.T) {
	f := relayfake.New(t)
	c, err := New(f.URL(), nil, relayfake.Domain, fast)
	if err != nil {
		t.Fatal(err)
	}
	ctx, h := context.Background(), make([]byte, 32)
	calls := map[string]func() error{
		"SetPublic":     func() error { _, err := c.SetPublic(ctx, h, true); return err },
		"PublishObject": func() error { _, err := c.PublishObject(ctx, h); return err },
		"EndLinks":      func() error { _, err := c.EndLinks(ctx, h); return err },
		"Share":         func() error { _, err := c.Share(ctx, h, 0); return err },
		"ListFiles":     func() error { _, err := c.ListFiles(ctx, 0, 0); return err },
	}
	for name, call := range calls {
		if err := call(); !errors.Is(err, errNoKey) {
			t.Errorf("%s = %v; want errNoKey", name, err)
		}
	}
	if calls := f.Calls(); len(calls) != 0 {
		t.Fatalf("the relayer was asked %v", calls)
	}
}

// The public link's owner comes from the relayer's answer: one carrying &
// or # adds no query parameter and no fragment.
func TestPublicLinkEscapesTheAccountID(t *testing.T) {
	f := relayfake.New(t)
	f.AccountOf = func(common.Address) string { return "a&grant=x#y" }
	h := uploaded(t, f, []byte("the quick brown fox"))
	p, err := client(t, f.URL()).SetPublic(context.Background(), h, true, transfer.OwnerPays)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(p.Link)
	if err != nil || u.Fragment != "" || len(u.Query()) != 1 || u.Query().Get("owner") != "a&grant=x#y" {
		t.Fatalf("link %q; want one owner parameter, no fragment", p.Link)
	}
}

// sentAt records the signedAt of every visibility request f is sent, in
// order, refused or not.
func sentAt(f *relayfake.Relayer) func() []uint64 {
	var mu sync.Mutex
	var at []uint64
	f.OnRequest = func(req *http.Request) {
		if strings.HasSuffix(req.URL.Path, "/public") || strings.HasSuffix(req.URL.Path, "/grants") || strings.HasSuffix(req.URL.Path, "/payer") {
			s, _ := strconv.ParseUint(req.Header.Get("X-0G-Signed-At"), 10, 64)
			mu.Lock()
			at = append(at, s)
			mu.Unlock()
		}
	}
	return func() []uint64 { mu.Lock(); defer mu.Unlock(); return slices.Clone(at) }
}

// A statement refused AUTHORIZATION_MISMATCH is signed once more, at once,
// past the refusal's changedAt (§5.3, §12.1): a row an earlier process set
// ahead of its clock, or one changed at the edge of the window, which is
// re-sent unchanged, backing off, while it is refused AUTHORIZATION_EXPIRED.
// A mismatch with no changedAt takes the clock corrected from Date; a second
// mismatch is returned.
func TestVisibilityStatementsReSignPastChangedAt(t *testing.T) {
	mismatch := &relayfake.Refusal{Status: 401, Code: "PermissionDenied", Reason: "AUTHORIZATION_MISMATCH"}
	for _, row := range []struct {
		name      string
		changedAt uint64 // the row's, past t
		skew      time.Duration
		plan      func(n int, t uint64) *relayfake.VisibilityPlan // the n-th ask's
		ok        bool
		sends     func(t uint64, at []uint64) bool
	}{
		{name: "restarted ahead", changedAt: 1, ok: true, sends: func(t uint64, at []uint64) bool { return slices.Equal(at, []uint64{t, t + 2}) }},
		{name: "a later change", changedAt: 600, ok: true, sends: func(t uint64, at []uint64) bool { return slices.Equal(at, []uint64{t, t + 601}) }},
		{name: "the window's edge", changedAt: 900, ok: true, sends: func(t uint64, at []uint64) bool {
			return len(at) >= 3 && len(at) <= 8 && at[0] == t && !slices.ContainsFunc(at[1:], func(s uint64) bool { return s != t+901 })
		}},
		{name: "changedAt every time", plan: func(_ int, t uint64) *relayfake.VisibilityPlan {
			m := *mismatch
			m.ChangedAt = int64(t + 10)
			return &relayfake.VisibilityPlan{Refuse: &m}
		}, sends: func(_ uint64, at []uint64) bool { return len(at) == 2 }},
		{name: "no changedAt, Date not ahead", plan: func(n int, _ uint64) *relayfake.VisibilityPlan {
			if n > 0 {
				return nil
			}
			return &relayfake.VisibilityPlan{Refuse: mismatch}
		}, sends: func(_ uint64, at []uint64) bool { return len(at) == 1 }},
		{name: "no changedAt, Date ahead", skew: 5 * time.Second, ok: true, plan: func(n int, _ uint64) *relayfake.VisibilityPlan {
			if n > 0 {
				return nil
			}
			return &relayfake.VisibilityPlan{Refuse: mismatch}
		}, sends: func(t uint64, at []uint64) bool { return len(at) == 2 && at[1] >= t+4 && at[1] <= t+5 }},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := relayfake.New(t)
			h := uploaded(t, f, []byte("the quick brown fox"))
			c := client(t, f.URL(), func(o *Options) {
				o.Wait, o.Backoff, o.MaxBackoff = 5*time.Second, 200*time.Millisecond, 400*time.Millisecond
			})
			intoASecond()
			now := uint64(time.Now().Unix())
			if row.changedAt > 0 {
				f.SetVisibility(1, relayfake.FileVisibility{ChangedAt: int64(now + row.changedAt)})
			}
			f.Skew = row.skew
			n := 0
			if row.plan != nil {
				f.OnVisibility = func(*relayfake.Upload, relayauth.Kind) *relayfake.VisibilityPlan { n++; return row.plan(n-1, now) }
			}
			at := sentAt(f)
			start := time.Now()
			_, err := c.SetPublic(context.Background(), h, true)
			if (err == nil) != row.ok || !row.sends(now, at()) {
				t.Fatalf("SetPublic = %v, sent at %v from t %d; want ok %v", err, at(), now, row.ok)
			}
			if took := time.Since(start); row.changedAt > 0 && row.changedAt < 900 && took > 150*time.Millisecond {
				t.Fatalf("the re-sign took %s; want it sent at once", took)
			}
			if row.changedAt == 900 && time.Now().Before(time.Unix(int64(now)+1, 0)) {
				t.Fatal("the re-sign was accepted before the window reached it")
			}
		})
	}
}

// A second device whose clock is behind the change signs once more, past
// it (§5.3).
func TestASecondDeviceBehindTheChangeResignsOncePastChangedAt(t *testing.T) {
	f := relayfake.New(t)
	h := uploaded(t, f, []byte("the quick brown fox"))
	c1 := client(t, f.URL())
	c2 := client(t, f.URL(), func(o *Options) { o.Now = func() time.Time { return time.Now().Add(-5 * time.Second) } })
	intoASecond()
	ctx := context.Background()
	if _, err := c1.SetPublic(ctx, h, true); err != nil {
		t.Fatal(err)
	}
	T := f.VisibilityAsks()[0].SignedAt
	p, err := c2.SetPublic(ctx, h, false)
	asks := f.VisibilityAsks()[1:]
	if err != nil || p.Public || len(asks) != 2 || asks[0].SignedAt != T-5 || asks[1].SignedAt != T+1 || f.Visibility(1).ChangedAt != int64(T+1) {
		t.Fatalf("c2's SetPublic = %+v, %v, asks %+v; want T-5 refused, then T+1 applied (T %d)", p, err, asks, T)
	}
}

// A change whose reply was lost is retried with the same signedAt, which
// the relayer answers as a same-state success, and never re-signed.
func TestAVisibilityChangeWhoseReplyWasLostIsAnIdempotentSuccess(t *testing.T) {
	f := relayfake.New(t)
	h := uploaded(t, f, []byte("the quick brown fox"))
	c := client(t, f.URL(), func(o *Options) { o.Wait = 5 * time.Second })
	ctx := context.Background()
	if _, err := c.SetPublic(ctx, h, true); err != nil {
		t.Fatal(err)
	}
	lost := false
	f.OnVisibility = func(*relayfake.Upload, relayauth.Kind) *relayfake.VisibilityPlan {
		if lost {
			return nil
		}
		lost = true
		return &relayfake.VisibilityPlan{Applied: true, Refuse: &relayfake.Refusal{Status: 503, Code: "Unavailable", Retry: true, RetryAfter: 1}}
	}
	p, err := c.SetPublic(ctx, h, false)
	asks := f.VisibilityAsks()[1:]
	if err != nil || p.Public || len(asks) != 2 || asks[0].SignedAt != asks[1].SignedAt || f.Visibility(1).ChangedAt != int64(asks[0].SignedAt) {
		t.Fatalf("SetPublic(false) = %+v, %v, asks %+v; want two Unpublish asks at one signedAt, applied once", p, err, asks)
	}
}

// EndLinks ends a file's links and keeps its cutoff for Share; it warns when
// the deployment's clock, the answer's Date, is ahead of the signing clock,
// as grants signed in that gap stay open (§6.4).
func TestEndLinksWarnsWhenTheClockIsBehind(t *testing.T) {
	for _, skew := range []time.Duration{0, -5 * time.Second, 2 * time.Second} {
		f := relayfake.New(t)
		h := uploaded(t, f, []byte("the quick brown fox"))
		var warned []string
		c := client(t, f.URL(), func(o *Options) { o.Warn = func(msg string) { warned = append(warned, msg) } })
		f.Skew = skew
		g, err := c.EndLinks(context.Background(), h)
		if err != nil || g.FileID != 1 || g.Cutoff.Unix() != f.Visibility(1).GrantsCutoff || c.cutoff([32]byte(h)) != uint64(f.Visibility(1).GrantsCutoff) {
			t.Fatalf("skew %s: EndLinks = %+v, %v, kept %d; want the fake's cutoff %d kept", skew, g, err, c.cutoff([32]byte(h)), f.Visibility(1).GrantsCutoff)
		}
		if want := skew > 0; (len(warned) == 1) != want || want && (!strings.Contains(warned[0], hex.EncodeToString(h)) || !strings.Contains(warned[0], "behind")) {
			t.Fatalf("skew %s: warned %q; want a warning naming the file: %v", skew, warned, want)
		}
	}
	f := relayfake.New(t)
	if _, err := client(t, f.URL()).EndLinks(context.Background(), make([]byte, 32)); !errors.Is(err, transfer.ErrNoSuchFile) {
		t.Fatalf("EndLinks of no file = %v; want transfer.ErrNoSuchFile", err)
	}
}

// An end of links whose reply was lost is retried with the same signedAt,
// the cutoff it set.
func TestEndLinksWhoseReplyWasLostKeepsItsSignedAt(t *testing.T) {
	f := relayfake.New(t)
	h := uploaded(t, f, []byte("the quick brown fox"))
	c := client(t, f.URL(), func(o *Options) { o.Wait = 5 * time.Second })
	lost := false
	f.OnVisibility = func(*relayfake.Upload, relayauth.Kind) *relayfake.VisibilityPlan {
		if lost {
			return nil
		}
		lost = true
		return &relayfake.VisibilityPlan{Applied: true, Refuse: &relayfake.Refusal{Status: 503, Code: "Unavailable", Retry: true, RetryAfter: 1}}
	}
	g, err := c.EndLinks(context.Background(), h)
	asks := f.VisibilityAsks()
	if err != nil || len(asks) != 2 || asks[0].SignedAt != asks[1].SignedAt || f.Visibility(1).GrantsCutoff != int64(asks[0].SignedAt) || g.Cutoff.Unix() != int64(asks[0].SignedAt) {
		t.Fatalf("EndLinks = %+v, %v, asks %+v; want two asks at one signedAt, the cutoff", g, err, asks)
	}
}
