package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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

// -hot is a paid download through a relayer, signed by a user key: with a
// manifest, without a relayer (-relayer "", or another -layout and no
// -relayer), or without a key, it is a usage error naming what it lacks,
// before anything is asked of the relayer.
func TestDownloadHotRefusesWhatItCannotPay(t *testing.T) {
	f := relayfake.New(t)
	_, manifest, key, _ := relayedFile(t, "abcd")
	out := filepath.Join(t.TempDir(), "out")
	hash := strings.Repeat("ab", 32)
	t.Setenv("CLIENT_USER_KEY", "")
	for name, c := range map[string]struct {
		args []string
		says string
	}{
		"a manifest":     {append(relayerArgs(f), "-hot", "-user-key", key, "-manifest", manifest), "-hash or -object"},
		"-relayer \"\"":  {[]string{"-relayer", "", "-hot", "-user-key", key, "-hash", hash}, "needs a relayer"},
		"another layout": {[]string{"-layout", "127.0.0.1:1", "-hot", "-user-key", key, "-hash", hash}, "needs a relayer"},
		"no key":         {append(relayerArgs(f), "-hot", "-hash", hash), "user key"},
	} {
		code, stderr := download(append(c.args, "-out", out)...)
		if code != 2 || !strings.Contains(stderr, c.says) || !strings.Contains(stderr, "-hot") {
			t.Errorf("%s: exit %d, stderr %q; want the usage error 2 saying %q", name, code, stderr, c.says)
		}
	}
	if got := f.Calls(); len(got) != 0 {
		t.Fatalf("calls %v; want nothing asked of the relayer", got)
	}
}

// download -hot reads a file, or an object piece by piece, from the hot
// nodes on tickets the user key signs for, and puts it at -out.
func TestDownloadHot(t *testing.T) {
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
	if code, stderr := download(append(relayerArgs(f), "-hot", "-user-key", key, "-hash", m.DataHash, "-out", out)...); code != 0 {
		t.Fatalf("download -hot: exit %d, %s", code, stderr)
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
	if code, stderr := download(append(relayerArgs(f), "-hot", "-user-key", key, "-object", id, "-out", out)...); code != 0 {
		t.Fatalf("download -hot -object: exit %d, %s", code, stderr)
	}
	if b, err := os.ReadFile(out); err != nil || string(b) != "the quick brown fox" {
		t.Fatalf("-out holds %q, %v", b, err)
	}
	if got := len(f.TicketAsks()); got != 3 {
		t.Fatalf("%d tickets; want 3: the file's, then the object's list and piece", got)
	}
	if slices.Contains(f.Calls(), "download") {
		t.Fatalf("calls %v; want nothing read through the relayer itself", f.Calls())
	}
}

// A refused hot download exits 1 naming why and the free path, and reads
// nothing in its place: an account refusal for a verdict's stop (402), or no
// hot node to try (NO_HOT_NODE). -out is left as it was.
func TestDownloadHotRefused(t *testing.T) {
	file, manifest, key, _ := relayedFile(t, "the quick brown fox")
	for name, c := range map[string]struct {
		nodes  int
		refuse *relayfake.Refusal
		says   []string
	}{
		"no funds": {1, &relayfake.Refusal{Status: 402, Code: "FailedPrecondition", Reason: "ACCOUNT", AccountReason: "no_funds", ConsoleURL: "https://console.example"},
			[]string{"ACCOUNT no_funds", "tops it up at https://console.example"}},
		"no node": {0, nil, []string{"NO_HOT_NODE"}},
	} {
		f := relayfake.New(t)
		for range c.nodes {
			f.AddHotNode(t, 7)
		}
		f.OnTicket = func(*relayfake.Upload, []uint64) *relayfake.Refusal { return c.refuse }
		if code, _, stderr := runVerb(upload, append(relayerArgs(f), "-file", file, "-user-key", key)...); code != 0 {
			t.Fatalf("upload: exit %d, %s", code, stderr)
		}
		m, _ := transfer.LoadManifest(manifest)
		dir := t.TempDir()
		code, stderr := download(append(relayerArgs(f), "-hot", "-user-key", key, "-hash", m.DataHash, "-out", filepath.Join(dir, "out"))...)
		if code != 1 || !strings.Contains(stderr, "without -hot") {
			t.Errorf("%s: exit %d, stderr %q; want 1, naming the free path", name, code, stderr)
		}
		for _, s := range c.says {
			if !strings.Contains(stderr, s) {
				t.Errorf("%s: stderr %q; want it to say %q", name, stderr, s)
			}
		}
		entries(t, dir)
		if slices.Contains(f.Calls(), "download") {
			t.Errorf("%s: calls %v; want nothing read through the relayer in its place", name, f.Calls())
		}
	}
}
