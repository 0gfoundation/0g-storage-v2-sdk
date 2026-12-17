package sdktest

import (
	"context"
	"io"
	"testing"

	"github.com/ethereum/go-ethereum/crypto"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/fakegate"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk/internal/callsign"
)

// §13 test 26: at a guarded instance the suite's raw calls are signed too,
// a unary call over its request and a Commit over its header part, so the
// gate admits each.
func TestTheSuitesRawCallsAreSignedForAGuardedInstance(t *testing.T) {
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	g := &fakegate.Gate{Caller: crypto.PubkeyToAddress(key.PublicKey)}
	conn, err := grpc.NewClient(fakegate.Start(t, g), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	s := Signer{Key: key, Domain: g.Domain, Instance: g.Operator}
	raw := kvinstancev1.NewInstanceClient(s.conn(t, conn))
	ctx := context.Background()
	if _, err := raw.Status(ctx, &kvinstancev1.StatusRequest{}); err != nil {
		t.Fatal(err)
	}
	st, err := raw.Commit(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []*kvinstancev1.CommitPart{header(&kvinstancev1.CommitHeader{Snapshot: 1}), end()} {
		if err := st.Send(p); err != nil && err != io.EOF {
			t.Fatal(err)
		}
	}
	if ev, err := st.Recv(); err != nil || ev.GetReply() == nil {
		t.Fatalf("Commit = %v, %v; want its reply", ev, err)
	}
	for _, c := range g.Seen() {
		if !c.Signed || c.Code != codes.OK {
			t.Fatalf("the gate saw %+v; want every raw call signed and admitted", c)
		}
	}
	if len(g.Seen()) != 2 {
		t.Fatalf("the gate saw %d calls, want 2", len(g.Seen()))
	}
	if salt := g.Seen()[1].Salt; len(salt) != 16 {
		t.Fatalf("the raw Commit's salt %x; want a fresh 16 bytes, as a guarded instance requires", salt)
	}
}

// §13 test 26: RunSigned's cases make their SDK clients with WithKey and
// their stream with signed raw calls.
func TestASignedEnvSignsItsClientAndItsSetUp(t *testing.T) {
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	g := &fakegate.Gate{Caller: crypto.PubkeyToAddress(key.PublicKey)}
	conn, err := grpc.NewClient(fakegate.Start(t, g), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	e := newEnv(t, conn, &Signer{Key: key, Domain: g.Domain, Instance: g.Operator})
	if _, err := e.c.Begin(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, c := range g.Seen() {
		if !c.Signed || c.Code != codes.OK {
			t.Fatalf("the gate saw %+v; want every call signed and admitted", c)
		}
	}
	if got := g.Methods(); len(got) != 3 || got[2] != "Begin" {
		t.Fatalf("the gate saw %v; want CreateStream, GrantWriter, Begin", got)
	}
}

// A guarded instance refuses a Commit whose header's salt is not exactly
// 16 bytes, INVALID_ARGUMENT, and so does the fake gate, which must be no
// more permissive: a header with no salt, and one with 15 bytes, signed
// and sent as they are.
func TestTheFakeGateRefusesAGuardedCommitWithoutA16ByteSalt(t *testing.T) {
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	g := &fakegate.Gate{Caller: crypto.PubkeyToAddress(key.PublicKey)}
	conn, err := grpc.NewClient(fakegate.Start(t, g), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	signer, err := callsign.New(key, g.Domain, g.Operator)
	if err != nil {
		t.Fatal(err)
	}
	for _, salt := range [][]byte{nil, make([]byte, 15)} {
		first := header(&kvinstancev1.CommitHeader{Snapshot: 1, Salt: salt})
		a, err := signer.Sign(context.Background(), kvinstancev1.Instance_Commit_FullMethodName, first)
		if err != nil {
			t.Fatal(err)
		}
		st, err := kvinstancev1.NewInstanceClient(conn).Commit(a.Ctx, a.Opts...)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range []*kvinstancev1.CommitPart{first, end()} {
			if err := st.Send(p); err != nil && err != io.EOF {
				t.Fatal(err)
			}
		}
		if _, err := st.Recv(); status.Code(err) != codes.InvalidArgument {
			t.Fatalf("a Commit with a %d-byte salt = %v; want INVALID_ARGUMENT", len(salt), err)
		}
	}
}
