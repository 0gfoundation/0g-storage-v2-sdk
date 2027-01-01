package transfer

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/placement"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// The account service's ids of an account, a key and a principal.
const (
	acctA  = "0193a8f0-6c1e-7a00-8000-00000000000a"
	keyB   = "0193a8f0-6c1e-7a00-8000-00000000000b"
	princC = "0193a8f0-6c1e-7a00-8000-00000000000c"
)

// standingLayout is a fake layout answering GetStanding with answer, after
// the first fails calls answer Unavailable, as a restarting layout does.
func standingLayout(answer *layoutv1.GetStandingResponse, fails int) *fakeLayout {
	srv := &fakeLayout{}
	srv.onGetStanding = func(*layoutv1.GetStandingRequest) (*layoutv1.GetStandingResponse, error) {
		if len(srv.standingReqs) <= fails {
			return nil, status.Error(codes.Unavailable, "layout restarting")
		}
		return answer, nil
	}
	return srv
}

// GetStanding asks the layout for the key's standing, rides out a layout
// restart, and reads the answer: the three ids, the verdict, a stop's reason
// and when it lifts, the allowance, nil when no budget bounds the key, an
// unpaid account's clock, and whether an email is bound. A
// verdict that is neither serve nor stop is no standing. An owner's answer
// carries the payer's figures; anyone else's, none.
func TestGetStandingReadsTheLayoutsAnswer(t *testing.T) {
	zero := int64(0)
	srv := standingLayout(&layoutv1.GetStandingResponse{AccountId: acctA, PrincipalId: princC, KeyId: keyB,
		Verdict: "stop", Reason: "account_budget", ResetsAt: 1_800_086_400, AllowanceMicros: &zero,
		UnpaidSince: 1_800_000_000, ReclaimAt: 1_800_007_200, EmailBound: true}, 1)
	got, err := GetStanding(context.Background(), serveLayout(t, srv), testUser, listOpts)
	want := Standing{AccountID: acctA, PrincipalID: princC, KeyID: keyB, Verdict: "stop", Reason: "account_budget",
		ResetsAt: time.Unix(1_800_086_400, 0), AllowanceMicros: &zero,
		UnpaidSince: time.Unix(1_800_000_000, 0), ReclaimAt: time.Unix(1_800_007_200, 0), EmailBound: true}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("GetStanding = %s, %v; want %s", show(got), err, show(want))
	}
	asked := &layoutv1.GetStandingRequest{User: testUser}
	if len(srv.standingReqs) != 2 || !proto.Equal(srv.standingReqs[1], asked) {
		t.Fatalf("requests = %v, want %v, retried once", srv.standingReqs, asked)
	}

	srv = standingLayout(&layoutv1.GetStandingResponse{AccountId: acctA, PrincipalId: princC, KeyId: keyB, Verdict: "serve"}, 0)
	got, err = GetStanding(context.Background(), serveLayout(t, srv), testUser, listOpts)
	want = Standing{AccountID: acctA, PrincipalID: princC, KeyID: keyB, Verdict: "serve"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("GetStanding = %s, %v; want %s, no allowance", show(got), err, show(want))
	}

	// An owner of an account that pays for itself also reads its payer's
	// figures, the runway as the layout reckons it.
	srv = standingLayout(&layoutv1.GetStandingResponse{AccountId: acctA, PrincipalId: princC, KeyId: keyB, Verdict: "serve",
		Payer: &layoutv1.PayerStanding{PayerId: acctA, LiveMicros: 10_500_000, RecurringMicros: 1_250_000, RunwaySecs: 725_760}}, 0)
	got, err = GetStanding(context.Background(), serveLayout(t, srv), testUser, listOpts)
	want = Standing{AccountID: acctA, PrincipalID: princC, KeyID: keyB, Verdict: "serve",
		Payer: &PayerStanding{PayerID: acctA, LiveMicros: 10_500_000, RecurringMicros: 1_250_000, RunwaySecs: 725_760}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("GetStanding = %s, %v; want %s, the payer's figures", show(got), err, show(want))
	}

	srv = standingLayout(&layoutv1.GetStandingResponse{AccountId: acctA, PrincipalId: princC, KeyId: keyB, Verdict: "maybe"}, 0)
	if got, err := GetStanding(context.Background(), serveLayout(t, srv), testUser, listOpts); err == nil {
		t.Fatalf("GetStanding = %s, want an error for the verdict maybe", show(got))
	}
}

