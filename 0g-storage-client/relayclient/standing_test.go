package relayclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/internal/relayfake"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relaywire"
)

// The account service's ids of an account, a key and a principal.
const (
	acctA  = "0193a8f0-6c1e-7a00-8000-00000000000a"
	keyB   = "0193a8f0-6c1e-7a00-8000-00000000000b"
	princC = "0193a8f0-6c1e-7a00-8000-00000000000c"
)

// Standing is signed by the client's key (storage-accounts-design.md §6,
// §13): GET /v1/standing whose signature recovers, as a Standing statement,
// to the key, answered with that key's standing as a transfer.Standing, the
// type the layout's answer takes too: a stop's reset as a time, no budget
// bounding it as no allowance, an unpaid account's clock as times, an owner's
// payer figures as a PayerStanding. A client without a key asks nothing.
func TestStandingIsSignedByTheKey(t *testing.T) {
	f := relayfake.New(t)
	c := client(t, f.URL())
	addr := crypto.PubkeyToAddress(c.key.PublicKey)
	zero := int64(0)
	f.Standings = map[common.Address]relaywire.Standing{addr: {AccountID: acctA, PrincipalID: princC, KeyID: keyB,
		Verdict: "stop", Reason: "key_budget", ResetsAt: 1_800_086_400, AllowanceMicros: &zero,
		UnpaidSince: 1_800_000_000, ReclaimAt: 1_800_007_200, EmailBound: true}}
	s, err := c.Standing(context.Background())
	want := transfer.Standing{AccountID: acctA, PrincipalID: princC, KeyID: keyB, Verdict: "stop", Reason: "key_budget",
		ResetsAt: time.Unix(1_800_086_400, 0), AllowanceMicros: &zero,
		UnpaidSince: time.Unix(1_800_000_000, 0), ReclaimAt: time.Unix(1_800_007_200, 0), EmailBound: true}
	if err != nil || !reflect.DeepEqual(s, want) {
		t.Fatalf("Standing = %s, %v; want %s's standing %s", showStanding(s), err, addr.Hex(), showStanding(want))
	}
	if calls := f.Calls(); !slices.Contains(calls, "standing") {
		t.Errorf("calls %v: want a standing", calls)
	}

	f.Standings[addr] = relaywire.Standing{AccountID: acctA, PrincipalID: princC, KeyID: keyB, Verdict: "serve"}
	want = transfer.Standing{AccountID: acctA, PrincipalID: princC, KeyID: keyB, Verdict: "serve"}
	if s, err := c.Standing(context.Background()); err != nil || !reflect.DeepEqual(s, want) {
		t.Errorf("Standing without an allowance = %s, %v; want %s, AllowanceMicros nil", showStanding(s), err, showStanding(want))
	}

	// An owner of an account that pays for itself also reads its payer's
	// figures.
	f.Standings[addr] = relaywire.Standing{AccountID: acctA, PrincipalID: princC, KeyID: keyB, Verdict: "serve",
		Payer: &relaywire.PayerStanding{PayerID: acctA, LiveMicros: 10_500_000, RecurringMicros: 1_250_000, RunwaySecs: 725_760}}
	want = transfer.Standing{AccountID: acctA, PrincipalID: princC, KeyID: keyB, Verdict: "serve",
		Payer: &transfer.PayerStanding{PayerID: acctA, LiveMicros: 10_500_000, RecurringMicros: 1_250_000, RunwaySecs: 725_760}}
	if s, err := c.Standing(context.Background()); err != nil || !reflect.DeepEqual(s, want) {
		t.Errorf("an owner's Standing = %s, %v; want %s, the payer's figures", showStanding(s), err, showStanding(want))
	}

	keyless, err := New(f.URL(), nil, relayfake.Domain, fast)
	if err != nil {
		t.Fatal(err)
	}
	before := len(f.Calls())
	if _, err := keyless.Standing(context.Background()); err == nil || len(f.Calls()) != before {
		t.Errorf("a keyless Standing = %v after %d requests; want an error before any", err, len(f.Calls())-before)
	}
}

