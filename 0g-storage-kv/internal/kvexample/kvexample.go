// Package kvexample runs kvtest's example instance (a KV node over the Rust
// fakes of the layout, storage, accountd and relayer) for the SDK's tests,
// and drives its fakes through the example's control lines.
package kvexample

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvauth"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvkeys"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

// build is the command that builds the example, in 0g-storage-node.
const build = "cargo build -p kvtest --example instance"

// startTimeout bounds the example's start: its store opened and its
// address printed.
const startTimeout = 30 * time.Second

// answerTimeout bounds the example's answer to a control line.
const answerTimeout = 10 * time.Second

// stopTimeout bounds the example's exit after SIGTERM, before it is killed.
const stopTimeout = 10 * time.Second

// Key is test key i, as kvtest's: the secp256k1 key whose secret is i, 1
// or more.
func Key(i byte) *ecdsa.PrivateKey {
	var secret [32]byte
	secret[31] = i
	k, err := crypto.ToECDSA(secret[:])
	if err != nil {
		panic(fmt.Sprintf("kvexample: key %d: %v", i, err))
	}
	return k
}

// Address is Key(i)'s address, in lowercase hex as the layout names keys.
func Address(i byte) string {
	return strings.ToLower(crypto.PubkeyToAddress(Key(i).PublicKey).Hex())
}

// Account is kvtest's account(i): the account Register(i) maps Key(i) to.
func Account(i byte) sdk.AccountID {
	return sdk.AccountID{0x01, 0x93, 0x8a, 0x8e, 0, 0, 0x70, 0, 0x80, 0, 0, 0, 0, 0, 0, i}
}

// Instance is a running example: its process and what it printed at start.
type Instance struct {
	t      testing.TB
	cmd    *exec.Cmd
	addr   string
	domain kvauth.Domain
	stdin  io.WriteCloser
	lines  <-chan string // the example's stdout, a line at a time
	mu     sync.Mutex    // one control line at a time
}

// Start starts the binary ZG_KV_INSTANCE_BIN names (a relative path is from
// the module's root) on a loopback port and reads the three lines it
// prints: its address, its admin address and its domain; the process is
// stopped with SIGTERM when t ends. Unset, it fails t naming
// `cargo build -p kvtest --example instance`: there is no other instance.
func Start(t testing.TB) *Instance {
	t.Helper()
	bin := os.Getenv("ZG_KV_INSTANCE_BIN")
	if bin == "" {
		t.Fatalf("kvexample: ZG_KV_INSTANCE_BIN is unset: build the example with `%s` in 0g-storage-node and name it (target/debug/examples/instance); no other instance stands in for it", build)
	}
	if !filepath.IsAbs(bin) {
		bin = filepath.Join(moduleRoot(t), bin)
	}
	cmd := exec.Command(bin, "--listen", "127.0.0.1:0")
	cmd.Stderr = os.Stderr // shown by go test for a failing package
	i := &Instance{t: t, cmd: cmd}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("kvexample: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("kvexample: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("kvexample: starting %s: %v", bin, err)
	}
	i.stdin, i.lines = stdin, lines(stdout)
	t.Cleanup(i.stop)
	deadline := time.After(startTimeout)
	i.addr = i.startLine(bin, "listening ", deadline)
	i.startLine(bin, "admin ", deadline)
	i.domain = parseDomain(t, i.startLine(bin, "domain ", deadline))
	return i
}

// startLine is the rest of the next start line, which begins with prefix.
func (i *Instance) startLine(bin, prefix string, deadline <-chan time.Time) string {
	i.t.Helper()
	select {
	case l, ok := <-i.lines:
		rest, found := strings.CutPrefix(l, prefix)
		if !ok || !found {
			i.t.Fatalf("kvexample: %s printed %q, not its %s line", bin, l, strings.TrimSpace(prefix))
		}
		return rest
	case <-deadline:
		i.t.Fatalf("kvexample: %s printed no %s line within %v", bin, strings.TrimSpace(prefix), startTimeout)
	}
	return ""
}

// parseDomain reads the domain line's `<chain_id> <0x contract>`.
func parseDomain(t testing.TB, s string) kvauth.Domain {
	t.Helper()
	id, contract, _ := strings.Cut(s, " ")
	chainID, err := strconv.ParseUint(id, 10, 64)
	if err != nil || !strings.HasPrefix(contract, "0x") || !common.IsHexAddress(contract) {
		t.Fatalf("kvexample: the example printed domain %q", s)
	}
	return kvauth.Domain{ChainID: chainID, VerifyingContract: common.HexToAddress(contract)}
}

// Addr is the address the instance's API listens on, in plaintext.
func (i *Instance) Addr() string { return i.addr }

// Domain is the domain the instance's node checks signatures under, both
// the KV and the relayer domain.
func (i *Instance) Domain() kvauth.Domain { return i.domain }

// The control lines (kvtest's Control): each acts on the example's fakes
// or its node and fails the test on an err answer. Call them from the
// test's goroutine.

// Register maps Key(k) to Account(k) at the fake accountd.
func (i *Instance) Register(k byte) { i.run(fmt.Sprintf("account %s %s", Address(k), Account(k))) }

// Follow makes the node's account owner's log reader of the label zg-kv,
// as an owner admits a node, then makes the node follow every stream of
// owner.
func (i *Instance) Follow(owner sdk.AccountID) {
	i.run("grant-log-reader " + owner.String())
	i.run("follow " + owner.String())
}

// GrantUpload gives grantee owner's S1 grant on the label zg-kv, uncapped.
func (i *Instance) GrantUpload(owner, grantee sdk.AccountID) {
	i.run(fmt.Sprintf("grant %s %s", owner, grantee))
}

