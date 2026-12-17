package transfer

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/layout"
	storagev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/storagev1"
)

// slowUnit is a fakeUnit behind a slow link: every Write and Read takes delay
// before the unit sees it.
type slowUnit struct {
	*fakeUnit
	delay time.Duration
}

func (s slowUnit) Write(ctx context.Context, req *storagev1.WriteRequest) (*storagev1.WriteResponse, error) {
	time.Sleep(s.delay)
	return s.fakeUnit.Write(ctx, req)
}

func (s slowUnit) Read(ctx context.Context, req *storagev1.ReadRequest) (*storagev1.ReadResponse, error) {
	time.Sleep(s.delay)
	return s.fakeUnit.Read(ctx, req)
}

// slowChain serves f behind a link that takes delay per RPC, as a one-replica
// chain.
func slowChain(t *testing.T, f *fakeUnit, delay time.Duration) *fakeResolver {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	gs := grpc.NewServer(grpc.MaxRecvMsgSize(layout.MaxMessageSize))
	storagev1.RegisterStorageUnitServer(gs, slowUnit{f, delay})
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)
	return &fakeResolver{epoch: 1, replicas: []layout.NodeRef{{ProviderID: 1, Endpoint: lis.Addr().String()}}}
}

// A data RPC's deadline is RPCTimeout plus its payload at MinTransferRate: a
// 1 MiB chunk at the default 64 KiB/s gets 16s more than a bare RPCTimeout,
// and an RPC with no payload gets RPCTimeout alone.
func TestRPCDeadlineScalesWithThePayload(t *testing.T) {
	p := newPoolOpts(t, Options{})
	if got, want := p.rpcTimeout(1<<20), DefaultRPCTimeout+16*time.Second; got != want {
		t.Errorf("deadline for 1 MiB = %v, want %v", got, want)
	}
	if got := p.rpcTimeout(0); got != DefaultRPCTimeout {
		t.Errorf("deadline for no payload = %v, want %v", got, DefaultRPCTimeout)
	}
	p = newPoolOpts(t, Options{RPCTimeout: time.Second, MinTransferRate: 1000})
	if got, want := p.rpcTimeout(500), 1500*time.Millisecond; got != want {
		t.Errorf("deadline for 500 bytes at 1000 B/s = %v, want %v", got, want)
	}
}

// A Write over a link slower than RPCTimeout alone allows, but within
// MinTransferRate for its payload, completes instead of timing out on every
// retry.
func TestChainWrite_SlowLinkCompletes(t *testing.T) {
	f := newFakeUnit(&seqClock{})
	res := slowChain(t, f, 300*time.Millisecond)
	p := newPoolOpts(t, Options{RPCTimeout: 100 * time.Millisecond, MinTransferRate: 1000})

	payload := bytes.Repeat([]byte{7}, 500) // 100ms + 500ms allowed
	if err := chainWrite(context.Background(), p, res, 1, payload); err != nil {
		t.Fatalf("chainWrite over a slow link: %v", err)
	}
	if got := f.count("Write"); got != 1 {
		t.Errorf("Write attempts = %d, want 1", got)
	}
}

// A Read is given time for its chunk's length.
func TestChainRead_SlowLinkCompletes(t *testing.T) {
	f := newFakeUnit(&seqClock{})
	payload := bytes.Repeat([]byte{7}, 500)
	f.store[1] = payload
	res := slowChain(t, f, 300*time.Millisecond)
	p := newPoolOpts(t, Options{RPCTimeout: 100 * time.Millisecond, MinTransferRate: 1000})

	got, err := chainRead(context.Background(), p, res, 1, 500, equal(payload), nil)
	if err != nil {
		t.Fatalf("chainRead over a slow link: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Errorf("read %d bytes, want the %d stored", len(got), len(payload))
	}
}

// A Read is given time for its chunk's own length, the last chunk's what is
// left of the file: a short last chunk no replica answers fails after its
// replicas' tries at about RPCTimeout each, where a whole chunk at this rate
// would be given a minute more for each.
func TestReadRange_ALastChunksReadWaitsForItsLength(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64<<10, s0, s1)
	opts := insecureOpts
	opts.RPCTimeout, opts.MinTransferRate = 100*time.Millisecond, 1<<10
	c := newTestClient(t, conn, opts)
	m := clientUpload(t, c, mkData(64<<10+10))
	for _, u := range [][3]*fakeUnit{s0, s1}[m.positions[1]%2] {
		u.setSilent(true)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	srv.serveFileByHash(m)
	hash, err := hex.DecodeString(m.DataHash)
	if err != nil {
		t.Fatal(err)
	}
	err = readRange(ctx, c, hash, 0, m.FileSize, io.Discard)
	var unavailable ErrChunkUnavailable
	if !errors.As(err, &unavailable) || unavailable.Index != 1 {
		t.Fatalf("read = %v; want chunk 1 unavailable after its replicas' tries", err)
	}
}
