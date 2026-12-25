package transfer

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/crypto"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/protobuf/proto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/authtls"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
	storagev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/storagev1"
)

// writers records the user-context binding of every Write the nodes take.
type writers struct {
	mu   sync.Mutex
	seen map[string]int
}

// writerRecorder is a node recording its writers' bindings in w.
type writerRecorder struct {
	*fakeUnit
	w *writers
}

func (u writerRecorder) Write(ctx context.Context, req *storagev1.WriteRequest) (*storagev1.WriteResponse, error) {
	_, addr, _ := authtls.PeerBinding(ctx, authtls.UserCertContext)
	u.w.mu.Lock()
	u.w.seen[addr.Hex()]++
	u.w.mu.Unlock()
	return u.fakeUnit.Write(ctx, req)
}

// recordingCluster is secureCluster recording every writer's binding.
func recordingCluster(t *testing.T, s0, s1 [3]*fakeUnit) (*grpc.ClientConn, *fakeLayout, *writers) {
	t.Helper()
	w := &writers{seen: map[string]int{}}
	srv := &fakeLayout{epoch: 7, chunkSize: 64, units: [][]*fakeUnit{s0[:], s1[:]}, operators: map[string]string{}}
	for i, stripe := range [][3]*fakeUnit{s0, s1} {
		var endpoints []string
		for j, u := range stripe {
			id, operator := nodeIdentity(t, uint64(i*100+j+1))
			lis, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatalf("listen: %v", err)
			}
			gs := grpc.NewServer(grpc.Creds(credentials.NewTLS(authtls.ServerTLS(id))))
			storagev1.RegisterStorageUnitServer(gs, writerRecorder{u, w})
			go func() { _ = gs.Serve(lis) }()
			t.Cleanup(gs.Stop)
			srv.operators[lis.Addr().String()] = operator
			endpoints = append(endpoints, lis.Addr().String())
		}
		srv.stripes = append(srv.stripes, endpoints)
	}
	return serveLayout(t, srv), srv, w
}

// A Client built with a relayer's key uploads for any user: two users'
// uploads run at once through it, each layout call carrying its own user and
// authorization, each re-token and completion its own file's, while every
// node sees the relayer's identity as the writer.
func TestClient_ARelayersClientServesTwoUsers(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv, seen := recordingCluster(t, s0, s1)
	starts := map[string]uint64{}
	auths := map[string]*layoutv1.RelayAuthorization{}
	users := []string{"0x00000000000000000000000000000000000000a1", "0x00000000000000000000000000000000000000b2"}
	for i, user := range users {
		starts[user] = uint64(10 * i) // chunk 1 of each sits at 1 and 11, both on stripe 1
		auths[user] = testAuth(uint64(1_793_354_400 + i))
		s1[0].mu.Lock()
		s1[0].holes[starts[user]+1] = true // fenced: each file's chunk 1 re-tokens
		s1[0].mu.Unlock()
	}
	srv.setOnSubmit(func(req *layoutv1.SubmitUploadRequest) (*layoutv1.SubmitUploadResponse, error) {
		start := starts[req.User]
		return &layoutv1.SubmitUploadResponse{FileId: start + 1, StartPos: start, ChunkSize: 64, WriteCapability: fakeCap(start, 3)}, nil
	})
	srv.setOnComplete(func(*layoutv1.CompleteUploadRequest) (*layoutv1.CompleteUploadResponse, error) {
		return &layoutv1.CompleteUploadResponse{Status: layoutv1.FileStatus_FILE_STATUS_AVAILABLE}, nil
	})
	srv.nextStart.Store(100)
	relayer, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	c := newTestClient(t, conn, testRetry(Options{UserKey: hex.EncodeToString(crypto.FromECDSA(relayer)), CompleteRetryBackoff: time.Millisecond}))

	var wg sync.WaitGroup
	errs := make([]error, len(users))
	for i, user := range users {
		wg.Go(func() { errs[i] = relayedUpload(c, auths[user], user, bytes.Repeat([]byte{byte(i + 1)}, 3*64)) })
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("user %d: %v", i, err)
		}
	}

	byFile := map[uint64]*layoutv1.RelayAuthorization{}
	for _, user := range users {
		byFile[starts[user]+1] = auths[user]
	}
	srv.mu.Lock()
	defer srv.mu.Unlock()
	for _, req := range srv.submitCalls {
		if !proto.Equal(req.GetAuthorization(), auths[req.GetUser()]) {
			t.Errorf("the submit for %s carried %v, want its own authorization", req.GetUser(), req.GetAuthorization())
		}
	}
	for _, req := range srv.tokenReqs {
		if !proto.Equal(req.GetAuthorization(), byFile[req.GetFileId()]) {
			t.Errorf("the re-token of file %d carried another file's authorization", req.GetFileId())
		}
	}
	for _, req := range srv.completeCalls {
		if !proto.Equal(req.GetAuthorization(), byFile[req.GetFileId()]) {
			t.Errorf("the completion of file %d carried another file's authorization", req.GetFileId())
		}
	}
	if len(srv.submitCalls) != 2 || len(srv.tokenReqs) != 2 || len(srv.completeCalls) != 2 {
		t.Errorf("submits %d, re-tokens %d, completions %d; want 2 of each", len(srv.submitCalls), len(srv.tokenReqs), len(srv.completeCalls))
	}
	seen.mu.Lock()
	defer seen.mu.Unlock()
	if want := crypto.PubkeyToAddress(relayer.PublicKey).Hex(); len(seen.seen) != 1 || seen.seen[want] == 0 {
		t.Errorf("the nodes' writers were %v, want the relayer %s alone", seen.seen, want)
	}
}

// relayedUpload runs the three steps a relayer runs, Begin, WriteChunks and
// Complete, for user's data, carrying auth.
func relayedUpload(c *Client, auth *layoutv1.RelayAuthorization, user string, data []byte) error {
	ctx := context.Background()
	sum, err := datahash.Compute(bytes.NewReader(data), int64(len(data)), 64)
	if err != nil {
		return err
	}
	b, err := c.Begin(ctx, auth, user, As{}, int64(len(data)), sum.DataHash[:], sum.Leaves, false, nil)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	w, err := c.WriteChunks(ctx, auth, b.Upload, 0, sum.Leaves, bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("write chunks: %w", err)
	}
	positions, err := b.Positions(w.Moved)
	if err != nil {
		return err
	}
	return c.Complete(ctx, auth, b.FileID, positions)
}
