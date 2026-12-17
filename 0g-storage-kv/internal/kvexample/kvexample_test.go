package kvexample

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
)

// Q-20: Start runs the binary ZG_KV_INSTANCE_BIN names, reads the address
// it prints and dials it: the instance answers Status, naming its
// operator; the process is stopped with SIGTERM, never SIGKILL, so it can
// remove its temporary directory, and reaped when its test ends.
func TestStartServesTheExampleUntilItsTestEnds(t *testing.T) {
	var i *Instance
	t.Run("started", func(t *testing.T) {
		i = Start(t)
		st, err := kvinstancev1.NewInstanceClient(i.Conn()).Status(context.Background(), &kvinstancev1.StatusRequest{})
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		if st.GetHalted() || st.GetOperator() == "" {
			t.Fatalf("Status = %v, want a running instance naming its operator", st)
		}
	})
	if i == nil || i.cmd.ProcessState == nil {
		t.Fatal("the example outlived its test")
	}
	ws := i.cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ws.Exited() && !(ws.Signaled() && ws.Signal() == syscall.SIGTERM) {
		t.Fatalf("the example ended %v; want an exit, or SIGTERM's default action", i.cmd.ProcessState)
	}
}

// Addr is the address Conn dials: a connection of a tool's own to it
// reaches the same instance.
func TestAddrIsTheInstancesAddress(t *testing.T) {
	i := Start(t)
	conn, err := grpc.NewClient(i.Addr(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("dialing %s: %v", i.Addr(), err)
	}
	defer conn.Close()
	st, err := kvinstancev1.NewInstanceClient(conn).Status(context.Background(), &kvinstancev1.StatusRequest{})
	if err != nil || st.GetOperator() == "" {
		t.Fatalf("Status through %s = %v, %v; want the instance naming its operator", i.Addr(), st, err)
	}
}

// Q-20: a relative ZG_KV_INSTANCE_BIN is from the module's root, whichever
// package's directory a test runs in.
func TestARelativeBinaryIsFromTheModuleRoot(t *testing.T) {
	bin := os.Getenv("ZG_KV_INSTANCE_BIN")
	root := moduleRoot(t)
	if !filepath.IsAbs(bin) {
		bin = filepath.Join(root, bin)
	}
	rel, err := filepath.Rel(root, bin)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZG_KV_INSTANCE_BIN", rel)
	Start(t)
}

// Q-20: with ZG_KV_INSTANCE_BIN unset, Start fails its test naming the
// command that builds the example, never skips: there is no other
// instance. The test re-runs itself in a subprocess without the variable.
func TestStartWithoutTheBinaryFailsNamingItsBuild(t *testing.T) {
	if os.Getenv("KVEXAMPLE_UNSET_CHILD") == "1" {
		Start(t)
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestStartWithoutTheBinaryFailsNamingItsBuild$", "-test.v")
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "ZG_KV_INSTANCE_BIN=") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "KVEXAMPLE_UNSET_CHILD=1")
	out, err := cmd.CombinedOutput()
	if err == nil || strings.Contains(string(out), "--- SKIP") {
		t.Fatalf("Start passed or skipped without ZG_KV_INSTANCE_BIN:\n%s", out)
	}
	if !strings.Contains(string(out), "cargo build -p kvtest --example instance") {
		t.Fatalf("the failure does not name the example's build:\n%s", out)
	}
}
