package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/internal/relayfake"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
)

// download runs runDownload with args, and answers its exit code and
// stderr.
func download(args ...string) (int, string) {
	var stderr strings.Builder
	code := runDownload(args, &stderr)
	return code, stderr.String()
}

// A download is read hot through a relayer: without one (-relayer "") it
// is a usage error naming it, before anything is asked of the relayer.
func TestDownloadNeedsRelayer(t *testing.T) {
	f := relayfake.New(t)
	_, _, key, _ := relayedFile(t, "abcd")
	out := filepath.Join(t.TempDir(), "out")
	code, stderr := download("-relayer", "", "-user-key", key, "-hash", strings.Repeat("ab", 32), "-out", out)
	if code != 2 || !strings.Contains(stderr, "a download needs a relayer") {
		t.Errorf("exit %d, stderr %q; want the usage error 2 saying a download needs a relayer", code, stderr)
	}
	if got := f.Calls(); len(got) != 0 {
		t.Fatalf("calls %v; want nothing asked of the relayer", got)
	}
}

// download with neither -user-key nor CLIENT_USER_KEY asks the relayer for
// anonymous tickets, signed by no one, and writes the file whole; a
// CLIENT_USER_KEY that is no key is still the usage error.
func TestDownloadAnonymousWithoutKey(t *testing.T) {
	f := relayfake.New(t)
	f.AddHotNode(t, 7)
	file, manifest, key, _ := relayedFile(t, "the quick brown fox")
	if code, _, stderr := runVerb(upload, append(relayerArgs(f), "-file", file, "-user-key", key)...); code != 0 {
		t.Fatalf("upload: exit %d, %s", code, stderr)
	}
	m, err := transfer.LoadManifest(manifest)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLIENT_USER_KEY", "")
	out := filepath.Join(t.TempDir(), "out")
	if code, stderr := download(append(relayerArgs(f), "-hash", m.DataHash, "-out", out)...); code != 0 {
		t.Fatalf("download: exit %d, %s", code, stderr)
	}
	if b, err := os.ReadFile(out); err != nil || string(b) != "the quick brown fox" {
		t.Fatalf("-out holds %q, %v", b, err)
	}
	if got := f.TicketAsks(); len(got) != 1 || !got[0].Anonymous || got[0].User != (common.Address{}) {
		t.Fatalf("tickets %+v; want one, anonymous", got)
	}
	t.Setenv("CLIENT_USER_KEY", "not a key")
	if code, stderr := download(append(relayerArgs(f), "-hash", m.DataHash, "-out", out)...); code != 2 || !strings.Contains(stderr, "not a valid hex") {
		t.Fatalf("a bad CLIENT_USER_KEY: exit %d, stderr %q; want the usage error 2", code, stderr)
	}
}

