// Package kvexample runs kvtest's example instance — the Rust engine and
// kvserver over the Rust fakes — for the SDK's tests, and drives its fakes
// through the example's control lines (the stage 2 plan's Decision 7).
package kvexample

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unicode"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"

	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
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

// OtherAddress is who the put and other lines act as (kvtest's address(2)):
// another committer, never the operator.
const OtherAddress = "0x0000000000000000000000000000000000000002"

// Instance is a running example: its process and a connection to it.
type Instance struct {
	t     testing.TB
	cmd   *exec.Cmd
	conn  *grpc.ClientConn
	addr  string
	stdin io.WriteCloser
	lines <-chan string // the example's stdout, a line at a time
	mu    sync.Mutex    // one control line at a time
}

// Start starts the binary ZG_KV_INSTANCE_BIN names (a relative path is from
// the module's root) on a loopback port, reads the address it prints and
// dials it; the process is stopped with SIGTERM when t ends. Unset, it
// fails t naming `cargo build -p kvtest --example instance`: there is no
// other instance.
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
	var addr string
	select {
	case l, ok := <-i.lines:
		var found bool
		if addr, found = strings.CutPrefix(l, "listening "); !ok || !found {
			t.Fatalf("kvexample: %s printed %q, not its address", bin, l)
		}
	case <-time.After(startTimeout):
		t.Fatalf("kvexample: %s printed no address within %v", bin, startTimeout)
	}
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("kvexample: dialing %s: %v", addr, err)
	}
	i.conn, i.addr = conn, addr
	t.Cleanup(func() { _ = conn.Close() })
	return i
}

// Conn is the connection to the instance's API.
func (i *Instance) Conn() grpc.ClientConnInterface { return i.conn }

// Addr is the address the instance's API listens on, for a tool that dials
// it itself.
func (i *Instance) Addr() string { return i.addr }

// The control lines (kvtest's control): each acts on the example's fakes
// and fails the test on an err answer. Call them from the test's goroutine.

// Put commits key = value in stream as OtherAddress (made a writer as
// needed) at the fake layout; the instance has not applied it.
func (i *Instance) Put(stream [16]byte, key, value []byte) { i.run(PutLine(stream, key, value)) }

// Revoke takes the operator's writer role on stream.
func (i *Instance) Revoke(stream [16]byte) { i.run(RevokeLine(stream)) }

// RaiseStartMark raises the fake layout's start mark to n, as a restart
// does.
func (i *Instance) RaiseStartMark(n uint64) { i.run(fmt.Sprintf("raise-start-mark %d", n)) }

// OnUpload runs line once, during the next upload: after the pre-check,
// before the first Commit attempt.
func (i *Instance) OnUpload(line string) { i.run("on-upload " + line) }

// HangReply makes the next Commit decide and its reply never come.
func (i *Instance) HangReply() { i.run("hang-reply") }

// FailCommit fails the next Commit attempt with code, undecided, and with a
// layout Refusal of reason unless it is UNSPECIFIED.
func (i *Instance) FailCommit(code codes.Code, reason layoutv1.RefusalReason) {
	i.run(withReason("fail-commit "+codeName(code), reason))
}

// FailStreamCall fails the next stream call with code, acting on nothing,
// and with a layout Refusal of reason unless it is UNSPECIFIED: a layout
// gate refusing it.
func (i *Instance) FailStreamCall(code codes.Code, reason layoutv1.RefusalReason) {
	i.run(withReason("fail-stream-call "+codeName(code), reason))
}

// AsOther makes a stream call on stream as OtherAddress: call is accept
// (AcceptOwnership; address empty), grant-admin (GrantAdmin of address) or
// offer (OfferOwnership to address), refused as the fake refuses it.
func (i *Instance) AsOther(call string, stream [16]byte, address string) {
	line := fmt.Sprintf("other %s %x", call, stream)
	if address != "" {
		line += " " + address
	}
	i.run(line)
}

// withReason is a fail line naming reason as the example spells it
// (not-a-writer), or none for UNSPECIFIED.
func withReason(line string, reason layoutv1.RefusalReason) string {
	if reason == layoutv1.RefusalReason_REFUSAL_REASON_UNSPECIFIED {
		return line
	}
	name := strings.TrimPrefix(reason.String(), "REFUSAL_REASON_")
	return line + " " + strings.ToLower(strings.ReplaceAll(name, "_", "-"))
}

// PutLine spells Put's line, for OnUpload; key and value are not empty (a
// line's fields are hex, and an empty one is no field).
func PutLine(stream [16]byte, key, value []byte) string {
	return fmt.Sprintf("put %x %x %x", stream, key, value)
}

// RevokeLine spells Revoke's line, for OnUpload.
func RevokeLine(stream [16]byte) string { return fmt.Sprintf("revoke %x", stream) }

// codeName is code as the example's lines spell it, in kebab case
// (failed-precondition), Canceled as tonic spells it.
func codeName(code codes.Code) string {
	if code == codes.Canceled {
		return "cancelled"
	}
	var b strings.Builder
	for j, r := range code.String() {
		if unicode.IsUpper(r) && j > 0 {
			b.WriteByte('-')
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

// run sends line and fails the test on an err answer.
func (i *Instance) run(line string) {
	i.t.Helper()
	if err := i.control(line); err != nil {
		i.t.Fatalf("kvexample: %v", err)
	}
}

// control sends one control line and reads its answer: nil for ok, the
// example's why for err.
func (i *Instance) control(line string) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if _, err := io.WriteString(i.stdin, line+"\n"); err != nil {
		return fmt.Errorf("sending %q: %w", line, err)
	}
	select {
	case a, ok := <-i.lines:
		switch {
		case a == "ok":
			return nil
		case strings.HasPrefix(a, "err "):
			return fmt.Errorf("%q: %s", line, strings.TrimPrefix(a, "err "))
		case !ok:
			return fmt.Errorf("%q: the example exited before answering", line)
		default:
			return fmt.Errorf("%q: the example answered %q", line, a)
		}
	case <-time.After(answerTimeout):
		return fmt.Errorf("%q: no answer within %v", line, answerTimeout)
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
