package main

import (
	"context"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	"github.com/ethereum/go-ethereum/common"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/internal/relayfake"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/placement"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relaywire"
)

// mistyped flips the case of the first letter of addr, an EIP-55 address, as
// copying it by hand might: its checksum then fails.
func mistyped(addr string) string {
	i := strings.IndexFunc(addr[2:], unicode.IsLetter) + 2
	flip := unicode.ToUpper
	if unicode.IsUpper(rune(addr[i])) {
		flip = unicode.ToLower
	}
	return addr[:i] + string(flip(rune(addr[i]))) + addr[i+1:]
}

// What names no key or no deployment — no -user-key and no CLIENT_USER_KEY,
// a -payouts that is no address or whose EIP-55 checksum fails — is a usage
// error before the relayer is asked.
func TestBalanceRefusesWhatNamesNoKeyOrDeployment(t *testing.T) {
	f := relayfake.New(t)
	key, _ := testKeyHex(t)
	payouts := relayfake.Domain.VerifyingContract.Hex()
	for name, c := range map[string]struct {
		key     string
		payouts string
	}{
		"no key":           {"", payouts},
		"payouts not hex":  {key, "nope"},
		"payouts checksum": {key, mistyped(payouts)},
	} {
		t.Setenv("CLIENT_USER_KEY", c.key)
		var stdout, stderr strings.Builder
		if code := runBalance([]string{"-relayer", f.URL(), "-payouts", c.payouts}, &stdout, &stderr); code != 2 {
			t.Errorf("%s: exit %d, want the usage error 2 (stderr %q)", name, code, stderr.String())
		}
	}
	if calls := f.Calls(); len(calls) != 0 {
		t.Errorf("relayer calls %v: want none", calls)
	}
	good := common.HexToAddress("0x278f7566fa6c690f1bccfc6837a9f3ab776ae16a").Hex()
	for _, ok := range []string{good, strings.ToLower(good), "0x" + strings.ToUpper(good[2:])} {
		if _, err := parseAddress("payouts", ok); err != nil {
			t.Errorf("parseAddress(%q): %v; want it read: only mixed case carries a checksum", ok, err)
		}
	}
}

// acct is the account the fakes' standings resolve to.
const acct = "0193a8f0-6c1e-7a00-8000-00000000000a"

// balanceLayout answers GetStanding with standing and GetPrices with prices,
// or pricesErr when set, and records each standing request's user.
type balanceLayout struct {
	layoutv1.UnimplementedLayoutServiceServer
	mu        sync.Mutex
	users     []string
	standing  *layoutv1.GetStandingResponse
	refuse    error // answered for the standing when set
	prices    *layoutv1.GetPricesResponse
	pricesErr error
}

func (l *balanceLayout) GetStanding(_ context.Context, req *layoutv1.GetStandingRequest) (*layoutv1.GetStandingResponse, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.users = append(l.users, req.GetUser())
	if l.refuse != nil {
		return nil, l.refuse
	}
	return l.standing, nil
}

func (l *balanceLayout) GetPrices(context.Context, *layoutv1.GetPricesRequest) (*layoutv1.GetPricesResponse, error) {
	return l.prices, l.pricesErr
}

// On the direct path balance prints the standing the layout answers for the
// key's address, over a connection bound to the key, and the layout's
// prices.
func TestBalancePrintsTheStandingAndThePrices(t *testing.T) {
	key, addr := testKeyHex(t)
	allowance := int64(4_200_000)
	l := &balanceLayout{
		standing: &layoutv1.GetStandingResponse{AccountId: acct, PrincipalId: "pri", KeyId: "key", Verdict: "serve", AllowanceMicros: &allowance, EmailBound: true},
		prices:   &layoutv1.GetPricesResponse{StorageMicrosPerTibHour: 13_700, HotMicrosPerGib: 50_000, Replicas: 5},
	}
	var stdout, stderr strings.Builder
	code := runBalance([]string{"-layout", serveFakeLayout(t, l), "-insecure-transport", "-relayer", "", "-user-key", keyFile(t, key, 0o600)}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q; want 0", code, stderr.String())
	}
	want := "client: balance: account " + acct + ": serving, allowance $4.20\n" +
		"client: balance: prices: storage $0.0137 per TiB-hour per copy, 5 copies, hot downloads $0.05 per GiB\n"
	if stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !slices.Equal(l.users, []string{addr}) {
		t.Errorf("standing asked for %v, want the key's address %s", l.users, addr)
	}
}

