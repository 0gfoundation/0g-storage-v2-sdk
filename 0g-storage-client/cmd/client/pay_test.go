package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/internal/relayfake"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
)

func payFor(args []string, stdout, stderr interface{ Write([]byte) (int, error) }) int {
	return runPayFor(args, stdout, stderr)
}

func stopPaying(args []string, stdout, stderr interface{ Write([]byte) (int, error) }) int {
	return runStopPaying(args, stdout, stderr)
}

// payerKey is a key file of another account than the uploader's, and its
// address.
func payerKey(t *testing.T) (path string, addr common.Address) {
	t.Helper()
	k, err := crypto.HexToECDSA(strings.Repeat("78", 32))
	if err != nil {
		t.Fatal(err)
	}
	return keyFile(t, strings.Repeat("78", 32), 0o600), crypto.PubkeyToAddress(k.PublicKey)
}

// Another account agrees with pay-for, the owner publishes with what it
// printed, the agreement alone or its whole line, which prints the link that
// account pays for, and stop-paying ends it; stopping again says there was
// nothing to stop (paid-by-design.md §5).
func TestAnotherAccountPaysOverTheCLI(t *testing.T) {
	key, addr := payerKey(t)
	payer := relayfake.AccountID(addr)
	for _, object := range []bool{false, true} {
		f := relayfake.New(t)
		ownerKey, hash := uploadedThrough(t, f, "paid for by another account")
		owner := relayfake.AccountID(f.Upload(1).User)
		named := append(relayerArgs(f), "-hash", hash, "-owner", owner, "-user-key", key)
		what, asObject := "0x"+hash, []string(nil)
		if object {
			what, asObject = "object 0x"+hash, []string{"-object"}
		}

		code, stdout, stderr := runVerb(payFor, append(slices.Clone(named), asObject...)...)
		said, agreement, ok := strings.Cut(stdout, "agreement=")
		if want := "client: pay-for: account " + payer + " pays for the downloads of " + what + " of account " + owner +
			" once that account publishes it with this agreement, within 15 minutes:\n"; code != 0 || !ok || said != want {
			t.Fatalf("pay-for %v: exit %d, stdout %q, stderr %q; want %q and the agreement", asObject, code, stdout, stderr, want)
		}
		agreement = strings.TrimSuffix(agreement, "\n")
		if p, err := relayauth.ParsePayer(agreement); err != nil || p.Account != payer {
			t.Fatalf("agreement %q = %+v, %v; want %s's", agreement, p, err, payer)
		}
		if object {
			agreement = "agreement=" + agreement
		}
		code, stdout, stderr = runVerb(publish, append(append(relayerArgs(f), "-hash", hash, "-paid-by", agreement, "-user-key", ownerKey), asObject...)...)
		if code != 0 || !strings.Contains(stdout, "account "+owner+"): account "+payer+" pays for its downloads\nlink="+f.URL()+"/v1/files/"+hash+"?owner="+owner+"\n") {
			t.Fatalf("publish %v by it: exit %d, stdout %q, stderr %q; want the payer named and the owner's link", asObject, code, stdout, stderr)
		}

		stopped := "client: stop-paying: 0x" + hash + ": your account pays for its downloads no more: each reader pays for its own\n"
		nothing := "client: stop-paying: 0x" + hash + ": your account was not paying for it: nothing changed. An agreement it signed that is not used yet works until 15 minutes after it was signed\n"
		for _, want := range []string{stopped, nothing} {
			if code, stdout, stderr := runVerb(stopPaying, named...); code != 0 || stdout != want {
				t.Fatalf("stop-paying: exit %d, stdout %q, stderr %q; want %q", code, stdout, stderr, want)
			}
		}
		if v := f.Visibility(1); !v.Public || v.PaidBy != "" {
			t.Errorf("the file = %+v; want it public, paid by its readers", v)
		}
	}
}

// stop-paying direct asks the layout, for the key's user and the owner named.
func TestStopPayingDirect(t *testing.T) {
	key, addr := payerKey(t)
	const owner = "11111111-2222-4333-8444-555555555555"
	hash := strings.Repeat("5b", 32)
	l := &visLayout{}
	code, stdout, stderr := runVerb(stopPaying, "-layout", serveFakeLayout(t, l), "-insecure-transport", "-hash", hash, "-owner", owner, "-user-key", key)
	if code != 0 || !strings.Contains(stdout, "pays for its downloads no more") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if len(l.stops) != 1 || common.HexToAddress(l.stops[0].GetUser()) != addr || l.stops[0].GetOwner() != owner || common.Bytes2Hex(l.stops[0].GetDataHash()) != hash {
		t.Fatalf("the layout saw %v; want one stop for the user, owner and hash", l.stops)
	}
}

// pay-for and stop-paying need the owner's account id, and pay-for a relayer,
// which says under which domain and account it signs: anything less is a
// usage error, nothing signed.
func TestPayUsageErrors(t *testing.T) {
	f := relayfake.New(t)
	key, addr := payerKey(t)
	hash, owner := strings.Repeat("ab", 32), relayfake.AccountID(addr)
	for name, verb := range map[string]func(args []string, stdout, stderr interface{ Write([]byte) (int, error) }) int{"pay-for": payFor, "stop-paying": stopPaying} {
		for why, args := range map[string][]string{
			"no owner":        append(relayerArgs(f), "-hash", hash, "-user-key", key),
			"malformed owner": append(relayerArgs(f), "-hash", hash, "-owner", "me", "-user-key", key),
			"no hash":         append(relayerArgs(f), "-owner", owner, "-user-key", key),
			"no key":          append(relayerArgs(f), "-hash", hash, "-owner", owner),
		} {
			t.Setenv("CLIENT_USER_KEY", "")
			if code, _, stderr := runVerb(verb, args...); code != 2 || !strings.Contains(stderr, "usage: client "+name) {
				t.Errorf("%s, %s: exit %d, stderr %q; want its usage error", name, why, code, stderr)
			}
		}
	}
	if code, _, stderr := runVerb(payFor, "-relayer", "", "-hash", hash, "-owner", owner, "-user-key", key); code != 2 || !strings.Contains(stderr, "pass -relayer") {
		t.Errorf("pay-for with no relayer: exit %d, stderr %q; want the usage error", code, stderr)
	}
	if calls := f.Calls(); len(calls) != 0 {
		t.Errorf("the relayer was asked %v", calls)
	}
}
