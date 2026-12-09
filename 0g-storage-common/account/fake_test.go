package account_test

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account/accountfake"
)

// newKey is a fresh key and its address.
func newKey(t *testing.T) (*ecdsa.PrivateKey, common.Address) {
	t.Helper()
	k, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return k, crypto.PubkeyToAddress(k.PublicKey)
}

// waitFor waits up to 5 s for cond, checked every 5 ms; the test fails
// without it.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !cond(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no %s within 5 s", what)
		}
	}
}

// The client and the fake agree over HTTP. In a fake of DefaultConfig with
// the layout's key (lookup) and billing's (lookup, usage), a personal account
// a of 10 USD, its owner p and p's storage key k, and an event kept (another
// key of p revoked) so that no cursor is 0: the layout finds k by its
// address, serving, a stranger's address is ErrUnknownKey, and p's bundle
// has no key. The layout's report is 403 missing_scope, billing's applied;
// billing's account lookup and the layout's verdicts both give a's live
// balance as 10 USD less the item; a reclaim check is no; billing voids the
// item. Each lookup and verdicts call answers the head as it was asked. The
// layout's FeedLoop, from its key lookup's cursor, each poll waiting 200 ms,
// applies the key event of RevokeKey(k) and saves the head.
func TestClientAgainstTheFake(t *testing.T) {
	ctx := t.Context()
	layoutKey, layoutAddr := newKey(t)
	billingKey, billingAddr := newKey(t)
	_, user := newKey(t)
	_, stranger := newKey(t)
	_, other := newKey(t)
	cfg := accountfake.DefaultConfig()
	cfg.Keys = []accountfake.ProductKey{
		{Name: "layout", Address: layoutAddr, Scopes: []string{account.ScopeLookup}},
		{Name: "billing", Address: billingAddr, Scopes: []string{account.ScopeLookup, account.ScopeUsage}},
	}
	f := accountfake.New(cfg)
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	a := f.Account("personal")
	p := f.Principal(a, "member", "owner")
	k := f.Key(p, user, "storage")
	f.RevokeKey(f.Key(p, other, "storage"))
	f.SetBalance(a, 10_000_000)
	layout, err := account.New(account.Config{URL: srv.URL, Key: layoutKey})
	billing, err2 := account.New(account.Config{URL: srv.URL, Key: billingKey})
	if err := errors.Join(err, err2); err != nil {
		t.Fatal(err)
	}

	head := f.Head()
	b, cursor, err := layout.Key(ctx, user)
	if err != nil || b.Key == nil || b.Key.ID != k || head == 0 || cursor != head || b.Verdict.Verdict != account.VerdictServe {
		t.Fatalf("the layout's key lookup: %+v at %d, %q, %v; want k %s at the head %d, above 0, serving", b.Key, cursor,
			b.Verdict.Verdict, err, k, head)
	}
	if _, _, err := layout.Key(ctx, stranger); !errors.Is(err, account.ErrUnknownKey) {
		t.Fatalf("the layout's key lookup of a stranger's address: %v; want ErrUnknownKey", err)
	}
	head = f.Head()
	if ps, at, err := layout.Principals(ctx, []string{p}); err != nil || len(ps) != 1 || ps[0].Principal.ID != p ||
		ps[0].Key != nil || at != head {
		t.Fatalf("the layout's principal lookup of p: %d bundles at %d, %v; want p's alone, of no key, at the head %d",
			len(ps), at, err, head)
	}

	// a's files, as the billing worker reports held data (spec §8.1): over
	// yesterday's first hour, UTC, 1 TiB-hour at 25 000 µ$, Pay's rounding.
	day := time.Now().Unix()/86_400*86_400 - 86_400
	item := account.Item{EventID: strings.Repeat("e", 64), WindowStart: day, WindowEnd: day + 3600, AccountID: a,
		PrincipalID: p, Resource: "files", SKU: "storage", Unit: "tib-hours", QuantityMicros: 1_000_000, RateMicros: 25_000}
	if item.AmountMicros, err = account.Round(item.QuantityMicros, item.RateMicros); err != nil {
		t.Fatal(err)
	}
	var refused *account.Error
	if _, err := layout.Report(ctx, []account.Item{item}); !errors.As(err, &refused) ||
		refused.Status != http.StatusForbidden || refused.Code != "missing_scope" {
		t.Fatalf("the layout's report: %v; want 403 missing_scope", err)
	}
	if r, err := billing.Report(ctx, []account.Item{item}); err != nil || r.Outcomes[0].Outcome != account.OutcomeApplied {
		t.Fatalf("billing's report: %+v, %v; want the item applied", r.Outcomes, err)
	}
	head = f.Head()
	entries, at, err := billing.Accounts(ctx, []string{a})
	if err != nil || len(entries) != 1 || at != head {
		t.Fatalf("billing's account lookup of a: %d entries at %d, %v; want a's at the head %d", len(entries), at, err, head)
	}
	head = f.Head()
	verdicts, at, err := layout.Verdicts(ctx, []account.VerdictEntry{{AccountID: a}})
	if err != nil || len(verdicts) != 1 || at != head {
		t.Fatalf("the layout's verdicts of a: %d at %d, %v; want a's at the head %d", len(verdicts), at, err, head)
	}
	if live := 10_000_000 - item.AmountMicros; entries[0].Verdict.LiveMicros != live || verdicts[0].LiveMicros != live {
		t.Fatalf("a's live balance: %d by billing's account lookup, %d by the layout's verdicts; want %d by both",
			entries[0].Verdict.LiveMicros, verdicts[0].LiveMicros, live)
	}
	if r, err := layout.ReclaimCheck(ctx, a); err != nil || r != account.ReclaimNo {
		t.Fatalf("the layout's reclaim check of a: %q, %v; want no", r, err)
	}
	if v, err := billing.Void(ctx, []string{item.EventID}); err != nil || v.Outcomes[0].Outcome != account.OutcomeVoided {
		t.Fatalf("billing's void of the item: %+v, %v; want it voided", v.Outcomes, err)
	}

	var mu sync.Mutex // guards saved and applied, which the loop's hooks keep
	saved, applied := cursor, []account.Event(nil)
	loop := &account.FeedLoop{Client: layout, Wait: 200 * time.Millisecond,
		Load: func(context.Context) (account.Cursor, error) { mu.Lock(); defer mu.Unlock(); return saved, nil },
		Save: func(_ context.Context, c account.Cursor) error { mu.Lock(); defer mu.Unlock(); saved = c; return nil },
		Apply: func(_ context.Context, events []account.Event) error {
			mu.Lock()
			defer mu.Unlock()
			applied = append(applied, events...)
			return nil
		},
		Gone: func(_ context.Context, head account.Cursor, _ bool) error {
			t.Errorf("the feed loop: 410 cursor_gone, the head %d", head)
			return nil
		},
		Polled: func(err error) {
			if err != nil {
				t.Errorf("the feed loop's poll: %v", err)
			}
		},
	}
	ran := make(chan error, 1)
	go func() { ran <- loop.Run(ctx) }()
	t.Cleanup(func() { // after ctx ends, before srv closes
		if err := <-ran; !errors.Is(err, context.Canceled) {
			t.Errorf("the feed loop ended with %v; want context.Canceled", err)
		}
	})
	// Its first poll answered at 200 ms with no event, its second waits.
	waitFor(t, "second poll", func() bool { return f.Calls("GET /v1/feed") >= 2 })
	f.RevokeKey(k)
	waitFor(t, "key event of k applied and the head saved", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return saved == f.Head() && slices.ContainsFunc(applied, func(e account.Event) bool {
			return e.Kind == account.KindKey && e.ID == k
		})
	})
}
