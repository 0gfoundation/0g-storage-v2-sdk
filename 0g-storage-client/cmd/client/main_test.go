package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"flag"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/internal/relayfake"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/layoutaddr"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// TestAddTransportFlags_ParsesInsecure: -service-address and -insecure-transport
// bind and flow into the transfer.Options that drives both the layout and node
// dials.
func TestAddTransportFlags_ParsesInsecure(t *testing.T) {
	fs := flag.NewFlagSet("upload", flag.ContinueOnError)
	tf := addTransportFlags(fs)
	if err := fs.Parse([]string{"-service-address", "0x000000000000000000000000000000000000dEaD", "-insecure-transport"}); err != nil {
		t.Fatalf("parse: %v", err)
	}
	opts := transportOptions(tf)
	if opts.LayoutServiceAddress != "0x000000000000000000000000000000000000dEaD" {
		t.Errorf("LayoutServiceAddress: got %q", opts.LayoutServiceAddress)
	}
	if !opts.InsecureTransport {
		t.Error("InsecureTransport: got false, want true")
	}
}

// TestAddTransportFlags_SecureDefault: absent flags default to the secure
// transport, and an explicitly empty -service-address makes DialLayout fail
// closed: there is nothing to verify the server against.
func TestAddTransportFlags_SecureDefault(t *testing.T) {
	fs := flag.NewFlagSet("upload", flag.ContinueOnError)
	tf := addTransportFlags(fs)
	if err := fs.Parse(nil); err != nil {
		t.Fatalf("parse: %v", err)
	}
	if transportOptions(tf).InsecureTransport {
		t.Error("default InsecureTransport: got true, want false (secure by default)")
	}
	if err := fs.Parse([]string{"-service-address", ""}); err != nil {
		t.Fatalf("parse: %v", err)
	}
	if _, err := transfer.DialLayout("127.0.0.1:1", transportOptions(tf)); err == nil {
		t.Error("DialLayout secure with no service address: want fail-closed error, got nil")
	}
}

// -rpc-timeout and -min-transfer-rate reach the transfer.Options of upload and
// download; left unset they stay zero, which selects the transfer defaults.
func TestDataPathFlags(t *testing.T) {
	fs := flag.NewFlagSet("download", flag.ContinueOnError)
	df := addDataPathFlags(fs)
	if err := fs.Parse([]string{"-rpc-timeout", "30s", "-min-transfer-rate", "16384"}); err != nil {
		t.Fatalf("parse: %v", err)
	}
	var opts transfer.Options
	df.apply(&opts)
	if opts.RPCTimeout != 30*time.Second || opts.MinTransferRate != 16384 {
		t.Errorf("RPCTimeout=%v MinTransferRate=%d, want 30s and 16384", opts.RPCTimeout, opts.MinTransferRate)
	}

	fs = flag.NewFlagSet("upload", flag.ContinueOnError)
	df = addDataPathFlags(fs)
	if err := fs.Parse(nil); err != nil {
		t.Fatalf("parse: %v", err)
	}
	opts = transfer.Options{}
	df.apply(&opts)
	if opts.RPCTimeout != 0 || opts.MinTransferRate != 0 {
		t.Errorf("unset flags gave RPCTimeout=%v MinTransferRate=%d, want zero (the defaults)", opts.RPCTimeout, opts.MinTransferRate)
	}
}

func TestDefaultManifestPath(t *testing.T) {
	cases := []struct {
		file string
		want string
	}{
		{"foo.bin", "foo.bin.manifest.json"},
		{"/tmp/data/blob", "/tmp/data/blob.manifest.json"},
		{"", ".manifest.json"},
	}
	for _, c := range cases {
		if got := defaultManifestPath(c.file); got != c.want {
			t.Errorf("defaultManifestPath(%q) = %q, want %q", c.file, got, c.want)
		}
	}
}

