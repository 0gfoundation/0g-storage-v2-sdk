package main

import (
	"context"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/internal/relayfake"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
)

// upload -public -paid-by owner stores the file through the relayer, then
// publishes it, printing the upload's line, then the publish's and its link.
func TestUploadPublicPublishesAfterTheUpload(t *testing.T) {
	f := relayfake.New(t)
	file, _, key, _ := relayedFile(t, "the quick brown fox")
	code, stdout, stderr := runVerb(upload, append(relayerArgs(f), "-file", file, "-user-key", key, "-public", "-paid-by", "owner")...)
	lines := strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
	if code != 0 || len(lines) != 3 || !strings.Contains(lines[0], "fileId=1 available") ||
		!strings.Contains(lines[1], " is public (file 1, account ") || !strings.HasPrefix(lines[2], "link="+f.URL()+"/v1/files/") {
		t.Fatalf("upload -public: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	calls := strings.Join(f.Calls(), ",")
	if strings.LastIndex(calls, "complete") > strings.Index(calls, "publish") || !f.Visibility(1).Public {
		t.Fatalf("calls %s, row %+v; want the publish after the completion, applied", calls, f.Visibility(1))
	}
}

// upload -object -public stores an object, then publishes its list as an
// object, which opens the pieces it names.
func TestUploadPublicObject(t *testing.T) {
	f := relayfake.New(t)
	file, _, key, _ := relayedFile(t, "an object of a few pieces")
	code, stdout, stderr := runVerb(upload, append(relayerArgs(f), "-file", file, "-user-key", key, "-object", "-public")...)
	if code != 0 || !strings.Contains(stdout, "object ") || !strings.Contains(stdout, " is public as an object (file ") {
		t.Fatalf("upload -object -public: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	asks := f.VisibilityAsks()
	if len(asks) != 1 || asks[0].Kind != relayauth.PublishObject || !strings.Contains(stdout, "object "+strings.TrimPrefix(asks[0].Hash.Hex(), "0x")) {
		t.Fatalf("asks %+v, stdout %q; want one PublishObject of the object's id", asks, stdout)
	}
}

// The same upload again with -public dedups and still publishes: a publish
// that failed after its upload is retried so.
func TestUploadPublicOnADedupStillPublishes(t *testing.T) {
	f := relayfake.New(t)
	file, _, key, _ := relayedFile(t, "dedup me")
	args := append(relayerArgs(f), "-file", file, "-user-key", key)
	if code, _, stderr := runVerb(upload, args...); code != 0 {
		t.Fatalf("first upload: exit %d, %s", code, stderr)
	}
	code, stdout, stderr := runVerb(upload, append(args, "-public")...)
	if code != 0 || !strings.Contains(stdout, "dedup") || !strings.Contains(stdout, " is public (file 1") {
		t.Fatalf("again with -public: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if asks := f.VisibilityAsks(); len(asks) != 1 || asks[0].Kind != relayauth.Publish {
		t.Fatalf("asks %+v; want one Publish", asks)
	}
}

// An upload stored but refused its publish exits 1, its upload line
// printed, stderr saying the file is stored and private and how to
// publish it, with the refusal's hint.
func TestUploadPublicFailedPublishExits1(t *testing.T) {
	f := relayfake.New(t)
	f.OnVisibility = func(*relayfake.Upload, relayauth.Kind) *relayfake.VisibilityPlan {
		return &relayfake.VisibilityPlan{Refuse: &relayfake.Refusal{Status: 403, Code: "PermissionDenied", Reason: "ACCOUNT", AccountReason: "limit_publish"}}
	}
	file, _, key, _ := relayedFile(t, "refused a publish")
	code, stdout, stderr := runVerb(upload, append(relayerArgs(f), "-file", file, "-user-key", key, "-public")...)
	if code != 1 || !strings.Contains(stdout, "fileId=1 available") || strings.Contains(stdout, "is public") ||
		!strings.Contains(stderr, "stored and private") || !strings.Contains(stderr, "-public") || !strings.Contains(stderr, "publish limit") {
		t.Fatalf("refused publish: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

// dedupVisLayout answers every upload as a dedup and records the
// visibility asks, as visLayout does.
type dedupVisLayout struct {
	dedupLayout
	vis visLayout
}

func (l *dedupVisLayout) SetFileVisibility(ctx context.Context, req *layoutv1.SetFileVisibilityRequest) (*layoutv1.SetFileVisibilityResponse, error) {
	return l.vis.SetFileVisibility(ctx, req)
}

// upload -public direct publishes the stored file over the upload's own
// layout connection.
func TestUploadPublicDirect(t *testing.T) {
	l := &dedupVisLayout{dedupLayout: dedupLayout{t: t}}
	content := []byte("stored, then public")
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, content, 0o600); err != nil {
		t.Fatal(err)
	}
	k, _ := testKeyHex(t)
	code, stdout, stderr := runVerb(upload, "-layout", serveFakeLayout(t, l), "-insecure-transport", "-file", file, "-user-key", keyFile(t, k, 0o600), "-public", "-paid-by", "owner")
	want := clientManifest(t, content).DataHash
	if code != 0 || stdout != "client: publish: 0x"+want+" is public (file 4, account 11111111-2222-4333-8444-555555555555): the account pays for its downloads\n" {
		t.Fatalf("upload -public direct: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if v := l.vis.vis; len(v) != 1 || hex.EncodeToString(v[0].GetDataHash()) != want || !v[0].GetPublic() || v[0].GetObject() || v[0].GetPaidBy() != "owner" {
		t.Fatalf("visibility asks %v; want one publish of %s, paid by the owner", v, want)
	}
}

// upload -paid-by goes with -public and is the owner: anything else, another
// account's agreement among it, which is signed once the file is stored, is a
// usage error before a byte is sent.
func TestUploadPaidByNeedsPublic(t *testing.T) {
	f := relayfake.New(t)
	file, _, key, _ := relayedFile(t, "never sent")
	for name, args := range map[string][]string{
		"without -public": {"-paid-by", "owner"},
		"another word":    {"-public", "-paid-by", "readers"},
		"nothing":         {"-public", "-paid-by", ""},
		"an agreement": {"-public", "-paid-by", relayauth.Payer{Account: "0193a8f0-6c1e-7a00-8000-00000000000b", SignedAt: 1_800_000_000,
			Signature: make([]byte, 65)}.String()},
	} {
		if code, _, stderr := runVerb(upload, append(append(relayerArgs(f), "-file", file, "-user-key", key), args...)...); code != 2 || !strings.Contains(stderr, "-paid-by") {
			t.Errorf("%s: exit %d, stderr %q; want the usage error", name, code, stderr)
		}
	}
	if calls := f.Calls(); len(calls) != 0 {
		t.Fatalf("the relayer was asked %v", calls)
	}
}