// A standing that fails transfer.Standing.Check is malformed, as the TS SDK
// refuses it: the CLI would print it as the key's standing. Each row carries
// the three ids, so it pins its own fault.
func TestStandingRefusesAMalformedAnswer(t *testing.T) {
	f := relayfake.New(t)
	c := client(t, f.URL())
	addr := crypto.PubkeyToAddress(c.key.PublicKey)
	negative := int64(-1)
	for name, bad := range map[string]relaywire.Standing{
		"verdict maybe":         {Verdict: "maybe"},
		"no verdict":            {},
		"a negative resetsAt":   {Verdict: "stop", Reason: "no_funds", ResetsAt: -1},
		"a negative allowance":  {Verdict: "serve", AllowanceMicros: &negative},
		"a serve with no_funds": {Verdict: "serve", Reason: "no_funds"},
		"a negative recurring":  {Verdict: "serve", Payer: &relaywire.PayerStanding{PayerID: acctA, RecurringMicros: -1}},
		"half a clock":          {Verdict: "stop", Reason: "no_funds", UnpaidSince: 1_800_000_000},
	} {
		bad.AccountID, bad.PrincipalID, bad.KeyID = acctA, princC, keyB
		f.Standings = map[common.Address]relaywire.Standing{addr: bad}
		if s, err := c.Standing(context.Background()); !errors.Is(err, ErrMalformedAnswer) {
			t.Errorf("%s: Standing = %s, %v; want ErrMalformedAnswer", name, showStanding(s), err)
		}
	}
}

// Prices is an open read (storage-accounts-design.md §9, §13): GET
// /v1/prices from a client without a key, answered with the prices in effect
// and the copies as a transfer.Prices, the type the layout's answer takes
// too; a refusal is the *Error it came as.
func TestPrices(t *testing.T) {
	f := relayfake.New(t)
	f.Prices = relaywire.Prices{StorageMicrosPerTiBHour: 13_700, HotMicrosPerGiB: 50_000, Replicas: 5}
	keyless, err := New(f.URL(), nil, relayfake.Domain, fast)
	if err != nil {
		t.Fatal(err)
	}
	want := transfer.Prices{StorageMicrosPerTiBHour: 13_700, HotMicrosPerGiB: 50_000, Replicas: 5}
	if p, err := keyless.Prices(context.Background()); err != nil || p != want {
		t.Fatalf("Prices = %+v, %v; want %+v", p, err, want)
	}
	if calls := f.Calls(); !slices.Equal(calls, []string{"prices"}) {
		t.Errorf("calls %v: want one prices", calls)
	}

	// Before a price is recorded the relayer answers 503 no_price, which
	// Prices rides out.
	f.PricesRefuse = &relayfake.Refusal{Status: 503, Code: "Unavailable", Retry: true, AccountReason: "no_price"}
	f.PricesRefuseTimes = 2
	before := len(f.Calls())
	if p, err := keyless.Prices(context.Background()); err != nil || p != want {
		t.Fatalf("Prices after two no_price = %+v, %v; want %+v", p, err, want)
	}
	if calls := f.Calls()[before:]; !slices.Equal(calls, []string{"prices", "prices", "prices"}) {
		t.Errorf("calls %v: want three prices, two refused no_price", calls)
	}

	f.PricesRefuse = &relayfake.Refusal{Status: 403, Code: "PermissionDenied"}
	var e *Error
	if p, err := keyless.Prices(context.Background()); !errors.As(err, &e) || e.Status != 403 {
		t.Errorf("a refused Prices = %+v, %v; want an *Error of status 403", p, err)
	}
}

// showStanding is s with its allowance and payer's figures written out, not
// as pointers, for a failure message.
func showStanding(s transfer.Standing) string {
	b, err := json.Marshal(s)
	if err != nil {
		return fmt.Sprintf("%+v", s)
	}
	return string(b)
}