// Check refuses what is no standing, a negative recurring cost or runway and
// half an unpaid clock among them, and passes a serve or a stop as the layout
// answers them, a negative live balance too.
func TestStandingCheck(t *testing.T) {
	one, minusOne := int64(1), int64(-1)
	for name, s := range map[string]Standing{
		"no account id":           {Verdict: "serve"},
		"the verdict maybe":       {AccountID: acctA, Verdict: "maybe"},
		"a stop without a reason": {AccountID: acctA, Verdict: "stop"},
		"a serve with a reason":   {AccountID: acctA, Verdict: "serve", Reason: "no_funds"},
		"a negative allowance":    {AccountID: acctA, Verdict: "serve", AllowanceMicros: &minusOne},
		"a reset before 1970":     {AccountID: acctA, Verdict: "stop", Reason: "account_budget", ResetsAt: time.Unix(-1, 0)},
		"a negative recurring":    {AccountID: acctA, Verdict: "serve", Payer: &PayerStanding{PayerID: acctA, RecurringMicros: -1}},
		"a negative runway":       {AccountID: acctA, Verdict: "serve", Payer: &PayerStanding{PayerID: acctA, RunwaySecs: -1}},
		"unpaid, with no end":     {AccountID: acctA, Verdict: "stop", Reason: "no_funds", UnpaidSince: time.Unix(1_800_000_000, 0)},
		"an end before unpaid": {AccountID: acctA, Verdict: "stop", Reason: "no_funds",
			UnpaidSince: time.Unix(1_800_000_000, 0), ReclaimAt: time.Unix(1_799_999_999, 0)},
	} {
		if err := s.Check(); err == nil {
			t.Errorf("%s: Check passed %s, want an error", name, show(s))
		}
	}
	for name, s := range map[string]Standing{
		"a serve of allowance 1":    {AccountID: acctA, Verdict: "serve", AllowanceMicros: &one},
		"a serve with no allowance": {AccountID: acctA, Verdict: "serve"},
		// An owner in debt reads its balance (spec §15).
		"a no_funds stop in debt": {AccountID: acctA, Verdict: "stop", Reason: "no_funds",
			Payer:       &PayerStanding{PayerID: acctA, LiveMicros: -2_500_000},
			UnpaidSince: time.Unix(1_800_000_000, 0), ReclaimAt: time.Unix(1_800_007_200, 0)},
	} {
		if err := s.Check(); err != nil {
			t.Errorf("%s: Check = %v, want nil", name, err)
		}
	}
}

// GetPrices reads the prices in effect from the layout, and rides out its
// no_price refusal, while no price is recorded, for the wait budget only:
// then the refusal comes back for the caller to read.
func TestGetPricesReadsTheLayoutsAnswer(t *testing.T) {
	srv := &fakeLayout{onGetPrices: func(*layoutv1.GetPricesRequest) (*layoutv1.GetPricesResponse, error) {
		return &layoutv1.GetPricesResponse{WindowStart: 1_800_057_600, StorageMicrosPerTibHour: 13_700, HotMicrosPerGib: 50_000, Replicas: 3}, nil
	}}
	got, err := GetPrices(context.Background(), serveLayout(t, srv), listOpts)
	if want := (Prices{13_700, 50_000, 3}); err != nil || got != want {
		t.Fatalf("GetPrices = %+v, %v; want %+v", got, err, want)
	}

	srv = &fakeLayout{onGetPrices: func(*layoutv1.GetPricesRequest) (*layoutv1.GetPricesResponse, error) {
		return nil, placement.RefuseAccount(codes.Unavailable, "no_price", 0, "https://console.example", "no price recorded yet")
	}}
	opts := listOpts
	opts.ControlPlaneWait = 50 * time.Millisecond
	start := time.Now()
	_, err = GetPrices(context.Background(), serveLayout(t, srv), opts)
	if r, ok := placement.RefusalOf(err); !ok || r.GetAccountReason() != "no_price" {
		t.Fatalf("GetPrices = %v, want the no_price refusal", err)
	}
	if waited := time.Since(start); waited < opts.ControlPlaneWait || len(srv.pricesReqs) < 2 {
		t.Fatalf("refused after %v and %d asks, want the %v wait spent retrying", waited, len(srv.pricesReqs), opts.ControlPlaneWait)
	}
}

// show is s with its allowance and payer's figures written out, not as
// pointers, for a failure message.
func show(s Standing) string {
	b, err := json.Marshal(s)
	if err != nil {
		return fmt.Sprintf("%+v", s)
	}
	return string(b)
}
