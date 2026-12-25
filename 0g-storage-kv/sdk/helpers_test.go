package sdk_test

import (
	"context"
	"crypto/ecdsa"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/crypto"

	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/fakenode"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

var ctx = context.Background()

// testKey is kvtest's key i: the secp256k1 key whose secret is i.
func testKey(i byte) *ecdsa.PrivateKey {
	secret := make([]byte, 32)
	secret[31] = i
	k, err := crypto.ToECDSA(secret)
	if err != nil {
		panic(err)
	}
	return k
}

// testAccount is kvtest's account i: 01938a8e-0000-7000-8000-0000000000ii.
func testAccount(i byte) sdk.AccountID {
	return sdk.AccountID{0x01, 0x93, 0x8a, 0x8e, 0, 0, 0x70, 0, 0x80, 0, 0, 0, 0, 0, 0, i}
}

var (
	key10  = testKey(10)
	addr10 = crypto.PubkeyToAddress(key10.PublicKey)
	ownerA = testAccount(10)
	ownerW = testAccount(11)
	s      = sdk.Stream{Owner: ownerA, Name: "s", ID: sdk.StreamID(ownerA, "s")}
)

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// dialWith starts n and dials it with o.
func dialWith(t testing.TB, n *fakenode.Node, o sdk.Options) *sdk.Client {
	t.Helper()
	c, err := sdk.Dial(ctx, fakenode.Start(t, n), key10, o)
	must(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// dial starts n and dials it in plaintext, polling outcomes every 10 ms.
func dial(t testing.TB, n *fakenode.Node) *sdk.Client {
	t.Helper()
	return dialWith(t, n, sdk.Options{Insecure: true, OutcomePoll: 10 * time.Millisecond})
}

// uploadedAt is a node whose Write uploads every record at p and whose
// Outcome is outcome.
func uploadedAt(p uint64, outcome func(*kvinstancev1.OutcomeRequest) (*kvinstancev1.OutcomeReply, error)) *fakenode.Node {
	return &fakenode.Node{
		Write: func(*kvinstancev1.WriteHeader, []byte) (*kvinstancev1.WriteReply, error) {
			return &kvinstancev1.WriteReply{Verdict: kvinstancev1.WriteVerdict_WRITE_VERDICT_UPLOADED, Position: p}, nil
		},
		Outcome: outcome,
	}
}

// committedAt answers a committed outcome at applied.
func committedAt(applied uint64) func(*kvinstancev1.OutcomeRequest) (*kvinstancev1.OutcomeReply, error) {
	return func(*kvinstancev1.OutcomeRequest) (*kvinstancev1.OutcomeReply, error) {
		return &kvinstancev1.OutcomeReply{Kind: kvinstancev1.OutcomeKind_OUTCOME_KIND_COMMITTED, Applied: applied}, nil
	}
}