// A price read that fails after the standing is printed exits 1, saying the
// prices are unavailable, on the direct path (a gRPC status) and through a
// relayer (a 403) alike.
func TestBalanceWithoutPrices(t *testing.T) {
	key, addr := testKeyHex(t)
	l := &balanceLayout{
		standing:  &layoutv1.GetStandingResponse{AccountId: acct, PrincipalId: "pri", KeyId: "key", Verdict: "serve"},
		pricesErr: status.Error(codes.PermissionDenied, "no"),
	}
	f := relayfake.New(t)
	f.Standings = map[common.Address]relaywire.Standing{common.HexToAddress(addr): {AccountID: acct, PrincipalID: "pri", KeyID: "key", Verdict: "serve"}}
	f.PricesRefuse = &relayfake.Refusal{Status: 403, Code: "PermissionDenied"}
	for name, args := range map[string][]string{
		"direct":  {"-layout", serveFakeLayout(t, l), "-insecure-transport", "-relayer", ""},
		"relayer": relayerArgs(f),
	} {
		var stdout, stderr strings.Builder
		code := runBalance(append(args, "-user-key", keyFile(t, key, 0o600)), &stdout, &stderr)
		if code != 1 || !strings.Contains(stdout.String(), "serving") || !strings.Contains(stderr.String(), "client: balance: prices unavailable: ") {
			t.Errorf("%s: exit %d, stdout %q, stderr %q; want 1, the standing printed and the prices unavailable", name, code, stdout.String(), stderr.String())
		}
	}
}

// Through a relayer balance prints the key's signed standing, an owner's
// payer figures with it, and the relayer's prices: the fake sees the info
// that names its domain, one signed standing and one prices read. A relayer
// over plain HTTP away from loopback is a usage error.
func TestBalanceThroughARelayerShowsThePrices(t *testing.T) {
	key, addr := testKeyHex(t)
	f := relayfake.New(t)
	allowance := int64(4_200_000)
	f.Standings = map[common.Address]relaywire.Standing{common.HexToAddress(addr): {AccountID: acct, PrincipalID: "pri", KeyID: "key",
		Verdict: "serve", AllowanceMicros: &allowance, EmailBound: true,
		Payer: &relaywire.PayerStanding{PayerID: acct, LiveMicros: 10_500_000, RecurringMicros: 1_250_000, RunwaySecs: 725_760}}}
	f.Prices = relaywire.Prices{StorageMicrosPerTiBHour: 13_700, HotMicrosPerGiB: 50_000, Replicas: 5}
	keyPath := keyFile(t, key, 0o600)
	var stdout, stderr strings.Builder
	if code := runBalance(append(relayerArgs(f), "-user-key", keyPath), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d, stderr %q; want 0", code, stderr.String())
	}
	if want := "client: balance: account " + acct + ": serving, allowance $4.20\n" +
		"client: balance: live $10.50, recurring $1.25 a day, runway 8d 9h\n" +
		"client: balance: prices: storage $0.0137 per TiB-hour per copy, 5 copies, hot downloads $0.05 per GiB\n"; stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
	if calls := f.Calls(); !slices.Equal(calls, []string{"info", "standing", "prices"}) {
		t.Errorf("relayer calls %v: want the domain's info, one signed standing and one prices", calls)
	}
	if code := runBalance([]string{"-relayer", "http://relayer.example", "-payouts", relayfake.Domain.VerifyingContract.Hex(), "-user-key", keyPath}, &stdout, &stderr); code != 2 {
		t.Errorf("balance -relayer over cleartext: exit %d, want the usage error 2", code)
	}
}