func TestIsDedupManifest(t *testing.T) {
	cases := []struct {
		name string
		m    transfer.Manifest
		want bool
	}{
		{"marked dedup", transfer.Manifest{Dedup: true}, true},
		{"a dedup's full manifest", transfer.Manifest{ChunkSize: 64, FileSize: 320, DataHash: strings.Repeat("ab", 32), Dedup: true}, true},
		{"a complete manifest is no dedup", transfer.Manifest{ChunkSize: 64, FileSize: 320, DataHash: strings.Repeat("ab", 32)}, false},
		{"empty file, real chunk size", transfer.Manifest{ChunkSize: 64, FileSize: 0}, false},
	}
	for _, c := range cases {
		if got := isDedupManifest(c.m); got != c.want {
			t.Errorf("%s: isDedupManifest(%+v) = %v, want %v", c.name, c.m, got, c.want)
		}
	}
}

func TestDescribeUploadFileOutcome(t *testing.T) {
	// The data hash is what anyone downloads the file by, so an upload
	// prints it.
	hash := strings.Repeat("ab", 32)

	t.Run("dedup", func(t *testing.T) {
		got := describeUploadFileOutcome(42, transfer.Manifest{DataHash: hash, Dedup: true}, nil)
		if !strings.Contains(got, "fileId=42") || !strings.Contains(got, "dedup") || !strings.Contains(got, "dataHash="+hash) {
			t.Errorf("describeUploadFileOutcome = %q, want fileId=42, dedup and the data hash", got)
		}
	})

	t.Run("available", func(t *testing.T) {
		m := transfer.Manifest{ChunkSize: 64, FileSize: 320, DataHash: hash}
		got := describeUploadFileOutcome(7, m, nil)
		if !strings.Contains(got, "fileId=7") || !strings.Contains(got, "available") {
			t.Errorf("describeUploadFileOutcome = %q, want fileId=7 and available", got)
		}
		if !strings.Contains(got, "chunks=5 dataHash=") || strings.Contains(got, "positions") {
			t.Errorf("describeUploadFileOutcome = %q, want the chunk count and no positions", got)
		}
		if !strings.Contains(got, "dataHash="+hash) {
			t.Errorf("describeUploadFileOutcome = %q, want the data hash", got)
		}
	})

	t.Run("not yet available", func(t *testing.T) {
		err := transfer.ErrNotAvailable{
			FileID: 9,
			Failures: []transfer.ProbeFailureInfo{
				{Position: 3, Endpoint: "10.0.0.1:1", State: "EMPTY"},
				{Position: 4, Endpoint: "10.0.0.2:1", Unreachable: true},
			},
		}
		m := transfer.Manifest{ChunkSize: 64, FileSize: 320, DataHash: hash}
		got := describeUploadFileOutcome(9, m, err)
		if !strings.Contains(got, "fileId=9") || !strings.Contains(got, "not yet available") {
			t.Errorf("describeUploadFileOutcome = %q, want fileId=9 and not yet available", got)
		}
		if !strings.Contains(got, "2 failing position") {
			t.Errorf("describeUploadFileOutcome = %q, want the failure count", got)
		}
		if !strings.Contains(got, "dataHash="+hash) {
			t.Errorf("describeUploadFileOutcome = %q, want the data hash", got)
		}
	})
}

