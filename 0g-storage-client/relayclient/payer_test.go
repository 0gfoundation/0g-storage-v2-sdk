package relayclient

import (
	"context"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/internal/relayfake"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
)

// payerClient is a client of another account than client's, which may agree
// to pay, and its account id.
func payerClient(t *testing.T, f *relayfake.Relayer) (*Client, string) {
	t.Helper()
	key, err := crypto.HexToECDSA(strings.Repeat("78", 32))
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(f.URL(), key, relayfake.Domain, fast)
	if err != nil {
		t.Fatal(err)
	}
	return c, relayfake.AccountID(crypto.PubkeyToAddress(key.PublicKey))
}

// The payer signs that it pays for one file of one owner, and the owner
// publishes with it: the file's downloads are the payer's, and its plain
// link works. The payer passes its agreement on as text
// (paid-by-design.md §4).
func TestAnotherAccountAgreesToPay(t *testing.T) {
	ctx := context.Background()
	f := relayfake.New(t)
	h := uploaded(t, f, []byte("the quick brown fox"))
	publisher := client(t, f.URL())
	owner := relayfake.AccountID(crypto.PubkeyToAddress(testKey(t).PublicKey))
	payer, account := payerClient(t, f)

	agreed, err := payer.PayForDownloads(ctx, owner, h, false)
	if err != nil || agreed.Account != account || agreed.SignedAt == 0 {
		t.Fatalf("PayForDownloads = %+v, %v; want account %s's agreement", agreed, err, account)
	}
	passed, err := relayauth.ParsePayer(agreed.String())
	if err != nil {
		t.Fatal(err)
	}
	p, err := publisher.SetPublic(ctx, h, true, passed)
	if want := f.URL() + "/v1/files/" + hex.EncodeToString(h) + "?owner=" + owner; err != nil || p.PaidBy != account || p.AccountID != owner || p.Link != want {
		t.Fatalf("SetPublic = %+v, %v; want it paid by %s, link %s", p, err, account, want)
	}
	if asks := f.VisibilityAsks(); asks[len(asks)-1].PaidBy != account {
		t.Errorf("the statement names payer %q, want the account's id", asks[len(asks)-1].PaidBy)
	}

	// The file's agreement is none for its object, which has its own.
	var e *Error
	if _, err := publisher.PublishObject(ctx, h, agreed); !errors.As(err, &e) || e.Reason != "PAYER_SIGNATURE_INVALID" || e.Transient() {
		t.Errorf("PublishObject by the file's agreement = %v; want PAYER_SIGNATURE_INVALID, not retried", err)
	}
	forObject, err := payer.PayForDownloads(ctx, owner, h, true)
	if err != nil || forObject.SignedAt <= agreed.SignedAt {
		t.Fatalf("a second agreement = %+v, %v; want it signed after the first", forObject, err)
	}
	if p, err := publisher.PublishObject(ctx, h, forObject); err != nil || !p.Object || p.PaidBy != account {
		t.Errorf("PublishObject by the object's agreement = %+v, %v", p, err)
	}
	// Only a publish has a payer.
	if _, err := publisher.SetPublic(ctx, h, false, forObject); err == nil {
		t.Error("unpublishing with an agreement passed")
	}
}

// An agreement is signed at the relayer's clock, not the payer's own, which
// may be minutes off without a refusal saying so: early, it would be refused
// as signed before the upload, and late, it would outlast a stop. The next one
// for the file is signed later still.
func TestAnAgreementIsSignedAtTheRelayersClock(t *testing.T) {
	ctx := context.Background()
	for _, ahead := range []time.Duration{-5 * time.Minute, 5 * time.Minute} {
		f := relayfake.New(t)
		f.Skew = ahead
		h := uploaded(t, f, []byte("the quick brown fox"))
		payer, account := payerClient(t, f)
		first, err := payer.PayForDownloads(ctx, account, h, false)
		if err != nil {
			t.Fatal(err)
		}
		if off := time.Now().Add(ahead).Unix() - int64(first.SignedAt); off < 0 || off > 2 {
			t.Errorf("the relayer's clock %v ahead: signed %d s before it, want at it", ahead, off)
		}
		if next, err := payer.PayForDownloads(ctx, account, h, true); err != nil || next.SignedAt <= first.SignedAt {
			t.Errorf("the next agreement = %+v, %v; want it signed after %d", next, err, first.SignedAt)
		}
	}
}