// A standing the account refuses to read — a key the account service does
// not know, as a standing read can be refused (never no_funds, which a stop
// answers) — exits 1 with the refusal's hint and prints nothing, on the
// direct path (a gRPC status) and through a relayer (a 401) alike.
func TestBalanceRefusedNamesWhatToDo(t *testing.T) {
	key, _ := testKeyHex(t)
	keyPath := keyFile(t, key, 0o600)
	l := &balanceLayout{refuse: placement.RefuseAccount(codes.Unauthenticated, placement.AccountKeyUnknown, 0, "https://console.example",
		"account: the account service knows no storage key at the signer's address")}
	f := relayfake.New(t)
	f.StandingRefuse = &relayfake.Refusal{Status: 401, Code: "Unauthenticated", Reason: "ACCOUNT", AccountReason: "key_unknown", ConsoleURL: "https://console.example"}
	const want = "client: balance: the account service does not know this key: register one with client register\n"
	for name, args := range map[string][]string{
		"direct":  {"-layout", serveFakeLayout(t, l), "-insecure-transport", "-relayer", ""},
		"relayer": relayerArgs(f),
	} {
		var stdout, stderr strings.Builder
		code := runBalance(append(args, "-user-key", keyPath), &stdout, &stderr)
		if code != 1 || stdout.String() != "" || !strings.HasSuffix(stderr.String(), want) {
			t.Errorf("%s: exit %d, stdout %q, stderr %q; want 1, nothing printed and stderr ending %q", name, code, stdout.String(), stderr.String(), want)
		}
	}
}

// balance names a stop's reason and when it lifts, a serve's allowance or
// that no budget limits it, an owner's payer figures (no runway while the
// balance lasts; none for a member), since when an unpaid account is so and
// from when its files may be erased, for a stop for no funds where to
// top up: -console, else the testnet's console while -layout is unset, else
// the 0G account console by name; and that no email is bound, when none is.
func TestBalanceStops(t *testing.T) {
	key, addr := testKeyHex(t)
	who := common.HexToAddress(addr)
	keyPath := keyFile(t, key, 0o600)
	million, five := int64(1_000_000), int64(5)
	for name, c := range map[string]struct {
		standing relaywire.Standing
		args     []string
		want     []string
	}{
		"no email": {relaywire.Standing{Verdict: "serve"}, nil,
			[]string{"client: balance: account " + acct + ": serving, not limited by a budget",
				"client: balance: no email is bound: no warning comes before unpaid files are erased; an owner or billing manager binds one with client bind-email"}},
		"unpaid": {relaywire.Standing{Verdict: "stop", Reason: "no_funds", UnpaidSince: 1_800_000_000, ReclaimAt: 1_800_007_200, EmailBound: true},
			[]string{"-console", "https://console.example"},
			[]string{"client: balance: account " + acct + ": stopped (no_funds)",
				"client: balance: unpaid since 2027-01-15T08:00:00Z: its files may be erased from 2027-01-15T10:00:00Z on",
				"client: balance: top up at https://console.example"}},
		"member serve": {relaywire.Standing{Verdict: "serve", AllowanceMicros: &million, EmailBound: true}, nil,
			[]string{"client: balance: account " + acct + ": serving, allowance $1.00"}},
		"no budget": {relaywire.Standing{Verdict: "serve", EmailBound: true}, nil,
			[]string{"client: balance: account " + acct + ": serving, not limited by a budget"}},
		"no funds, -console": {relaywire.Standing{Verdict: "stop", Reason: "no_funds", EmailBound: true}, []string{"-console", "https://console.example/acme"},
			[]string{"client: balance: account " + acct + ": stopped (no_funds)", "client: balance: top up at https://console.example/acme"}},
		"no funds, another layout": {relaywire.Standing{Verdict: "stop", Reason: "no_funds", EmailBound: true}, []string{"-layout", "127.0.0.1:1"},
			[]string{"client: balance: account " + acct + ": stopped (no_funds)", "client: balance: top up in the 0G account console"}},
		"key budget": {relaywire.Standing{Verdict: "stop", Reason: "key_budget", ResetsAt: 1_800_086_400, EmailBound: true}, nil,
			[]string{"client: balance: account " + acct + ": stopped (key_budget), until 2027-01-16T08:00:00Z"}},
		"owner, no funds": {relaywire.Standing{Verdict: "stop", Reason: "no_funds", EmailBound: true,
			Payer: &relaywire.PayerStanding{PayerID: acct, RecurringMicros: 1_250_000}}, []string{"-console", "https://console.example"},
			[]string{"client: balance: account " + acct + ": stopped (no_funds)", "client: balance: live $0.00, recurring $1.25 a day, runway under 1h",
				"client: balance: top up at https://console.example"}},
		"owner, nothing recurs": {relaywire.Standing{Verdict: "serve", AllowanceMicros: &five, EmailBound: true,
			Payer: &relaywire.PayerStanding{PayerID: acct, LiveMicros: 5, Lasts: true}}, nil,
			[]string{"client: balance: account " + acct + ": serving, allowance $0.000005", "client: balance: live $0.000005, recurring $0.00 a day"}},
	} {
		f := relayfake.New(t)
		c.standing.AccountID, c.standing.PrincipalID, c.standing.KeyID = acct, "pri", "key"
		f.Standings = map[common.Address]relaywire.Standing{who: c.standing}
		f.Prices = relaywire.Prices{StorageMicrosPerTiBHour: 13_700, HotMicrosPerGiB: 50_000, Replicas: 5}
		var stdout, stderr strings.Builder
		if code := runBalance(append(append(relayerArgs(f), "-user-key", keyPath), c.args...), &stdout, &stderr); code != 0 {
			t.Errorf("%s: exit %d, stderr %q; want 0", name, code, stderr.String())
			continue
		}
		// Exactly the standing's lines, in order, then the prices': no
		// payer's figures without a payer, no runway for a balance that
		// lasts, no amount on a standing's line that names none.
		want := strings.Join(c.want, "\n") + "\n" +
			"client: balance: prices: storage $0.0137 per TiB-hour per copy, 5 copies, hot downloads $0.05 per GiB\n"
		if stdout.String() != want {
			t.Errorf("%s: stdout %q, want %q", name, stdout.String(), want)
		}
	}

	// Times show in UTC, whatever zone the standing carries them in.
	zone := time.FixedZone("", 8*3600)
	s := transfer.Standing{AccountID: acct, Verdict: "stop", Reason: "key_budget", ResetsAt: time.Unix(1_800_086_400, 0).In(zone),
		UnpaidSince: time.Unix(1_800_000_000, 0).In(zone), ReclaimAt: time.Unix(1_800_007_200, 0).In(zone), EmailBound: true}
	if got, want := describeStanding(s, ""), "client: balance: account "+acct+": stopped (key_budget), until 2027-01-16T08:00:00Z\n"+
		"client: balance: unpaid since 2027-01-15T08:00:00Z: its files may be erased from 2027-01-15T10:00:00Z on\n"; got != want {
		t.Errorf("describeStanding(times in UTC+8) = %q, want %q", got, want)
	}
}

