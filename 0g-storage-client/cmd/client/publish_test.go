package main

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/internal/relayfake"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
)

func publish(args []string, stdout, stderr interface{ Write([]byte) (int, error) }) int {
	return runPublish(args, stdout, stderr)
}

func unpublish(args []string, stdout, stderr interface{ Write([]byte) (int, error) }) int {
	return runUnpublish(args, stdout, stderr)
}

func endLinks(args []string, stdout, stderr interface{ Write([]byte) (int, error) }) int {
	return runEndLinks(args, stdout, stderr)
}

// visLayout answers SetFileVisibility, EndReadGrants and StopPaying, or err
// when set, and records the requests.
type visLayout struct {
	layoutv1.UnimplementedLayoutServiceServer
	mu    sync.Mutex
	vis   []*layoutv1.SetFileVisibilityRequest
	ended []*layoutv1.EndReadGrantsRequest
	stops []*layoutv1.StopPayingRequest
	err   error
}

func (l *visLayout) StopPaying(_ context.Context, req *layoutv1.StopPayingRequest) (*layoutv1.StopPayingResponse, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stops = append(l.stops, req)
	if l.err != nil {
		return nil, l.err
	}
	return &layoutv1.StopPayingResponse{Stopped: true}, nil
}

func (l *visLayout) EndReadGrants(_ context.Context, req *layoutv1.EndReadGrantsRequest) (*layoutv1.EndReadGrantsResponse, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ended = append(l.ended, req)
	if l.err != nil {
		return nil, l.err
	}
	return &layoutv1.EndReadGrantsResponse{FileId: 4, GrantsCutoff: 1_797_000_000}, nil
}

func (l *visLayout) SetFileVisibility(_ context.Context, req *layoutv1.SetFileVisibilityRequest) (*layoutv1.SetFileVisibilityResponse, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.vis = append(l.vis, req)
	if l.err != nil {
		return nil, l.err
	}
	const account = "11111111-2222-4333-8444-555555555555"
	paidBy := ""
	if req.GetPaidBy() == relayauth.PaidByOwner {
		paidBy = account
	}
	return &layoutv1.SetFileVisibilityResponse{FileId: 4, Public: req.GetPublic(), Object: req.GetObject(), AccountId: account, PaidBy: paidBy}, nil
}

// uploadedThrough uploads content through f with a fresh key, and answers
// the key's file and the data hash in hex.
func uploadedThrough(t *testing.T, f *relayfake.Relayer, content string) (key, hash string) {
	t.Helper()
	file, manifest, key, _ := relayedFile(t, content)
	if code, _, stderr := runVerb(upload, append(relayerArgs(f), "-file", file, "-user-key", key)...); code != 0 {
		t.Fatalf("upload: exit %d, %s", code, stderr)
	}
	m, err := transfer.LoadManifest(manifest)
	if err != nil {
		t.Fatal(err)
	}
	return key, strings.TrimPrefix(m.DataHash, "0x")
}

// publish -paid-by owner through the relayer makes the key's file public and
// prints the account's link for it, which bills the account.
func TestPublishThroughTheRelayer(t *testing.T) {
	f := relayfake.New(t)
	key, hash := uploadedThrough(t, f, "the quick brown fox")
	code, stdout, stderr := runVerb(publish, append(relayerArgs(f), "-hash", hash, "-paid-by", "owner", "-user-key", key)...)
	user := f.Upload(1).User
	want := "client: publish: 0x" + hash + " is public (file 1, account " + relayfake.AccountID(user) + "): the account pays for its downloads\n" +
		"link=" + f.URL() + "/v1/files/" + hash + "?owner=" + relayfake.AccountID(user) + "\n"
	if code != 0 || stdout != want {
		t.Fatalf("relayed publish: exit %d, stdout %q, stderr %q; want %q", code, stdout, stderr, want)
	}
	if asks := f.VisibilityAsks(); len(asks) != 1 || asks[0].Kind != relayauth.Publish || asks[0].PaidBy != "owner" || !f.Visibility(1).Public {
		t.Fatalf("asks %+v, row %+v; want one Publish paid by the owner, applied", asks, f.Visibility(1))
	}
}

// publish without -paid-by leaves the downloads to each reader: it prints
// how a reader gets the file, and no link, which would be refused
// (paid-by-design.md §5). Any other -paid-by is a usage error.
func TestPublishItsReadersPayFor(t *testing.T) {
	f := relayfake.New(t)
	key, hash := uploadedThrough(t, f, "each reader pays")
	account := relayfake.AccountID(f.Upload(1).User)
	code, stdout, stderr := runVerb(publish, append(relayerArgs(f), "-hash", hash, "-user-key", key)...)
	want := "client: publish: 0x" + hash + " is public (file 1, account " + account + "): each reader pays for its own downloads\n" +
		"client: publish: a reader runs client download -hash " + hash + " -owner " + account + " -user-key <its key>\n"
	if code != 0 || stdout != want {
		t.Fatalf("exit %d, stdout %q, stderr %q; want %q", code, stdout, stderr, want)
	}
	if asks := f.VisibilityAsks(); len(asks) != 1 || asks[0].PaidBy != "" {
		t.Fatalf("asks %+v; want one publish naming no payer", asks)
	}
	for _, by := range []string{"me", "", "agreement=", "agreement=owner"} { // empty: a script's variable that was never set, not a choice
		if code, _, stderr := runVerb(publish, append(relayerArgs(f), "-hash", hash, "-paid-by", by, "-user-key", key)...); code != 2 || !strings.Contains(stderr, "-paid-by") {
			t.Fatalf("-paid-by %q: exit %d, stderr %q; want the usage error", by, code, stderr)
		}
	}
	if n := len(f.VisibilityAsks()); n != 1 {
		t.Fatalf("%d publishes asked after a usage error, want 1", n)
	}
}