func TestSummarizeFailures(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		if got := summarizeFailures(nil); got != "" {
			t.Errorf("summarizeFailures(nil) = %q, want empty", got)
		}
	})

	t.Run("state, unreachable and epoch-behind", func(t *testing.T) {
		fails := []transfer.ProbeFailureInfo{
			{Position: 1, Endpoint: "10.0.0.1:1", State: "EMPTY"},
			{Position: 2, Endpoint: "10.0.0.2:1", Unreachable: true},
			{Position: 2, Endpoint: "10.0.0.3:1", EpochBehind: true},
		}
		got := summarizeFailures(fails)
		if !strings.Contains(got, "pos=1@10.0.0.1:1:EMPTY") {
			t.Errorf("summarizeFailures = %q, want the EMPTY entry", got)
		}
		if !strings.Contains(got, "pos=2@10.0.0.2:1:unreachable") {
			t.Errorf("summarizeFailures = %q, want the unreachable entry", got)
		}
		if !strings.Contains(got, "pos=2@10.0.0.3:1:epoch-behind") {
			t.Errorf("summarizeFailures = %q, want the epoch-behind entry", got)
		}
	})

	// A replica holding other bytes reports DATA; the summary must not read as
	// a healthy one.
	t.Run("hash mismatch", func(t *testing.T) {
		fails := []transfer.ProbeFailureInfo{{Position: 3, Endpoint: "10.0.0.4:1", State: "DATA", HashMismatch: true}}
		if got := summarizeFailures(fails); !strings.Contains(got, "pos=3@10.0.0.4:1:hash-mismatch") {
			t.Errorf("summarizeFailures = %q, want the hash-mismatch entry", got)
		}
	})

	t.Run("elides beyond 3", func(t *testing.T) {
		fails := make([]transfer.ProbeFailureInfo, 5)
		for i := range fails {
			fails[i] = transfer.ProbeFailureInfo{Position: uint64(i), Endpoint: "10.0.0.1:1", State: "HOLE"}
		}
		got := summarizeFailures(fails)
		if strings.Count(got, "pos=") != 3 {
			t.Errorf("summarizeFailures = %q, want exactly 3 shown entries", got)
		}
		if !strings.Contains(got, "...and 2 more") {
			t.Errorf("summarizeFailures = %q, want an elision for the remaining 2", got)
		}
	})
}

// A lookup by hash describes the content once and names every file holding an
// available copy of it.
func TestDescribeFileCopies(t *testing.T) {
	hash := bytes.Repeat([]byte{0xab}, 32)
	resp := &layoutv1.GetFileByHashResponse{
		FileSize:    320,
		ChunkHashes: make([]byte, 3*32),
		Copies:      []*layoutv1.FileCopy{{FileId: 4}, {FileId: 9}},
	}
	got := describeFileCopies(hash, nil, resp)
	for _, want := range []string{"hash=" + hex.EncodeToString(hash), "size=320", "chunks=3", "AVAILABLE", "fileIds=4,9"} {
		if !strings.Contains(got, want) {
			t.Errorf("describeFileCopies = %q, want it to contain %q", got, want)
		}
	}
}

// file-status takes a file by exactly one of its id and its data hash.
func TestFileStatusTakesExactlyOneOfFileAndHash(t *testing.T) {
	hash := strings.Repeat("ab", 32)
	for name, args := range map[string][]string{
		"neither": {"-layout", "127.0.0.1:1"},
		"both":    {"-layout", "127.0.0.1:1", "-file", "7", "-hash", hash},
	} {
		var stderr strings.Builder
		if code := runFileStatus(args, io.Discard, &stderr); code != 2 {
			t.Errorf("%s: exit %d, want the usage error 2", name, code)
		}
		if !strings.Contains(stderr.String(), "-hash") {
			t.Errorf("%s: stderr = %q, want it to name -hash", name, stderr.String())
		}
	}
}

