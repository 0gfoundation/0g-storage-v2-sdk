package sdk_test

import (
	"bytes"
	"context"
	"sync"
	"testing"

	"google.golang.org/grpc"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvlimits"
	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

// Q-16, Q-21: the SDK sends data parts of at most kvlimits.MaxPartSize and asks
// for scan pages of at most kvlimits.MaxScanLimit keys, the instance API's
// wire limits in 0g-storage-common (the proxy records them).
func TestTheSDKKeepsTheWireLimits(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	tx, _ := g.c.Begin(ctx)
	tx.Put(g.s, []byte("big"), bytes.Repeat([]byte("v"), 3*kvlimits.MaxPartSize+1))
	if _, err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	parts := g.rec.Parts()
	for _, n := range parts {
		if n > kvlimits.MaxPartSize {
			t.Fatalf("a data part of %d bytes", n)
		}
	}
	if len(parts) != 4 {
		t.Fatalf("%d data parts for 3 MiB and a byte, want 4", len(parts))
	}
	for _, o := range []sdk.ScanOptions{{PageSize: 5000}, {}, {Limit: 5000}} {
		for it := g.c.Scan(ctx, g.s, o); it.Next(); {
		}
		scans := g.rec.Scans()
		if l := scans[len(scans)-1].GetLimit(); l == 0 || l > kvlimits.MaxScanLimit {
			t.Fatalf("scan %+v asked for a page of %d keys", o, l)
		}
	}
}

// keeper is a connection that keeps each Commit data part as it was handed
// to gRPC, by reference, as a stats handler or an interceptor may.
type keeper struct {
	grpc.ClientConnInterface
	mu    sync.Mutex
	parts [][]byte
}

func (k *keeper) NewStream(ctx context.Context, desc *grpc.StreamDesc, method string, opts ...grpc.CallOption) (grpc.ClientStream, error) {
	cs, err := k.ClientConnInterface.NewStream(ctx, desc, method, opts...)
	if err != nil {
		return nil, err
	}
	return &kept{ClientStream: cs, k: k}, nil
}

type kept struct {
	grpc.ClientStream
	k *keeper
}

func (s *kept) SendMsg(m any) error {
	if p, ok := m.(*kvinstancev1.CommitPart); ok && p.GetData() != nil {
		s.k.mu.Lock()
		s.k.parts = append(s.k.parts, p.GetData())
		s.k.mu.Unlock()
	}
	return s.ClientStream.SendMsg(m)
}

// Q-27: the SDK never changes a message once it handed it to gRPC (an
// interceptor or a stats handler may read it later): every data part a
// Commit sent, of a Put value and of a PutReader value, still holds its own
// bytes when the Commit returns.
func TestEachDataPartKeepsItsOwnBytes(t *testing.T) {
	g := newRig(t)
	k := &keeper{ClientConnInterface: g.rec}
	c, err := sdk.New(k)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	value := make([]byte, 3*kvlimits.MaxPartSize+1)
	for i := range value {
		value[i] = byte(i/kvlimits.MaxPartSize) + 1 // each part's bytes its own
	}
	tx, _ := c.Begin(ctx)
	tx.Put(g.s, []byte("put"), value)
	tx.PutReader(g.s, []byte("reader"), bytes.NewReader(value), uint64(len(value)))
	if _, err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := bytes.Join(k.parts, nil); !bytes.Equal(got, append(bytes.Clone(value), value...)) {
		t.Fatalf("the %d parts sent now hold other bytes than the values they carried", len(k.parts))
	}
}
