package sdk_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/crypto"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/placement"
	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/fakegate"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

// keyedGate starts a guarded fake gate admitting a fresh key, and a client
// signing with that key for the gate's instance under the testnet domain,
// unless opts give another WithKey.
func keyedGate(t *testing.T, g *fakegate.Gate, opts ...sdk.DialOption) *sdk.Client {
	t.Helper()
	key := testKey(t)
	g.Caller = crypto.PubkeyToAddress(key.PublicKey)
	addr := fakegate.Start(t, g)
	opts = append([]sdk.DialOption{sdk.WithInsecure(), sdk.WithKey(key, g.Domain, g.Operator)}, opts...)
	c, err := sdk.Dial(addr, opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

var stream0 [16]byte

// callers makes each of the instance's methods once through the SDK, by
// short name.
var callers = map[string]func(ctx context.Context, c *sdk.Client) error{
	"Status": func(ctx context.Context, c *sdk.Client) error { _, err := c.Status(ctx); return err },
	"Begin":  func(ctx context.Context, c *sdk.Client) error { _, err := c.Begin(ctx); return err },
	"Get":    func(ctx context.Context, c *sdk.Client) error { _, err := c.Get(ctx, stream0, []byte("k")); return err },
	"Scan": func(ctx context.Context, c *sdk.Client) error {
		it := c.Scan(ctx, stream0, sdk.ScanOptions{At: 1})
		for it.Next() {
		}
		return it.Err()
	},
	"Commit": func(ctx context.Context, c *sdk.Client) error {
		tx, err := c.Begin(ctx)
		if err != nil {
			return err
		}
		tx.Put(stream0, []byte("k"), []byte("v"))
		_, err = tx.Commit(ctx)
		return err
	},
	"CreateStream":  func(ctx context.Context, c *sdk.Client) error { _, err := c.CreateStream(ctx, "s"); return err },
	"GetStream":     func(ctx context.Context, c *sdk.Client) error { _, err := c.GetStream(ctx, stream0); return err },
	"GrantAdmin":    func(ctx context.Context, c *sdk.Client) error { _, err := c.GrantAdmin(ctx, stream0, "p"); return err },
	"RenounceAdmin": func(ctx context.Context, c *sdk.Client) error { _, err := c.RenounceAdmin(ctx, stream0); return err },
	"GrantWriter":   func(ctx context.Context, c *sdk.Client) error { _, err := c.GrantWriter(ctx, stream0, "p"); return err },
	"RevokeWriter": func(ctx context.Context, c *sdk.Client) error {
		_, err := c.RevokeWriter(ctx, stream0, "p")
		return err
	},
	"SetWriterCap": func(ctx context.Context, c *sdk.Client) error {
		_, err := c.SetWriterCap(ctx, stream0, "p", 1)
		return err
	},
	"RevokeAdmin": func(ctx context.Context, c *sdk.Client) error { _, err := c.RevokeAdmin(ctx, stream0, "p"); return err },
	"OfferOwnership": func(ctx context.Context, c *sdk.Client) error {
		_, err := c.OfferOwnership(ctx, stream0, "a")
		return err
	},
	"WithdrawOffer":   func(ctx context.Context, c *sdk.Client) error { _, err := c.WithdrawOffer(ctx, stream0); return err },
	"AcceptOwnership": func(ctx context.Context, c *sdk.Client) error { _, err := c.AcceptOwnership(ctx, stream0); return err },
	"DropStream":      func(ctx context.Context, c *sdk.Client) error { _, err := c.DropStream(ctx, stream0); return err },
}

// §4.2, §10.1, test 23: every method the instance serves, drawn from its
// service descriptor, is signed by the key for the instance, over the
// bytes it sent: the gate recovers the key from the statement it rebuilds
// and its body check passes.
func TestEveryMethodIsSignedOverTheBytesItSends(t *testing.T) {
	g := &fakegate.Gate{}
	c := keyedGate(t, g)
	ctx := context.Background()
	desc := kvinstancev1.Instance_ServiceDesc
	var names []string
	for _, m := range desc.Methods {
		names = append(names, m.MethodName)
	}
	for _, s := range desc.Streams {
		names = append(names, s.StreamName)
	}
	for _, name := range names {
		call, ok := callers[name]
		if !ok {
			t.Errorf("no caller for %s: a method the SDK does not sign", name)
			continue
		}
		before := len(g.Seen())
		if err := call(ctx, c); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		for _, a := range g.Seen()[before:] {
			if !a.Signed || a.Code != codes.OK {
				t.Errorf("%s: the gate saw %s signed %v, answered %s", name, a.Method, a.Signed, a.Code)
			}
		}
	}
}

// §10: a client without a key sends no x-0g-* entry; a guarded instance
// refuses it UNAUTHENTICATED, an open one serves it.
func TestAClientWithoutAKeySignsNothing(t *testing.T) {
	open := &fakegate.Gate{Open: true}
	c, err := sdk.Dial(fakegate.Start(t, open), sdk.WithInsecure())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Begin(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := open.Seen(); len(s) != 1 || s[0].Signed {
		t.Fatalf("the open gate saw %+v; want one unsigned Begin", s)
	}
	guarded := &fakegate.Gate{}
	c2, err := sdk.Dial(fakegate.Start(t, guarded), sdk.WithInsecure())
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	if _, err := c2.Begin(context.Background()); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("an unsigned Begin at a guarded gate = %v; want UNAUTHENTICATED", err)
	}
}

// §4.2, test 22: each Commit attempt carries 16 random bytes of salt in its
// header, never the same twice.
func TestEachCommitAttemptCarriesAFreshSalt(t *testing.T) {
	g := &fakegate.Gate{}
	c := keyedGate(t, g)
	for range 3 {
		if err := callers["Commit"](context.Background(), c); err != nil {
			t.Fatal(err)
		}
	}
	var salts [][]byte
	for _, a := range g.Seen() {
		if strings.HasSuffix(a.Method, "/Commit") {
			if len(a.Salt) != 16 {
				t.Fatalf("a Commit header's salt is %d bytes, want 16", len(a.Salt))
			}
			for _, s := range salts {
				if bytes.Equal(s, a.Salt) {
					t.Fatal("two Commit headers carry the same salt")
				}
			}
			salts = append(salts, a.Salt)
		}
	}
	if len(salts) != 3 {
		t.Fatalf("%d Commits seen, want 3", len(salts))
	}
}

// §4.4, §10, test 22: a client whose clock is 10 minutes behind the
// instance's is refused AUTHORIZATION_EXPIRED once, sets its skew from the
// answer's date and signs again; its later calls, unary and streamed, are
// signed at the corrected clock and pass at once.
func TestAnExpiredStatementIsSignedAgainOnceFromTheAnswersDate(t *testing.T) {
	g := &fakegate.Gate{Offset: 10 * time.Minute}
	c := keyedGate(t, g)
	ctx := context.Background()
	for _, name := range []string{"GetStream", "Get", "Commit", "Scan"} {
		if err := callers[name](ctx, c); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	want := []string{"GetStream", "GetStream", "Get", "Begin", "Commit", "Scan"}
	if got := g.Methods(); !slices.Equal(got, want) {
		t.Fatalf("the gate saw %v; want %v", got, want)
	}
	if s := g.Seen(); s[0].Code != codes.Unauthenticated || s[1].SignedAt <= s[0].SignedAt {
		t.Fatalf("the first two attempts: %+v; want a refusal, then a later signedAt", s[:2])
	}
}

// §4.4: a statement refused as expired is signed again only when the
// correction moves signedAt; otherwise the refusal comes back, after one
// attempt. The refusal's date is the statement's own signedAt, so the
// correction cannot move it, though the gate's clock runs most of a second
// ahead, where a date of its own would.
func TestAnExpiryThatMovesNothingIsReturned(t *testing.T) {
	g := &fakegate.Gate{Offset: 999 * time.Millisecond}
	c := keyedGate(t, g)
	g.RefuseNext(kvinstancev1.Instance_GetStream_FullMethodName, fakegate.ExpiredAtSignedAt)
	_, err := c.GetStream(context.Background(), stream0)
	if r, _ := placement.RefusalOf(err); r.GetReason() != layoutv1.RefusalReason_REFUSAL_REASON_AUTHORIZATION_EXPIRED {
		t.Fatalf("GetStream = %v; want the expiry refusal", err)
	}
	if n := len(g.Seen()); n != 1 {
		t.Fatalf("%d attempts; want 1", n)
	}
}

// §4.4, test 22: a client given another instance's address fails on
// AUTHORIZATION_MISMATCH naming both addresses, the right one from the
// answer's x-0g-instance, and never sends again.
func TestAMismatchFailsNamingTheRightInstance(t *testing.T) {
	g := &fakegate.Gate{}
	other := testKey(t)
	wrong := crypto.PubkeyToAddress(other.PublicKey)
	key := testKey(t)
	g.Caller = crypto.PubkeyToAddress(key.PublicKey)
	c, err := sdk.Dial(fakegate.Start(t, g), sdk.WithInsecure(), sdk.WithKey(key, relayauth.Testnet(), wrong))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, err = c.Begin(context.Background())
	var m *sdk.InstanceMismatchError
	if !errors.As(err, &m) || m.Want != wrong || m.Got != g.Operator {
		t.Fatalf("Begin = %v; want an InstanceMismatchError naming %s and %s", err, wrong.Hex(), g.Operator.Hex())
	}
	if msg := strings.ToLower(err.Error()); !strings.Contains(msg, strings.ToLower(wrong.Hex())) || !strings.Contains(msg, strings.ToLower(g.Operator.Hex())) {
		t.Fatalf("the error %q names not both addresses", err)
	}
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("the error's code is %s, want UNAUTHENTICATED", status.Code(err))
	}
	if n := len(g.Seen()); n != 1 {
		t.Fatalf("%d attempts; want 1, never sent again", n)
	}
}

// §4.4, test 22: a client signing under another chain is refused as an
// unknown key, and fails naming both domains from the answer's x-0g-domain.
func TestAnotherDomainFailsNamingBoth(t *testing.T) {
	g := &fakegate.Gate{}
	key := testKey(t)
	g.Caller = crypto.PubkeyToAddress(key.PublicKey)
	addr := fakegate.Start(t, g)
	mine := relayauth.Domain{ChainID: 1, VerifyingContract: g.Domain.VerifyingContract}
	c, err := sdk.Dial(addr, sdk.WithInsecure(), sdk.WithKey(key, mine, g.Operator))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, err = c.Begin(context.Background())
	var d *sdk.DomainMismatchError
	if !errors.As(err, &d) {
		t.Fatalf("Begin = %v; want a DomainMismatchError", err)
	}
	if msg := err.Error(); !strings.Contains(msg, "16602:") || !strings.Contains(msg, "1:") {
		t.Fatalf("the error %q names not both domains", msg)
	}
}

// §10, test 22: a Commit refused AUTHORIZATION_EXPIRED is sent again, with
// a fresh salt, while the client holds its writes; one whose writes came
// from a one-shot reader returns the refusal as a plain error, never an
// unknown outcome, after one attempt.
func TestAnExpiredCommitIsSentAgainOnlyWhileItsWritesAreHeld(t *testing.T) {
	g := &fakegate.Gate{}
	c := keyedGate(t, g)
	ctx := context.Background()
	ahead := func(g *fakegate.Gate) error {
		g.Shift(time.Minute) // the answer's date moves the client's signedAt
		return fakegate.Expired(g)
	}
	g.RefuseNext(kvinstancev1.Instance_Commit_FullMethodName, ahead)
	if err := callers["Commit"](ctx, c); err != nil {
		t.Fatalf("a Commit of held values: %v", err)
	}
	commits := func() (n int) {
		for _, a := range g.Seen() {
			if strings.HasSuffix(a.Method, "/Commit") {
				n++
			}
		}
		return n
	}
	if n := commits(); n != 2 {
		t.Fatalf("%d Commit attempts; want 2", n)
	}
	var salts [][]byte
	for _, a := range g.Seen() {
		if strings.HasSuffix(a.Method, "/Commit") {
			salts = append(salts, a.Salt)
		}
	}
	if len(salts[0]) != 16 || len(salts[1]) != 16 || bytes.Equal(salts[0], salts[1]) {
		t.Fatalf("the refused attempt's salt %x and the re-sent one's %x; want two fresh 16-byte salts", salts[0], salts[1])
	}
	g.RefuseNext(kvinstancev1.Instance_Commit_FullMethodName, ahead)
	tx, err := c.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tx.PutReader(stream0, []byte("k"), io.MultiReader(strings.NewReader("v")), 1)
	_, err = tx.Commit(ctx)
	if errors.Is(err, sdk.ErrUnknownOutcome) || status.Code(err) != codes.Unauthenticated {
		t.Fatalf("a Commit from a reader = %v; want the plain refusal", err)
	}
	if n := commits(); n != 3 {
		t.Fatalf("%d Commit attempts; want 3, the reader's sent once", n)
	}
}

// §10, §13 test 22: a transaction's Begin comes before its first Commit,
// so a client whose clock is 10 minutes behind the instance's is refused
// AUTHORIZATION_EXPIRED at the Begin, which is signed again once at the
// corrected clock; the Commit, whose value a one-shot reader gives, is
// then admitted at its one attempt.
func TestABeginCorrectsTheClockBeforeAFirstCommitFromAReader(t *testing.T) {
	g := &fakegate.Gate{Offset: 10 * time.Minute}
	c := keyedGate(t, g)
	ctx := context.Background()
	tx, err := c.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	tx.PutReader(stream0, []byte("k"), io.MultiReader(strings.NewReader("v")), 1)
	if _, err := tx.Commit(ctx); err != nil {
		t.Fatalf("a Commit from a reader: %v", err)
	}
	want := []string{"Begin", "Begin", "Commit"}
	if got := g.Methods(); !slices.Equal(got, want) {
		t.Fatalf("the gate saw %v; want %v", got, want)
	}
	if s := g.Seen(); s[0].Code != codes.Unauthenticated || s[1].Code != codes.OK || s[2].Code != codes.OK {
		t.Fatalf("the attempts answered %s, %s, %s; want the Begin refused once, then each admitted", s[0].Code, s[1].Code, s[2].Code)
	}
}

// §5.4: RunTxn re-runs neither a gate's UNAUTHENTICATED nor its
// PERMISSION_DENIED.
func TestRunTxnReRunsNoGateRefusal(t *testing.T) {
	for _, code := range []codes.Code{codes.Unauthenticated, codes.PermissionDenied} {
		g := &fakegate.Gate{}
		c := keyedGate(t, g)
		g.RefuseNext(kvinstancev1.Instance_Commit_FullMethodName, func(*fakegate.Gate) error {
			return status.Error(code, "key level read does not allow a Commit that writes or resolves; it needs write")
		})
		runs := 0
		_, err := c.RunTxn(context.Background(), func(tx *sdk.Txn) error {
			runs++
			return tx.Put(stream0, []byte("k"), []byte("v"))
		})
		if status.Code(err) != code || runs != 1 {
			t.Fatalf("RunTxn = %v after %d runs; want %s after 1", err, runs, code)
		}
	}
}