// SettleAge is the fake layout's settle minimum age: a settle of a
// younger upload decides nothing.
func (i *Instance) SettleAge(d time.Duration) { i.run(fmt.Sprintf("settle-age %d", d.Milliseconds())) }

// Files are the file ids (positions + 1) of owner's available zg-kv files,
// ascending.
func (i *Instance) Files(owner sdk.AccountID) []uint64 {
	i.t.Helper()
	v := i.run("files " + owner.String())
	if v == "" {
		return nil
	}
	var ids []uint64
	for _, p := range strings.Split(v, ",") {
		n, err := strconv.ParseUint(p, 10, 64)
		if err != nil {
			i.t.Fatalf("kvexample: files answered %q", v)
		}
		ids = append(ids, n+1)
	}
	return ids
}

// UploadMode is how an Uploader's uploads end.
type UploadMode int

const (
	// Available: every upload is written and available.
	Available UploadMode = iota
	// ReleaseFirst: the first upload is submitted with no chunk written,
	// so the layout's settle releases it, decided by storage's state and
	// never by the test's timing; later ones are available.
	ReleaseFirst
)

// Uploader is a storage client uploading as Account(k): an upload is a
// zg-kv file of the owner it names, at file id position + 1, and
// DeleteLabelled deletes Account(k)'s file of that data hash and id, a
// file not found counting as deleted. Unlike the control lines, it answers
// errors, so the SDK may call it from any goroutine.
func (i *Instance) Uploader(k byte, mode UploadMode) sdk.Uploader {
	return &uploader{i: i, account: Account(k), mode: mode}
}

type uploader struct {
	i       *Instance
	account sdk.AccountID
	mode    UploadMode
	used    atomic.Bool // an upload was sent
}

func (u *uploader) UploadLabelled(_ context.Context, owner string, label []byte, r io.ReaderAt, size int64) (uint64, error) {
	if string(label) != kvkeys.Label {
		return 0, fmt.Errorf("kvexample: label %q: the example uploads only %q", label, kvkeys.Label)
	}
	o, err := sdk.ParseAccountID(owner)
	if err != nil {
		return 0, fmt.Errorf("kvexample: owner: %w", err)
	}
	data, err := io.ReadAll(io.NewSectionReader(r, 0, size))
	if err != nil {
		return 0, fmt.Errorf("kvexample: reading the upload: %w", err)
	}
	verb := "upload"
	if !u.used.Swap(true) && u.mode == ReleaseFirst {
		verb = "submit"
	}
	v, err := u.i.control(fmt.Sprintf("%s %s %s %x", verb, o, u.account, data))
	if err != nil {
		return 0, fmt.Errorf("kvexample: %w", err)
	}
	p, err := strconv.ParseUint(v, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("kvexample: %s answered %q", verb, v)
	}
	return p + 1, nil
}

func (u *uploader) DeleteLabelled(_ context.Context, label, dataHash []byte, expectedFileID uint64) error {
	if string(label) != kvkeys.Label {
		return fmt.Errorf("kvexample: label %q: the example deletes only %q", label, kvkeys.Label)
	}
	v, err := u.i.control(fmt.Sprintf("delete-file %s %x %d", u.account, dataHash, expectedFileID))
	if err != nil {
		return fmt.Errorf("kvexample: %w", err)
	}
	if v != "deleted" && v != "not-found" {
		return fmt.Errorf("kvexample: delete-file answered %q", v)
	}
	return nil
}

// run sends line and fails the test on an err answer; it returns the
// answer's value.
func (i *Instance) run(line string) string {
	i.t.Helper()
	v, err := i.control(line)
	if err != nil {
		i.t.Fatalf("kvexample: %v", err)
	}
	return v
}

// control sends one control line and reads its answer: the value after ok
// ("" for ok alone), the example's why for err.
func (i *Instance) control(line string) (string, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if _, err := io.WriteString(i.stdin, line+"\n"); err != nil {
		return "", fmt.Errorf("sending %q: %w", line, err)
	}
	select {
	case a, ok := <-i.lines:
		switch {
		case a == "ok":
			return "", nil
		case strings.HasPrefix(a, "ok "):
			return strings.TrimPrefix(a, "ok "), nil
		case strings.HasPrefix(a, "err "):
			return "", fmt.Errorf("%q: %s", line, strings.TrimPrefix(a, "err "))
		case !ok:
			return "", fmt.Errorf("%q: the example exited before answering", line)
		default:
			return "", fmt.Errorf("%q: the example answered %q", line, a)
		}
	case <-time.After(answerTimeout):
		return "", fmt.Errorf("%q: no answer within %v", line, answerTimeout)
	}
}

// stop sends the example SIGTERM, so it can remove its temporary
// directory, and reaps it; one still running after stopTimeout is killed.
func (i *Instance) stop() {
	_ = i.stdin.Close()
	_ = i.cmd.Process.Signal(syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		_ = i.cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(stopTimeout):
		i.t.Logf("kvexample: the example did not exit within %v of SIGTERM; killing it", stopTimeout)
		_ = i.cmd.Process.Kill()
		<-done
	}
}

// lines reads r a line at a time until it ends.
func lines(r io.Reader) <-chan string {
	out := make(chan string, 16)
	go func() {
		defer close(out)
		s := bufio.NewScanner(r)
		for s.Scan() {
			out <- s.Text()
		}
	}()
	return out
}

// moduleRoot is the directory of the go.mod above the test's working
// directory: a relative ZG_KV_INSTANCE_BIN is from there, whichever
// package's test runs.
func moduleRoot(t testing.TB) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("kvexample: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("kvexample: no go.mod above the test's directory")
		}
		dir = parent
	}
}
