package main

import (
	"context"
	"errors"
	"flag"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/grpc"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/internal/relayfake"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// relayerArgs go through f, signing on its domain.
func relayerArgs(f *relayfake.Relayer) []string {
	return []string{"-relayer", f.URL(), "-chain-id", "16602", "-payouts", relayfake.Domain.VerifyingContract.Hex()}
}

// relayedFile writes content to a file and a fresh key to a 0600 file, and
// returns their paths, the manifest path beside the file, and the key's
// address.
func relayedFile(t *testing.T, content string) (file, manifest, key, user string) {
	t.Helper()
	dir := t.TempDir()
	file = filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	k, addr := testKeyHex(t)
	return file, file + ".manifest.json", keyFile(t, k, 0o600), addr
}

// runVerb runs verb's run function with args, and answers its exit code and
// output.
func runVerb(verb func(args []string, stdout, stderr interface{ Write([]byte) (int, error) }) int, args ...string) (int, string, string) {
	var stdout, stderr strings.Builder
	code := verb(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func upload(args []string, stdout, stderr interface{ Write([]byte) (int, error) }) int {
	return runUpload(args, stdout, stderr)
}
func remove(args []string, stdout, stderr interface{ Write([]byte) (int, error) }) int {
	return runDelete(args, stdout, stderr)
}
func list(args []string, stdout, stderr interface{ Write([]byte) (int, error) }) int {
	return runList(args, stdout, stderr)
}

// parseRelayerFlags parses args on a verb's transport and relayer flags.
func parseRelayerFlags(t *testing.T, args ...string) relayerFlags {
	t.Helper()
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	addTransportFlags(fs)
	rf := addRelayerFlags(fs)
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	return rf
}

// The relayer flags default to the testnet's chain id and StoragePayouts,
// and to the testnet's relayer while -layout is left at the testnet's too:
// another layout is the direct path unless -relayer names one, and
// -relayer "" is the direct path whatever the layout.
func TestRelayerFlagsDefaultToTheTestnet(t *testing.T) {
	rf := parseRelayerFlags(t)
	if rf.effective() != "https://galileo-storage-v2-relayer.0g.ai" || *rf.chainID != 16602 || *rf.payouts != testnetStoragePayouts || rf.names() {
		t.Fatalf("defaults: relayer %q (named %v) -chain-id %d -payouts %s", rf.effective(), rf.names(), *rf.chainID, *rf.payouts)
	}
	rf = parseRelayerFlags(t, "-payouts", relayfake.Domain.VerifyingContract.Hex())
	if c, err := rf.client(nil); c == nil || err != nil {
		t.Fatalf("the default relayer under -payouts gave %v, %v; want the testnet's relayer", c, err)
	}
	for _, args := range [][]string{{"-layout", "127.0.0.1:9100"}, {"-relayer", ""}, {"-relayer", "", "-layout", "127.0.0.1:9100"}} {
		rf := parseRelayerFlags(t, args...)
		if c, err := rf.client(nil); c != nil || err != nil || rf.names() {
			t.Fatalf("%q gave %v, %v (named %v); want the direct path, no relayer named", args, c, err, rf.names())
		}
	}
	rf = parseRelayerFlags(t, "-layout", "127.0.0.1:9100", "-relayer", "https://relayer.example", "-chain-id", "7",
		"-payouts", relayfake.Domain.VerifyingContract.Hex())
	if rf.effective() != "https://relayer.example" || !rf.names() {
		t.Fatalf("-layout and -relayer: relayer %q (named %v)", rf.effective(), rf.names())
	}
	if c, err := rf.client(nil); c == nil || err != nil {
		t.Fatalf("-relayer https://relayer.example gave %v, %v", c, err)
	}
}

// A relayer over plain HTTP away from loopback, a malformed StoragePayouts or
// chain id 0 is a usage error, before any file is read or request sent.
func TestRelayerFlagsRefused(t *testing.T) {
	file, _, key, _ := relayedFile(t, "abc")
	hash := strings.Repeat("ab", 32)
	payouts := relayfake.Domain.VerifyingContract.Hex()
	for name, flags := range map[string][]string{
		"cleartext": {"-relayer", "http://relayer.example", "-payouts", payouts},
		"payouts":   {"-relayer", "https://relayer.example", "-payouts", "0x12"},
		"chain 0":   {"-relayer", "https://relayer.example", "-chain-id", "0", "-payouts", payouts},
	} {
		for verb, run := range map[string]func() int{
			"upload": func() int { c, _, _ := runVerb(upload, append(flags, "-file", file, "-user-key", key)...); return c },
			"delete": func() int { c, _, _ := runVerb(remove, append(flags, "-hash", hash, "-user-key", key)...); return c },
			"list":   func() int { c, _, _ := runVerb(list, append(flags, "-user-key", key)...); return c },
			"download": func() int {
				var stderr strings.Builder
				return runDownload(append(flags, "-hash", hash, "-out", filepath.Join(t.TempDir(), "out")), &stderr)
			},
		} {
			if code := run(); code != 2 {
				t.Errorf("%s %s: exit %d, want the usage error 2", verb, name, code)
			}
		}
	}
}

// A -payouts of the zero address names no deployment: a relayed command
// given it is the usage error 2 naming the flag, before any request.
func TestRelayedCommandNeedsPayouts(t *testing.T) {
	f := relayfake.New(t)
	file, _, key, _ := relayedFile(t, "abc")
	code, _, stderr := runVerb(upload, "-relayer", f.URL(), "-chain-id", "16602", "-payouts", "0x0000000000000000000000000000000000000000", "-file", file, "-user-key", key)
	if code != 2 || !strings.Contains(stderr, "no StoragePayouts address: pass -payouts") {
		t.Fatalf("upload -relayer -payouts 0x0: exit %d, stderr %q; want the usage error naming -payouts", code, stderr)
	}
	if calls := f.Calls(); len(calls) != 0 {
		t.Fatalf("calls = %v, want none", calls)
	}
}

// A -chain-id or -payouts other than the relayer's deployment's is a usage
// error naming both domains, found before anything is signed: an upload or
// a delete signed under it would be billed to, or refused for, another
// address.
func TestRelayerOfAnotherDomainRefused(t *testing.T) {
	f := relayfake.New(t)
	file, _, key, _ := relayedFile(t, "abcdefgh")
	other := []string{"-relayer", f.URL(), "-chain-id", "1", "-payouts", relayfake.Domain.VerifyingContract.Hex()}
	for verb, run := range map[string]func() (int, string){
		"upload": func() (int, string) {
			c, _, e := runVerb(upload, append(other, "-file", file, "-user-key", key)...)
			return c, e
		},
		"delete": func() (int, string) {
			c, _, e := runVerb(remove, append(other, "-hash", strings.Repeat("ab", 32), "-user-key", key)...)
			return c, e
		},
	} {
		code, stderr := run()
		if code != 2 || !strings.Contains(stderr, "chain 16602") || !strings.Contains(stderr, "chain 1,") ||
			!strings.Contains(stderr, "-chain-id") || !strings.Contains(stderr, "-payouts") {
			t.Errorf("%s through a relayer of another domain: exit %d, stderr %q; want the usage error naming both, and the flags", verb, code, stderr)
		}
	}
	for _, c := range f.Calls() {
		if c != "info" {
			t.Fatalf("calls = %v, want nothing signed", f.Calls())
		}
	}
}

// upload -relayer stores the file through the relayer, billed to the key's
// address, and writes the manifest from the reservation's start and the
// moved map, as a direct upload writes it.
func TestUploadThroughTheRelayer(t *testing.T) {
	f := relayfake.New(t)
	f.OnPart = func(_ *relayfake.Upload, from, _ int) *relayfake.PartPlan {
		return &relayfake.PartPlan{Move: map[int]uint64{2: 77}}
	}
	file, manifest, key, user := relayedFile(t, "the quick brown")
	code, stdout, stderr := runVerb(upload, append(relayerArgs(f), "-file", file, "-user-key", key)...)
	if code != 0 || !strings.Contains(stdout, "fileId=1 available") || !strings.Contains(stdout, "dataHash=") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	m, err := transfer.LoadManifest(manifest)
	if err != nil || m.Validate() != nil || len(m.Positions) != 4 || m.Positions[2] != 77 || m.Positions[3] != 3 {
		t.Fatalf("manifest = %+v, %v; want chunk 2 where it moved", m, err)
	}
	if u := f.Upload(1); u.User.Hex() != user || !u.Available {
		t.Fatalf("the upload is %s's, available %v; want %s's", u.User.Hex(), u.Available, user)
	}
}

// A dedup through the relayer keeps a manifest of this content and removes
// one of other content, which the relayer's API cannot rewrite.
func TestUploadThroughTheRelayerDedup(t *testing.T) {
	f := relayfake.New(t)
	file, manifest, key, _ := relayedFile(t, "dedup me")
	args := append(relayerArgs(f), "-file", file, "-user-key", key)
	if code, _, stderr := runVerb(upload, args...); code != 0 {
		t.Fatalf("first upload: exit %d, %s", code, stderr)
	}
	code, stdout, _ := runVerb(upload, args...)
	if code != 0 || !strings.Contains(stdout, "fileId=1 dedup") {
		t.Fatalf("again: exit %d, stdout %q", code, stdout)
	}
	if m, err := transfer.LoadManifest(manifest); err != nil || len(m.Positions) != 2 {
		t.Fatalf("the manifest of this content = %+v, %v; want it kept", m, err)
	}
	if err := otherManifest.Save(manifest); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := runVerb(upload, args...); code != 0 || !strings.Contains(stderr, "removed the manifest") {
		t.Fatalf("over another manifest: exit %d, stderr %q", code, stderr)
	}
	if _, err := os.Stat(manifest); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("stat %s = %v, want the other content's manifest removed", manifest, err)
	}
}

// An upload the relayer cannot complete yet saves the manifest so far and
// exits 1; a refusal exits 1 naming the relayer's reason.
func TestUploadThroughTheRelayerFails(t *testing.T) {
	f := relayfake.New(t)
	f.OnComplete = func(u *relayfake.Upload) *relayfake.Refusal {
		delete(u.Stored, 0) // a replica keeps losing chunk 0
		return nil
	}
	file, manifest, key, _ := relayedFile(t, "abcdefgh")
	code, stdout, _ := runVerb(upload, append(relayerArgs(f), "-file", file, "-user-key", key)...)
	if code != 1 || !strings.Contains(stdout, "not yet available") {
		t.Fatalf("exit %d, stdout %q; want 1 and not yet available", code, stdout)
	}
	if m, err := transfer.LoadManifest(manifest); err != nil || len(m.Positions) != 2 {
		t.Fatalf("manifest = %+v, %v; want the manifest so far", m, err)
	}
	g := relayfake.New(t)
	g.OnPart = func(*relayfake.Upload, int, int) *relayfake.PartPlan {
		return &relayfake.PartPlan{Store: relayfake.Chunks(0), Refuse: &relayfake.Refusal{Status: 402, Code: "FailedPrecondition", Reason: "ACCOUNT",
			AccountReason: "no_funds", ConsoleURL: "https://console.example"}}
	}
	if code, _, stderr := runVerb(upload, append(relayerArgs(g), "-file", file, "-user-key", key)...); code != 1 || !strings.Contains(stderr, "ACCOUNT no_funds") {
		t.Fatalf("refused: exit %d, stderr %q", code, stderr)
	}
}

// Through a relayer, a replica holding other bytes at completion reports as
// a direct upload's does, not yet available with the manifest so far, exit
// 1; a chunk unlike its leaf fails the upload, exit 1, with no manifest.
func TestUploadThroughTheRelayerMismatches(t *testing.T) {
	f := relayfake.New(t)
	f.OnComplete = func(*relayfake.Upload) *relayfake.Refusal {
		return &relayfake.Refusal{Status: 409, Code: "FailedPrecondition", Reason: "HASH_MISMATCH"}
	}
	file, manifest, key, _ := relayedFile(t, "abcdefgh")
	code, stdout, _ := runVerb(upload, append(relayerArgs(f), "-file", file, "-user-key", key)...)
	if code != 1 || !strings.Contains(stdout, "not yet available") || !strings.Contains(stdout, "HASH_MISMATCH") {
		t.Fatalf("hash mismatch: exit %d, stdout %q; want 1, not yet available, naming HASH_MISMATCH", code, stdout)
	}
	if m, err := transfer.LoadManifest(manifest); err != nil || len(m.Positions) != 2 {
		t.Fatalf("manifest = %+v, %v; want the manifest so far", m, err)
	}
	g := relayfake.New(t)
	g.OnPart = func(*relayfake.Upload, int, int) *relayfake.PartPlan {
		return &relayfake.PartPlan{Store: relayfake.Chunks(0), Refuse: &relayfake.Refusal{Status: 409, Code: "InvalidArgument", Reason: "CHUNK_MISMATCH"}}
	}
	file, manifest, key, _ = relayedFile(t, "abcdefgh")
	if code, stdout, stderr := runVerb(upload, append(relayerArgs(g), "-file", file, "-user-key", key)...); code != 1 || strings.Contains(stdout, "not yet available") || !strings.Contains(stderr, "CHUNK_MISMATCH") {
		t.Fatalf("chunk mismatch: exit %d, stdout %q, stderr %q; want 1 naming CHUNK_MISMATCH", code, stdout, stderr)
	}
	if _, err := os.Stat(manifest); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("stat %s = %v, want no manifest", manifest, err)
	}
}

// download -hash -relayer writes the file the relayer streams to -out;
// -relayer with -manifest is a usage error naming the relayed reads, a
// manifest's positions being read directly.
func TestDownloadThroughTheRelayer(t *testing.T) {
	f := relayfake.New(t)
	file, manifest, key, _ := relayedFile(t, "the quick brown fox")
	if code, _, stderr := runVerb(upload, append(relayerArgs(f), "-file", file, "-user-key", key)...); code != 0 {
		t.Fatalf("upload: exit %d, %s", code, stderr)
	}
	m, err := transfer.LoadManifest(manifest)
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "out")
	var stderr strings.Builder
	if code := runDownload(append(relayerArgs(f), "-hash", m.DataHash, "-out", out), &stderr); code != 0 {
		t.Fatalf("download: exit %d, %s", code, stderr.String())
	}
	if b, err := os.ReadFile(out); err != nil || string(b) != "the quick brown fox" {
		t.Fatalf("-out holds %q, %v", b, err)
	}
	stderr.Reset()
	if code := runDownload(append(relayerArgs(f), "-manifest", manifest, "-out", out), &stderr); code != 2 || !strings.Contains(stderr.String(), "-hash or -object") {
		t.Fatalf("download -manifest -relayer: exit %d, stderr %q; want the usage error naming -hash and -object", code, stderr.String())
	}
}