// file-status asks as the account (private-reads-design.md §12.4): without a
// key it is the usage error 2, naming -user-key, before any dial.
func TestFileStatusNeedsTheUserKey(t *testing.T) {
	t.Setenv("CLIENT_USER_KEY", "")
	var stdout, stderr strings.Builder
	if code := runFileStatus([]string{"-file", "12", "-layout", "127.0.0.1:1"}, &stdout, &stderr); code != 2 {
		t.Fatalf("file-status without a key = exit %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "a user key is required") || !strings.Contains(stderr.String(), "-user-key") {
		t.Fatalf("stderr = %q, want the key's usage error", stderr.String())
	}
}

// statusLayout answers every lookup with err, and counts the lookups.
type statusLayout struct {
	layoutv1.UnimplementedLayoutServiceServer
	err     error
	lookups atomic.Int32
}

func (l *statusLayout) GetFile(context.Context, *layoutv1.GetFileRequest) (*layoutv1.GetFileResponse, error) {
	l.lookups.Add(1)
	return nil, l.err
}

func (l *statusLayout) GetFileByHash(context.Context, *layoutv1.GetFileByHashRequest) (*layoutv1.GetFileByHashResponse, error) {
	l.lookups.Add(1)
	return nil, l.err
}

// A lookup answers only the key's own account's files, so its NotFound says
// so, naming -user-key, and exits 1, by id and by hash alike.
func TestFileStatusNotFoundNamesTheKey(t *testing.T) {
	key, _ := testKeyHex(t)
	path := keyFile(t, key, 0o600)
	l := &statusLayout{err: status.Error(codes.NotFound, "not found")}
	addr := serveFakeLayout(t, l)
	for what, arg := range map[string][]string{"id": {"-file", "12"}, "hash": {"-hash", strings.Repeat("ab", 32)}} {
		var stdout, stderr strings.Builder
		code := runFileStatus(append([]string{"-layout", addr, "-insecure-transport", "-user-key", path}, arg...), &stdout, &stderr)
		want := "client: file-status: your account holds no file with this " + what +
			" (a lookup answers only your account's files: check -user-key)\n"
		if code != 1 || stdout.String() != "" || stderr.String() != want {
			t.Errorf("by %s: exit %d, stdout %q, stderr %q; want 1 and %q", what, code, stdout.String(), stderr.String(), want)
		}
	}
	if n := l.lookups.Load(); n != 2 {
		t.Fatalf("the layout saw %d lookups, want 2", n)
	}
}

// A malformed hash is a usage error, not a lookup that cannot match.
func TestFileStatusRejectsMalformedHash(t *testing.T) {
	for _, bad := range []string{"zz", strings.Repeat("ab", 31), "0x" + strings.Repeat("ab", 33)} {
		var stderr strings.Builder
		if code := runFileStatus([]string{"-layout", "127.0.0.1:1", "-hash", bad}, io.Discard, &stderr); code != 2 {
			t.Errorf("-hash %q: exit %d, want the usage error 2", bad, code)
		}
	}
}

func TestDescribeFileStatus(t *testing.T) {
	resp := &layoutv1.GetFileResponse{
		User:        "0xabc",
		FileSize:    320,
		DataHash:    []byte{0xde, 0xad, 0xbe, 0xef},
		Status:      layoutv1.FileStatus_FILE_STATUS_AVAILABLE,
		SubmittedAt: 1_700_000_000,
		AvailableAt: 1_700_000_042,
	}
	got := describeFileStatus(7, resp)
	if strings.Contains(got, "positions") {
		t.Errorf("describeFileStatus = %q, want no positions: they read nothing without a ticket", got)
	}
	for _, want := range []string{"fileId=7 user=0xabc size=320 status=FILE_STATUS_AVAILABLE hash=deadbeef",
		"submittedAt=2023-11-14T22:13:20Z", "availableAt=2023-11-14T22:14:02Z"} {
		if !strings.Contains(got, want) {
			t.Errorf("describeFileStatus = %q, want it to contain %q", got, want)
		}
	}
	if !strings.Contains(got, "AVAILABLE") {
		t.Errorf("describeFileStatus = %q, want the status name", got)
	}
}

// A pending file has begun its upload and not finished it: the time it began,
// and a dash for the time it became available.
func TestDescribeFileStatusOfAPendingFile(t *testing.T) {
	got := describeFileStatus(8, &layoutv1.GetFileResponse{
		User: "0xabc", FileSize: 320, Status: layoutv1.FileStatus_FILE_STATUS_PENDING, SubmittedAt: 1_700_000_000,
	})
	for _, want := range []string{"status=FILE_STATUS_PENDING", "submittedAt=2023-11-14T22:13:20Z", "availableAt=-"} {
		if !strings.Contains(got, want) {
			t.Errorf("describeFileStatus = %q, want it to contain %q", got, want)
		}
	}
}

// ── -user-key resolution ────────────────────────────────────────────────────

func testKeyHex(t *testing.T) (hexKey, addr string) {
	t.Helper()
	k, err := crypto.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	return hex.EncodeToString(crypto.FromECDSA(k)), crypto.PubkeyToAddress(k.PublicKey).Hex()
}

// keyFile writes hexKey to a file with the given mode and returns its path.
func keyFile(t *testing.T, hexKey string, perm os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "user.key")
	if err := os.WriteFile(path, []byte(hexKey+"\n"), perm); err != nil {
		t.Fatalf("write key file: %v", err)
	}
	// WriteFile is subject to umask, so set the mode explicitly — a test that
	// means to check the 0644 rejection must actually produce 0644.
	if err := os.Chmod(path, perm); err != nil {
		t.Fatalf("chmod key file: %v", err)
	}
	return path
}