// download reads a file, or an object piece by piece, from the hot nodes
// on tickets the user key signs for, and puts it at -out; nothing is read
// through the relayer itself.
func TestDownloadReadsHot(t *testing.T) {
	f := relayfake.New(t)
	f.AddHotNode(t, 7)
	file, manifest, key, user := relayedFile(t, "the quick brown fox")
	if code, _, stderr := runVerb(upload, append(relayerArgs(f), "-file", file, "-user-key", key)...); code != 0 {
		t.Fatalf("upload: exit %d, %s", code, stderr)
	}
	m, err := transfer.LoadManifest(manifest)
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "out")
	if code, stderr := download(append(relayerArgs(f), "-user-key", key, "-hash", m.DataHash, "-out", out)...); code != 0 {
		t.Fatalf("download -hash: exit %d, %s", code, stderr)
	}
	if b, err := os.ReadFile(out); err != nil || string(b) != "the quick brown fox" {
		t.Fatalf("-out holds %q, %v", b, err)
	}
	if got := f.TicketAsks(); len(got) != 1 || got[0].User.Hex() != user {
		t.Fatalf("tickets %+v; want one, signed by %s", got, user)
	}

	code, stdout, stderr := runVerb(upload, append(relayerArgs(f), "-file", file, "-user-key", key, "-object")...)
	id, ok := strings.CutPrefix(stdout, "client: upload: object ")
	if code != 0 || !ok {
		t.Fatalf("upload -object: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	id, _, _ = strings.Cut(id, " ")
	if code, stderr := download(append(relayerArgs(f), "-user-key", key, "-object", id, "-out", out)...); code != 0 {
		t.Fatalf("download -object: exit %d, %s", code, stderr)
	}
	if b, err := os.ReadFile(out); err != nil || string(b) != "the quick brown fox" {
		t.Fatalf("-out holds %q, %v", b, err)
	}
	if got := len(f.TicketAsks()); got != 3 {
		t.Fatalf("%d tickets; want 3: the file's, then the object's list and piece", got)
	}
	if calls := f.Calls(); slices.Contains(calls, "download") || slices.Contains(calls, "file info") {
		t.Fatalf("calls %v; want nothing read through the relayer itself", calls)
	}
}

// A refused download exits 1 naming why and what to do, offers no other
// path and reads nothing in its place: an account refusal for a verdict's
// stop (402), no hot node left to try (NO_HOT_NODE once the only node
// failed), a deployment without hot storage (501), no file the key's
// account reads (404), an owner that cannot pay (402 OWNER_CANNOT_PAY), or
// a grant that does not open the file (401 READ_GRANT_INVALID). -out is left
// as it was.
func TestDownloadRefusedNamesNoOtherPath(t *testing.T) {
	file, manifest, key, _ := relayedFile(t, "the quick brown fox")
	for name, c := range map[string]struct {
		nodes  int
		hangUp bool
		refuse *relayfake.Refusal
		says   []string
	}{
		"no funds": {1, false, &relayfake.Refusal{Status: 402, Code: "FailedPrecondition", Reason: "ACCOUNT", AccountReason: "no_funds", ConsoleURL: "https://console.example"},
			[]string{"ACCOUNT no_funds", "tops it up at https://console.example"}},
		"no node":        {1, true, nil, []string{"NO_HOT_NODE", hintNoHotNode}},
		"no downloads":   {1, false, &relayfake.Refusal{Status: 501, Code: "Unimplemented"}, []string{"501", hintNoDownloads}},
		"another's file": {1, false, &relayfake.Refusal{Status: 404, Code: "NotFound"}, []string{"404", hintNotFound}},
		"owner cannot pay": {1, false, &relayfake.Refusal{Status: 402, Code: "FailedPrecondition", Reason: "OWNER_CANNOT_PAY"},
			[]string{"OWNER_CANNOT_PAY", hintOwnerCannotPay}},
		"another file's grant": {1, false, &relayfake.Refusal{Status: 401, Code: "PermissionDenied", Reason: "READ_GRANT_INVALID"},
			[]string{"READ_GRANT_INVALID", hintBadGrant}},
	} {
		f := relayfake.New(t)
		for range c.nodes {
			f.AddHotNode(t, 7)
		}
		f.OnTicket = func(*relayfake.Upload, relayfake.TicketAsk) *relayfake.Refusal { return c.refuse }
		if c.hangUp {
			// The renewal avoiding the node that hung up finds none left,
			// which is final at once: a first ticket's NO_HOT_NODE would be
			// asked again for the CLI's 3-minute hot wait.
			f.OnHotGet = func(*relayfake.Upload, uint64) *relayfake.DownloadPlan { return &relayfake.DownloadPlan{HangUp: true} }
		}
		if code, _, stderr := runVerb(upload, append(relayerArgs(f), "-file", file, "-user-key", key)...); code != 0 {
			t.Fatalf("upload: exit %d, %s", code, stderr)
		}
		m, _ := transfer.LoadManifest(manifest)
		dir := t.TempDir()
		start := time.Now()
		code, stderr := download(append(relayerArgs(f), "-user-key", key, "-hash", m.DataHash, "-out", filepath.Join(dir, "out"))...)
		if code != 1 || strings.Contains(stderr, "free") || strings.Contains(stderr, "without") {
			t.Errorf("%s: exit %d, stderr %q; want 1, naming no other path", name, code, stderr)
		}
		if took := time.Since(start); took > 10*time.Second {
			t.Errorf("%s: download took %v; want it final at once", name, took)
		}
		for _, s := range c.says {
			if !strings.Contains(stderr, s) {
				t.Errorf("%s: stderr %q; want it to say %q", name, stderr, s)
			}
		}
		entries(t, dir)
		if calls := f.Calls(); slices.Contains(calls, "download") || slices.Contains(calls, "file info") {
			t.Errorf("%s: calls %v; want nothing read through the relayer in its place", name, calls)
		}
	}
}

// An object whose piece the key's account cannot read, as an unfinished
// upload's, fails its download on that piece, saying it is not stored, and
// with no hint about the key: the list was read, so the key is not why.
func TestDownloadOfAnObjectMissingAPieceNamesThePiece(t *testing.T) {
	f := objectFake(t)
	f.AddHotNode(t, 7)
	_, _, key, _ := relayedFile(t, "")
	id := uploadObject(t, f, objectContent, key)
	var piece string
	f.OnTicket = func(u *relayfake.Upload, _ relayfake.TicketAsk) *relayfake.Refusal {
		if h := u.DataHash.Hex()[2:]; h != id && (piece == "" || piece == h) {
			piece = h
			return &relayfake.Refusal{Status: 404, Code: "NotFound"}
		}
		return nil
	}
	code, stderr := download(append(relayerArgs(f), "-user-key", key, "-object", id, "-out", filepath.Join(t.TempDir(), "out"))...)
	if code != 1 || !strings.Contains(stderr, "is not stored") || strings.Contains(stderr, hintNotFound) {
		t.Fatalf("exit %d, stderr %q; want 1, naming the piece not stored, without the hint %q", code, stderr, hintNotFound)
	}
}
