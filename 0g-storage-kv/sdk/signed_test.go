package sdk_test

import (
	"testing"

	"github.com/ethereum/go-ethereum/common"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvauth"
	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/fakenode"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

// GO-06, its per-call half: every call the client makes carries an auth
// that recovers to its key under the testnet domain.
func TestEveryCallIsSigned(t *testing.T) {
	n := &fakenode.Node{
		Get: func(*kvinstancev1.GetRequest) ([]*kvinstancev1.GetPart, error) {
			return []*kvinstancev1.GetPart{{Applied: 9}}, nil
		},
		Scan: func(*kvinstancev1.ScanRequest) (*kvinstancev1.ScanReply, error) {
			return &kvinstancev1.ScanReply{Applied: 9}, nil
		},
		Outcome: func(*kvinstancev1.OutcomeRequest) (*kvinstancev1.OutcomeReply, error) {
			return &kvinstancev1.OutcomeReply{Kind: kvinstancev1.OutcomeKind_OUTCOME_KIND_PENDING}, nil
		},
		Stream: func(*kvinstancev1.StreamRequest) (*kvinstancev1.StreamReply, error) {
			return &kvinstancev1.StreamReply{}, nil
		},
		Status: func(*kvinstancev1.StatusRequest) (*kvinstancev1.StatusReply, error) {
			return &kvinstancev1.StatusReply{}, nil
		},
		Deletable: page([]uint64{5}, false),
		Forget:    okForget,
	}
	c := dialWith(t, n, sdk.Options{Insecure: true, Uploader: &fakeUploader{}})
	_, err := c.Get(ctx, s, []byte("k"), sdk.ReadOptions{})
	must(t, err)
	get := n.Calls("Get")[0].(*kvinstancev1.GetRequest)
	it := c.Scan(ctx, s, sdk.ScanOptions{Prefix: []byte("p")})
	for it.Next() {
	}
	must(t, it.Err())
	scan := n.Calls("Scan")[0].(*kvinstancev1.ScanRequest)
	_, err = c.Outcome(ctx, s, 7)
	must(t, err)
	outcome := n.Calls("Outcome")[0].(*kvinstancev1.OutcomeRequest)
	_, err = c.Info(ctx, s)
	must(t, err)
	info := n.Calls("Stream")[0].(*kvinstancev1.StreamRequest)
	_, err = c.Status(ctx, ownerA)
	must(t, err)
	status := n.Calls("Status")[0].(*kvinstancev1.StatusRequest)
	_, err = c.Deletable(ctx, ownerA)
	must(t, err)
	deletable := n.Calls("Deletable")[0].(*kvinstancev1.DeletableRequest)
	_, err = c.Cleanup(ctx, ownerA)
	must(t, err)
	forget := n.Calls("Forget")[0].(*kvinstancev1.ForgetRequest)

	for _, row := range []struct {
		method string
		auth   *kvinstancev1.Auth
		read   *kvauth.Read  // a ZgKvRead, or
		owner  *kvauth.Owner // a ZgKvOwner
	}{
		{"Get", get.GetAuth(), &kvauth.Read{Method: "Get", Stream: s.ID, ArgsHash: kvauth.GetArgs([]byte("k"))}, nil},
		{"Scan", scan.GetAuth(), &kvauth.Read{Method: "Scan", Stream: s.ID, ArgsHash: kvauth.ScanArgs(nil, nil, []byte("p"), 1000, false, nil)}, nil},
		{"Outcome", outcome.GetAuth(), &kvauth.Read{Method: "Outcome", Stream: s.ID, ArgsHash: kvauth.OutcomeArgs(ownerA, 7)}, nil},
		{"Stream", info.GetAuth(), &kvauth.Read{Method: "Stream", Stream: s.ID, ArgsHash: kvauth.StreamArgs(ownerA)}, nil},
		{"Status", status.GetAuth(), nil, &kvauth.Owner{Method: "Status", Owner: ownerA, ArgsHash: kvauth.StatusArgs()}},
		{"Deletable", deletable.GetAuth(), nil, &kvauth.Owner{Method: "Deletable", Owner: ownerA, ArgsHash: kvauth.DeletableArgs(0, 1000)}},
		{"Forget", forget.GetAuth(), nil, &kvauth.Owner{Method: "Forget", Owner: ownerA, ArgsHash: kvauth.ForgetArgs([]uint64{5})}},
	} {
		within5s(t, row.auth.GetIssuedAt())
		var got common.Address
		var err error
		if row.read != nil {
			r := *row.read
			r.IssuedAt = row.auth.GetIssuedAt()
			got, err = kvauth.RecoverRead(kvauth.Testnet(), r, row.auth.GetSignature())
		} else {
			o := *row.owner
			o.IssuedAt = row.auth.GetIssuedAt()
			got, err = kvauth.RecoverOwner(kvauth.Testnet(), o, row.auth.GetSignature())
		}
		if err != nil || got != addr10 {
			t.Errorf("%s recovers to %v, %v; want %v", row.method, got, err, addr10)
		}
	}
}