// The key names the billed address: it is derived from the key, prefixed or
// not, and a trailing newline in the file is not part of the key.
func TestResolveUserKeyDerivesTheAddress(t *testing.T) {
	key, addr := testKeyHex(t)
	for _, form := range []string{key, "0x" + key} {
		got, user, err := resolveUserKey(keyFile(t, form, 0o600))
		if err != nil {
			t.Fatalf("resolveUserKey(%q form): %v", form[:4], err)
		}
		if got != form || user != addr {
			t.Errorf("resolveUserKey = (%q…, %s), want the key unchanged and its address %s", got[:4], user, addr)
		}
	}
}

// Every request is billed to the account the key is registered in, so
// without a key there is nothing to bill: refused locally, naming both ways
// to give one and how to get one, never the key's address as the account.
func TestResolveUserKeyRequired(t *testing.T) {
	t.Setenv("CLIENT_USER_KEY", "")
	_, _, err := resolveUserKey("")
	if err == nil || !strings.Contains(err.Error(), "-user-key") || !strings.Contains(err.Error(), "CLIENT_USER_KEY") ||
		!strings.Contains(err.Error(), "register one with client register") || strings.Contains(err.Error(), "address") {
		t.Fatalf("resolveUserKey with no key = %v, want an error naming -user-key, CLIENT_USER_KEY and client register, and no address", err)
	}
}

// A malformed key is rejected without echoing it.
func TestResolveUserKeyMalformedLeaksNothing(t *testing.T) {
	const secret = "not-a-key-but-it-is-secret-shaped"
	_, _, err := resolveUserKey(keyFile(t, secret, 0o600))
	if err == nil {
		t.Fatal("resolveUserKey with a malformed key succeeded")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("error leaked the key: %q", err)
	}
}

// The env var is the fallback, and the flag wins over it.
func TestResolveUserKeyEnvFallbackAndFlagPrecedence(t *testing.T) {
	envKey, envAddr := testKeyHex(t)
	flagKey, flagAddr := testKeyHex(t)

	t.Setenv("CLIENT_USER_KEY", envKey)
	got, user, err := resolveUserKey("")
	if err != nil || got != envKey || user != envAddr {
		t.Fatalf("resolveUserKey with only the env set = (%s, %v), want the env key's address %s", user, err, envAddr)
	}
	// With both set the FILE is used, and the address is its key's.
	if got, user, err = resolveUserKey(keyFile(t, flagKey, 0o600)); err != nil || got != flagKey || user != flagAddr {
		t.Fatalf("resolveUserKey with both set = (%s, %v), want the file key's address %s", user, err, flagAddr)
	}
}

// A key file any other local user can read is refused outright rather than
// warned about. By the time the request succeeds the key has already been
// readable, so a warning would be advice about a leak that already happened.
func TestResolveUserKeyRefusesLooseFileMode(t *testing.T) {
	key, _ := testKeyHex(t)
	for _, perm := range []os.FileMode{0o644, 0o640, 0o604, 0o666} {
		_, _, err := resolveUserKey(keyFile(t, key, perm))
		if err == nil {
			t.Fatalf("mode %#o was accepted, want a refusal", perm)
		}
		if !strings.Contains(err.Error(), "600") {
			t.Errorf("mode %#o error %q should name the required mode", perm, err)
		}
		if strings.Contains(err.Error(), key) {
			t.Fatalf("mode %#o error leaked the key: %q", perm, err)
		}
	}
}