// The payer stops: true once, then false, and never for an account that is
// not paying. A stop signed no later than the payer's last statement is
// signed again past it, at once (§4).
func TestThePayerStops(t *testing.T) {
	ctx := context.Background()
	f := relayfake.New(t)
	h := uploaded(t, f, []byte("the quick brown fox"))
	publisher := client(t, f.URL())
	owner := relayfake.AccountID(crypto.PubkeyToAddress(testKey(t).PublicKey))
	payer, payerID := payerClient(t, f)
	stop := func(want bool) {
		t.Helper()
		if stopped, err := payer.StopPaying(ctx, owner, h); err != nil || stopped != want {
			t.Fatalf("StopPaying = %v, %v; want %v", stopped, err, want)
		}
	}
	stop(false)
	agreed, err := payer.PayForDownloads(ctx, owner, h, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := publisher.SetPublic(ctx, h, true, agreed); err != nil {
		t.Fatal(err)
	}
	stop(true)
	if v := f.Visibility(1); v.PaidBy != "" || !v.Public || v.PayerSignedAt <= int64(agreed.SignedAt) {
		t.Errorf("the row after the stop = %+v; want it public, paid by its readers", v)
	}
	stop(false)
	var e *Error
	if _, err := publisher.SetPublic(ctx, h, true, agreed); !errors.As(err, &e) || e.Reason != "PAYER_SIGNATURE_INVALID" {
		t.Errorf("the stopped agreement again = %v; want PAYER_SIGNATURE_INVALID", err)
	}

	ahead := time.Now().Unix() + 100
	f.SetVisibility(1, relayfake.FileVisibility{Public: true, PaidBy: payerID, PayerSignedAt: ahead})
	at := sentAt(f)
	stop(true)
	if sent := at(); len(sent) != 2 || sent[1] != uint64(ahead)+1 {
		t.Errorf("a stop behind the payer's last at %d was sent at %v, want once more at %d", ahead, sent, ahead+1)
	}
	if kinds := f.VisibilityAsks(); kinds[len(kinds)-1].Kind != relayauth.StopPaying || kinds[len(kinds)-1].Hash != common.Hash(h) {
		t.Errorf("the last ask = %+v, want a StopPaying of the file", kinds[len(kinds)-1])
	}
}

// An owner that is no account id is refused before anything is asked, and a
// client without a key signs nothing.
func TestThePayersCallsNameAnOwner(t *testing.T) {
	ctx := context.Background()
	f := relayfake.New(t)
	h := make([]byte, 32)
	payer, account := payerClient(t, f)
	for _, owner := range []string{"", "owner", strings.ToUpper(account)} {
		if p, err := payer.PayForDownloads(ctx, owner, h, false); err == nil {
			t.Errorf("PayForDownloads for owner %q = %+v", owner, p)
		}
		if _, err := payer.StopPaying(ctx, owner, h); err == nil {
			t.Errorf("StopPaying for owner %q passed", owner)
		}
	}
	if calls := f.Calls(); slices.ContainsFunc(calls, func(c string) bool { return c == "standing" || c == "stop paying" }) {
		t.Errorf("a malformed owner asked the relayer: %v", calls)
	}
	none, err := New(f.URL(), nil, relayfake.Domain, fast)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := none.PayForDownloads(ctx, account, h, false); !errors.Is(err, errNoKey) {
		t.Errorf("PayForDownloads with no key = %v, want errNoKey", err)
	}
	if _, err := none.StopPaying(ctx, account, h); !errors.Is(err, errNoKey) {
		t.Errorf("StopPaying with no key = %v, want errNoKey", err)
	}
	var _ transfer.Payer = relayauth.Payer{} // one type, whichever package names it
}