// delete -relayer deletes the caller's file through the relayer, signed as a
// Delete, and reports it as a direct delete does.
func TestDeleteThroughTheRelayer(t *testing.T) {
	f := relayfake.New(t)
	file, manifest, key, _ := relayedFile(t, "delete me")
	if code, _, stderr := runVerb(upload, append(relayerArgs(f), "-file", file, "-user-key", key)...); code != 0 {
		t.Fatalf("upload: exit %d, %s", code, stderr)
	}
	m, _ := transfer.LoadManifest(manifest)
	args := append(relayerArgs(f), "-hash", m.DataHash, "-user-key", key)
	if code, stdout, stderr := runVerb(remove, args...); code != 0 || stdout != "client: delete: 0x"+m.DataHash+" deleted (file 1); erasing 3 chunks from the storage nodes\n" {
		t.Fatalf("delete: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if code, stdout, _ := runVerb(remove, args...); code != 0 || !strings.Contains(stdout, "already deleted") {
		t.Fatalf("delete again: exit %d, stdout %q", code, stdout)
	}
	if code, _, stderr := runVerb(remove, append(relayerArgs(f), "-hash", strings.Repeat("ab", 32), "-user-key", key)...); code != 1 || !strings.Contains(stderr, "no file with this hash") {
		t.Fatalf("delete of no file: exit %d, stderr %q", code, stderr)
	}
}

// list -relayer prints the key's files newest first, a page at a time, the
// next page's -before last; another key lists none of them.
func TestListThroughTheRelayer(t *testing.T) {
	f := relayfake.New(t)
	k, _ := testKeyHex(t)
	key := keyFile(t, k, 0o600)
	for _, content := range []string{"aaaa", "bbbbbbbb", "cc"} {
		file := filepath.Join(t.TempDir(), "f")
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if code, _, stderr := runVerb(upload, append(relayerArgs(f), "-file", file, "-user-key", key)...); code != 0 {
			t.Fatalf("upload: exit %d, %s", code, stderr)
		}
	}
	code, stdout, stderr := runVerb(list, append(relayerArgs(f), "-user-key", key, "-limit", "2")...)
	lines := strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
	if code != 0 || len(lines) != 3 || !strings.Contains(lines[0], "fileId=3 ") || !strings.Contains(lines[0], "size=2 ") ||
		!strings.Contains(lines[0], "availableAt=2026-09-21T") || !strings.Contains(lines[1], "fileId=2 ") || lines[2] != "client: list: more: -before 2" {
		t.Fatalf("first page: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if code, stdout, _ := runVerb(list, append(relayerArgs(f), "-user-key", key, "-before", "2")...); code != 0 || strings.Count(stdout, "\n") != 1 || !strings.Contains(stdout, "fileId=1 ") {
		t.Fatalf("last page: exit %d, stdout %q", code, stdout)
	}
	o, _ := testKeyHex(t)
	if code, stdout, _ := runVerb(list, append(relayerArgs(f), "-user-key", keyFile(t, o, 0o600))...); code != 0 || stdout != "client: list: no files\n" {
		t.Fatalf("another key's: exit %d, stdout %q", code, stdout)
	}
}

// listLayout answers ListFiles with page, and records the requests.
type listLayout struct {
	layoutv1.UnimplementedLayoutServiceServer
	reqs []*layoutv1.ListFilesRequest
	page *layoutv1.ListFilesResponse
}

func (l *listLayout) ListFiles(_ context.Context, req *layoutv1.ListFilesRequest) (*layoutv1.ListFilesResponse, error) {
	l.reqs = append(l.reqs, req)
	return l.page, nil
}

// list lists the key's account's files, the layout's ListFiles asked
// directly for the key's address over a connection bound to the key; there
// is no -user, so no one lists another's; a -limit past 1000, or no key, is
// a usage error (storage-accounts-design.md §7).
func TestListNeedsNoUser(t *testing.T) {
	if os.Getenv("ZG_LIST_WITH_USER") == "1" {
		// The child: -user is no flag of list's, which exits 2 naming it.
		os.Exit(runList([]string{"-user", "0x" + strings.Repeat("00", 20)}, os.Stdout, os.Stderr))
	}
	l := &listLayout{page: &layoutv1.ListFilesResponse{Files: []*layoutv1.ListedFile{
		{FileId: 9, DataHash: make([]byte, 32), FileSize: 320, AvailableAt: 1_790_000_000},
	}, NextBeforeFileId: 9}}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gs := grpc.NewServer()
	layoutv1.RegisterLayoutServiceServer(gs, l)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)
	k, user := testKeyHex(t)
	code, stdout, stderr := runVerb(list, "-layout", lis.Addr().String(), "-insecure-transport", "-user-key", keyFile(t, k, 0o600), "-limit", "1", "-before", "12")
	want := "client: list: fileId=9 dataHash=" + strings.Repeat("00", 32) + " size=320 availableAt=2026-09-21T14:13:20Z\nclient: list: more: -before 9\n"
	if code != 0 || stdout != want {
		t.Fatalf("exit %d, stdout %q, stderr %q; want %q", code, stdout, stderr, want)
	}
	if len(l.reqs) != 1 || l.reqs[0].GetUser() != user || l.reqs[0].GetLimit() != 1 || l.reqs[0].GetBeforeFileId() != 12 {
		t.Fatalf("requests = %v, want one for the key's %s", l.reqs, user)
	}

	child := exec.Command(os.Args[0], "-test.run=^TestListNeedsNoUser$")
	child.Env = append(os.Environ(), "ZG_LIST_WITH_USER=1")
	out, err := child.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(string(out), "flag provided but not defined: -user") {
		t.Fatalf("list -user: %v, output %q; want exit 2, -user an unknown flag", err, out)
	}

	t.Setenv("CLIENT_USER_KEY", "")
	for name, args := range map[string][]string{
		"limit":  {"-user-key", keyFile(t, k, 0o600), "-limit", "1001"},
		"no key": {},
	} {
		if code, _, _ := runVerb(list, append([]string{"-layout", "127.0.0.1:1", "-insecure-transport"}, args...)...); code != 2 {
			t.Errorf("%s: exit %d, want the usage error 2", name, code)
		}
	}
}