// The runway shows in whole days and hours, the minutes dropped, and under
// an hour as that.
func TestRunwayText(t *testing.T) {
	for secs, want := range map[int64]string{
		725_760:   "8d 9h",
		1_060_000: "12d 6h",
		18_000:    "5h",
		3_599:     "under 1h",
		0:         "under 1h",
	} {
		if got := runwayText(secs); got != want {
			t.Errorf("runwayText(%d) = %q, want %q", secs, got, want)
		}
	}
}

// Money shows from whole micro-USD: "$" and at least two decimals, the
// trailing zeros past two trimmed, a debt with its sign before the "$".
func TestUSD(t *testing.T) {
	for micros, want := range map[int64]string{
		0:          "$0.00",
		1:          "$0.000001",
		13_700:     "$0.0137",
		50_000:     "$0.05",
		1_500_000:  "$1.50",
		4_200_000:  "$4.20",
		12_345_678: "$12.345678",
		-2_500_000: "-$2.50",
	} {
		if got := usd(micros); got != want {
			t.Errorf("usd(%d) = %q, want %q", micros, got, want)
		}
	}
}

// The client makes no chain call (D24): the binary links no chain client
// (go-ethereum's ethclient) and no payment package. transfer's TLS
// identities keep 0g-storage-common/bindings linked, with no client to call
// a chain through.
func TestTheClientMakesNoChainCall(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", ".").CombinedOutput()
	if err != nil {
		t.Fatalf("go list -deps: %v\n%s", err, out)
	}
	for _, dep := range strings.Fields(string(out)) {
		if dep == "github.com/ethereum/go-ethereum/ethclient" || strings.HasSuffix(dep, "/0g-storage-common/payment") {
			t.Errorf("the client links %s", dep)
		}
	}
}