// A missing file is a plain error naming the path, not a silent fall-through to
// the environment: a typo'd -user-key must not quietly bill the env's address.
func TestResolveUserKeyMissingFileDoesNotFallBackToEnv(t *testing.T) {
	envKey, _ := testKeyHex(t)
	t.Setenv("CLIENT_USER_KEY", envKey)

	missing := filepath.Join(t.TempDir(), "absent.key")
	if _, _, err := resolveUserKey(missing); err == nil {
		t.Fatal("a missing -user-key file fell back to CLIENT_USER_KEY")
	}
}

// TestUploadRequiresAUserKey: every upload is billed to the address its key
// controls, so the verb refuses to run without one — a usage error, before it
// opens the file or dials anything.
func TestUploadRequiresAUserKey(t *testing.T) {
	t.Setenv("CLIENT_USER_KEY", "")
	var stdout, stderr strings.Builder
	code := runUpload([]string{"-layout", "127.0.0.1:1", "-insecure-transport", "-file", "x"}, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("upload without a key exited %d; want the usage error 2", code)
	}
	if !strings.Contains(stderr.String(), "-user-key") {
		t.Fatalf("stderr = %q, want it to name -user-key", stderr.String())
	}
}

// download reads either a file by its data hash or an object by its id,
// never both and never neither; a hash that is not 32 bytes of hex is
// refused before anything is asked of the relayer.
func TestDownloadNeedsExactlyOneSource(t *testing.T) {
	f := relayfake.New(t)
	k, _ := testKeyHex(t)
	key := keyFile(t, k, 0o600)
	hash := strings.Repeat("ab", 32)
	for name, args := range map[string][]string{
		"both":         {"-hash", hash, "-object", hash},
		"neither":      {},
		"short hash":   {"-hash", "abcd"},
		"non-hex hash": {"-hash", strings.Repeat("zz", 32)},
	} {
		var stderr strings.Builder
		code := runDownload(append(append(relayerArgs(f), "-user-key", key, "-out", filepath.Join(t.TempDir(), "out")), args...), &stderr)
		if code != 2 {
			t.Errorf("%s: exit code %d, want 2", name, code)
		}
		if !strings.Contains(stderr.String(), "client download") {
			t.Errorf("%s: stderr = %q, want a download usage error", name, stderr.String())
		}
	}
	if got := f.Calls(); len(got) != 0 {
		t.Fatalf("calls %v; want nothing asked of the relayer", got)
	}
}

// Every flag of a download that read storage nodes directly or by a
// manifest, or chose the hot path, is gone: each is a usage error, exit 2,
// naming it.
func TestDownloadRemovedFlagsAreUsageErrors(t *testing.T) {
	if flag := os.Getenv("ZG_DOWNLOAD_FLAG"); flag != "" {
		// The child: the flag is no flag of download's, which exits 2 naming it.
		args := []string{flag}
		if v := os.Getenv("ZG_DOWNLOAD_VALUE"); v != "" {
			args = append(args, v)
		}
		os.Exit(runDownload(append(args, "-hash", strings.Repeat("ab", 32), "-out", filepath.Join(t.TempDir(), "out")), os.Stderr))
	}
	for _, c := range []struct{ flag, value string }{
		{"-hot", ""}, {"-manifest", "m.json"}, {"-layout", "127.0.0.1:1"}, {"-service-address", "0x00"}, {"-insecure-transport", ""},
		{"-rpc-timeout", "1s"}, {"-min-transfer-rate", "1"}, {"-unreachable-cooldown", "1s"},
	} {
		child := exec.Command(os.Args[0], "-test.run=^TestDownloadRemovedFlagsAreUsageErrors$")
		child.Env = append(os.Environ(), "ZG_DOWNLOAD_FLAG="+c.flag, "ZG_DOWNLOAD_VALUE="+c.value)
		out, err := child.CombinedOutput()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(string(out), "flag provided but not defined: "+c.flag) {
			t.Errorf("download %s: %v, output %q; want exit 2, %s an unknown flag", c.flag, err, out, c.flag)
		}
	}
}