// publish direct asks the layout, over a connection presenting the key, and
// prints the account, with no link: the direct path names no relayer.
func TestPublishDirect(t *testing.T) {
	key, addr := testKeyHex(t)
	hash := strings.Repeat("5b", 32)
	l := &visLayout{}
	code, stdout, stderr := runVerb(publish, "-layout", serveFakeLayout(t, l), "-insecure-transport", "-hash", hash, "-paid-by", "owner", "-user-key", keyFile(t, key, 0o600))
	if code != 0 || stdout != "client: publish: 0x"+hash+" is public (file 4, account 11111111-2222-4333-8444-555555555555): the account pays for its downloads\n" {
		t.Fatalf("direct publish: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if len(l.vis) != 1 || common.HexToAddress(l.vis[0].GetUser()) != common.HexToAddress(addr) || !l.vis[0].GetPublic() || l.vis[0].GetObject() || l.vis[0].GetPaidBy() != "owner" {
		t.Fatalf("direct requests %v; want one public, not object, paid by the owner, by %s", l.vis, addr)
	}
}

// publish -object publishes the object with id -hash: one PublishObject
// statement through the relayer, object true direct.
func TestPublishObjectFlag(t *testing.T) {
	f := relayfake.New(t)
	key, hash := uploadedThrough(t, f, "a list, say")
	code, stdout, stderr := runVerb(publish, append(relayerArgs(f), "-hash", hash, "-object", "-paid-by", "owner", "-user-key", key)...)
	if code != 0 || !strings.Contains(stdout, "0x"+hash+" is public as an object (file 1, account ") || !strings.Contains(stdout, "link=") {
		t.Fatalf("relayed publish -object: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if asks := f.VisibilityAsks(); len(asks) != 1 || asks[0].Kind != relayauth.PublishObject || !f.Visibility(1).Object {
		t.Fatalf("asks %+v; want one PublishObject", asks)
	}
	l := &visLayout{}
	if code, stdout, _ := runVerb(publish, "-layout", serveFakeLayout(t, l), "-insecure-transport", "-hash", hash, "-object", "-user-key", key); code != 0 ||
		!strings.Contains(stdout, "is public as an object (file 4") || len(l.vis) != 1 || !l.vis[0].GetPublic() || !l.vis[0].GetObject() {
		t.Fatalf("direct publish -object: exit %d, stdout %q, requests %v", code, stdout, l.vis)
	}
}

// unpublish makes a public file private again: an Unpublish statement
// through the relayer, public and object false direct.
func TestUnpublish(t *testing.T) {
	f := relayfake.New(t)
	key, hash := uploadedThrough(t, f, "public for a while")
	if code, _, stderr := runVerb(publish, append(relayerArgs(f), "-hash", hash, "-object", "-user-key", key)...); code != 0 {
		t.Fatalf("publish: exit %d, %s", code, stderr)
	}
	code, stdout, stderr := runVerb(unpublish, append(relayerArgs(f), "-hash", hash, "-user-key", key)...)
	if code != 0 || stdout != "client: unpublish: 0x"+hash+" is private (file 1)\n" {
		t.Fatalf("relayed unpublish: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	// A new process signs from its own clock: a publish in the same second
	// is ordered past by one re-sign past the row's changedAt.
	if asks := f.VisibilityAsks(); asks[len(asks)-1].Kind != relayauth.Unpublish || f.Visibility(1).Public || f.Visibility(1).Object {
		t.Fatalf("asks %+v, row %+v; want an Unpublish, applied", asks, f.Visibility(1))
	}
	l := &visLayout{}
	code, stdout, _ = runVerb(unpublish, "-layout", serveFakeLayout(t, l), "-insecure-transport", "-hash", hash, "-user-key", key)
	if code != 0 || stdout != "client: unpublish: 0x"+hash+" is private (file 4)\n" || len(l.vis) != 1 || l.vis[0].GetPublic() || l.vis[0].GetObject() {
		t.Fatalf("direct unpublish: exit %d, stdout %q, requests %v", code, stdout, l.vis)
	}
}

// end-links ends a file's links and prints the cutoff; through the relayer
// it warns on stderr when this clock is behind the deployment's, as grants
// signed in that gap still open the file; direct, it asks the layout.
func TestEndLinksWarnsWhenBehind(t *testing.T) {
	for _, skew := range []time.Duration{0, 2 * time.Second} {
		f := relayfake.New(t)
		key, hash := uploadedThrough(t, f, "shared for a while")
		f.Skew = skew
		code, stdout, stderr := runVerb(endLinks, append(relayerArgs(f), "-hash", hash, "-user-key", key)...)
		cutoff := time.Unix(f.Visibility(1).GrantsCutoff, 0).UTC().Format(time.RFC3339)
		if code != 0 || stdout != "client: end-links: 0x"+hash+": links signed at or before "+cutoff+" no longer open it (file 1)\n" {
			t.Fatalf("skew %s: exit %d, stdout %q, stderr %q", skew, code, stdout, stderr)
		}
		if warned := strings.Contains(stderr, "client: end-links: warning: ") && strings.Contains(stderr, "behind"); warned != (skew > 0) {
			t.Fatalf("skew %s: stderr %q; want a warning: %v", skew, stderr, skew > 0)
		}
		if asks := f.VisibilityAsks(); len(asks) != 1 || asks[0].Kind != relayauth.EndReadGrants {
			t.Fatalf("asks %+v; want one EndReadGrants", asks)
		}
	}
	key, addr := testKeyHex(t)
	hash := strings.Repeat("5b", 32)
	l := &visLayout{}
	code, stdout, _ := runVerb(endLinks, "-layout", serveFakeLayout(t, l), "-insecure-transport", "-hash", hash, "-user-key", keyFile(t, key, 0o600))
	if code != 0 || stdout != "client: end-links: 0x"+hash+": links signed at or before 2026-12-11T14:40:00Z no longer open it (file 4)\n" ||
		len(l.ended) != 1 || common.HexToAddress(l.ended[0].GetUser()) != common.HexToAddress(addr) {
		t.Fatalf("direct: exit %d, stdout %q, requests %v", code, stdout, l.ended)
	}
}

// No file of the key's account with the hash is exit 1, saying so, on
// either path; a refusal prints its hint.
func TestVisibilityOfNoFile(t *testing.T) {
	f := relayfake.New(t)
	key, _ := uploadedThrough(t, f, "mine")
	other := strings.Repeat("ab", 32)
	code, stdout, stderr := runVerb(publish, append(relayerArgs(f), "-hash", other, "-user-key", key)...)
	if code != 1 || stdout != "" || stderr != "client: publish: 0x"+other+": no file of this key's account with this hash\n" {
		t.Fatalf("relayed: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	l := &visLayout{err: status.Error(codes.NotFound, "no such file")}
	if code, _, stderr := runVerb(publish, "-layout", serveFakeLayout(t, l), "-insecure-transport", "-hash", other, "-user-key", key); code != 1 ||
		!strings.Contains(stderr, "no file of this key's account with this hash") {
		t.Fatalf("direct: exit %d, stderr %q", code, stderr)
	}
	l = &visLayout{err: status.Error(codes.PermissionDenied, "ACCOUNT limit_publish")}
	if code, _, stderr := runVerb(publish, "-layout", serveFakeLayout(t, l), "-insecure-transport", "-hash", other, "-user-key", key); code != 1 ||
		!strings.Contains(stderr, "limit_publish") {
		t.Fatalf("refused: exit %d, stderr %q", code, stderr)
	}
}

// A visibility verb without -hash or -user-key, with a malformed hash, or
// through a relayer of another domain is the usage error 2, nothing signed.
func TestVisibilityUsageErrors(t *testing.T) {
	f := relayfake.New(t)
	_, _, key, _ := relayedFile(t, "x")
	hash := strings.Repeat("ab", 32)
	t.Setenv("CLIENT_USER_KEY", "")
	verbs := map[string]func(args []string, stdout, stderr interface{ Write([]byte) (int, error) }) int{"publish": publish, "unpublish": unpublish, "end-links": endLinks}
	for name, verb := range verbs {
		for why, args := range map[string][]string{
			"no hash":         append(relayerArgs(f), "-user-key", key),
			"no key":          append(relayerArgs(f), "-hash", hash),
			"malformed hash":  append(relayerArgs(f), "-hash", "abc", "-user-key", key),
			"other domain":    {"-relayer", f.URL(), "-chain-id", "1", "-payouts", relayfake.Domain.VerifyingContract.Hex(), "-hash", hash, "-user-key", key},
			"cleartext relay": {"-relayer", "http://relayer.example", "-payouts", relayfake.Domain.VerifyingContract.Hex(), "-hash", hash, "-user-key", key},
		} {
			if code, _, stderr := runVerb(verb, args...); code != 2 {
				t.Errorf("%s, %s: exit %d, stderr %q; want 2", name, why, code, stderr)
			}
		}
	}
	if asks := f.VisibilityAsks(); len(asks) != 0 {
		t.Fatalf("asks %+v; want nothing signed", asks)
	}
}