func TestHashRequiresAFile(t *testing.T) {
	var stderr strings.Builder
	if code := runHash([]string{"-insecure-transport"}, &stderr); code != 2 || !strings.Contains(stderr.String(), "usage: client hash") {
		t.Errorf("exit %d, stderr %q; want 2 and the usage line", code, stderr.String())
	}
}

// Without -layout the client dials the testnet's layout service by its name,
// on port 443, and the flag still overrides it.
func TestLayoutDefaultsToTestnet(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	tf := addTransportFlags(fs)
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	if got, err := layoutaddr.Parse(*tf.layout); *tf.layout != testnetLayout || err != nil || got != "galileo-storage-v2-layout.0g.ai:443" {
		t.Fatalf("default -layout %q dials %q, %v; want the testnet's on 443", *tf.layout, got, err)
	}
	if err := fs.Parse([]string{"-layout", "layout.example:9100"}); err != nil {
		t.Fatal(err)
	}
	if *tf.layout != "layout.example:9100" {
		t.Fatalf("-layout layout.example:9100 gave %q", *tf.layout)
	}
}

// Without -service-address the client verifies the layout against the
// testnet's layout service, and the flag still overrides it.
func TestServiceAddressDefaultsToTestnet(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	tf := addTransportFlags(fs)
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	got := transportOptions(tf).LayoutServiceAddress
	if got != testnetServiceAddress || !common.IsHexAddress(got) || common.HexToAddress(got).Hex() != got {
		t.Fatalf("default service address = %q, want the testnet's, EIP-55", got)
	}
	other := "0x0000000000000000000000000000000000000001"
	if err := fs.Parse([]string{"-service-address", other}); err != nil {
		t.Fatal(err)
	}
	if got := transportOptions(tf).LayoutServiceAddress; got != other {
		t.Fatalf("-service-address %s gave %q", other, got)
	}
}

// address prints the address a user key controls: the one uploads bill.
func TestAddressPrintsTheKeysAddress(t *testing.T) {
	key, addr := testKeyHex(t)
	var stdout, stderr strings.Builder
	if code := runAddress([]string{"-user-key", keyFile(t, key, 0o600)}, &stdout, &stderr); code != 0 {
		t.Fatalf("address exited %d: %s", code, stderr.String())
	}
	if got := strings.TrimSpace(stdout.String()); got != addr {
		t.Fatalf("address printed %q, want %s", got, addr)
	}
	if strings.Contains(stdout.String()+stderr.String(), key) {
		t.Fatal("address echoed the key")
	}
}

func TestAddressRequiresAKey(t *testing.T) {
	t.Setenv("CLIENT_USER_KEY", "")
	var stdout, stderr strings.Builder
	if code := runAddress(nil, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "-user-key") {
		t.Fatalf("address with no key: exit %d, stderr %q; want 2 naming -user-key", code, stderr.String())
	}
}

// ── labels (LB-31) ──────────────────────────────────────────────────────────

// LB-31: upload -owner -label reaches the relayer as the begin's owner and
// label, signed; a label longer than layout.MaxLabelSize, or one with
// -object or -public (an object's pieces and a publish address unlabelled
// files alone), is the usage error 2, before any request.
func TestUploadFlagsOwnerLabel(t *testing.T) {
	f := relayfake.New(t)
	file, _, key, user := relayedFile(t, "a labelled file")
	code, stdout, stderr := runVerb(upload, append(relayerArgs(f), "-file", file, "-user-key", key, "-owner", testOwner, "-label", "zg-kv")...)
	if code != 0 || !strings.Contains(stdout, "fileId=1 available") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if u := f.Upload(1); u.User.Hex() != user || u.Owner != testOwner || string(u.Label) != "zg-kv" {
		t.Fatalf("upload = %s's for %q labelled %q; want %s's for %s labelled zg-kv", u.User.Hex(), u.Owner, u.Label, user, testOwner)
	}
	calls := len(f.Calls())
	for name, extra := range map[string][]string{
		"33-byte label": {"-label", strings.Repeat("x", 33)},
		"-object":       {"-label", "zg-kv", "-object"},
		"-public":       {"-owner", testOwner, "-public"},
	} {
		code, _, stderr := runVerb(upload, append(append(relayerArgs(f), "-file", file, "-user-key", key), extra...)...)
		if code != 2 {
			t.Errorf("%s: exit %d, stderr %q; want the usage error 2", name, code, stderr)
		}
	}
	if n := len(f.Calls()); n != calls {
		t.Fatalf("the relayer saw %d more calls, want none", n-calls)
	}
}

// hashLayout answers every lookup by hash with a copy in file 5, recording
// the requests.
type hashLayout struct {
	layoutv1.UnimplementedLayoutServiceServer
	mu   sync.Mutex
	reqs []*layoutv1.GetFileByHashRequest
}

func (l *hashLayout) GetFileByHash(_ context.Context, req *layoutv1.GetFileByHashRequest) (*layoutv1.GetFileByHashResponse, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.reqs = append(l.reqs, req)
	return &layoutv1.GetFileByHashResponse{FileSize: 4, ChunkSize: 4, ChunkHashes: make([]byte, 32), Copies: []*layoutv1.FileCopy{{FileId: 5}}}, nil
}

// LB-31: file-status -hash -label looks the hash up under the label, its
// UTF-8 bytes, and says so; -label with -file, which names one file
// already, is the usage error 2.
func TestFileStatusLabel(t *testing.T) {
	key, _ := testKeyHex(t)
	path := keyFile(t, key, 0o600)
	l := &hashLayout{}
	addr := serveFakeLayout(t, l)
	hash := strings.Repeat("ab", 32)
	var stdout, stderr strings.Builder
	code := runFileStatus([]string{"-layout", addr, "-insecure-transport", "-user-key", path, "-hash", hash, "-label", "zg-kv"}, &stdout, &stderr)
	if code != 0 || !strings.Contains(stdout.String(), `label="zg-kv" fileIds=5`) {
		t.Fatalf("exit %d, stdout %q, stderr %q; want file 5 under label zg-kv", code, stdout.String(), stderr.String())
	}
	if len(l.reqs) != 1 || string(l.reqs[0].GetLabel()) != "zg-kv" || hex.EncodeToString(l.reqs[0].GetDataHash()) != hash {
		t.Fatalf("lookups = %v, want one of the hash labelled zg-kv", l.reqs)
	}
	stderr.Reset()
	if code := runFileStatus([]string{"-layout", addr, "-insecure-transport", "-user-key", path, "-file", "5", "-label", "zg-kv"}, io.Discard, &stderr); code != 2 {
		t.Fatalf("-file with -label: exit %d, stderr %q; want the usage error 2", code, stderr.String())
	}
}

// A file's status names its owner, and its label when it has one.
func TestDescribeFileStatusNamesOwnerAndLabel(t *testing.T) {
	resp := &layoutv1.GetFileResponse{User: "0xabc", Owner: testOwner, Status: layoutv1.FileStatus_FILE_STATUS_AVAILABLE}
	if got := describeFileStatus(7, resp); !strings.Contains(got, " owner="+testOwner) || strings.Contains(got, "label=") {
		t.Errorf("unlabelled: describeFileStatus = %q, want the owner and no label", got)
	}
	resp.Label = []byte("zg-kv")
	if got := describeFileStatus(7, resp); !strings.Contains(got, " owner="+testOwner+` label="zg-kv"`) {
		t.Errorf("labelled: describeFileStatus = %q, want the owner and the label", got)
	}
}
