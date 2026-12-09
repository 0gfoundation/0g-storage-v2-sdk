package transfer

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/crypto"
	"google.golang.org/grpc"
)

// secureCluster starts the two stripes of three units behind verified TLS —
// each presenting a node certificate bound to a fresh operator key, which the
// layout reports — and returns the layout connection.
func secureCluster(tb testing.TB, chunkSize int64) *grpc.ClientConn {
	tb.Helper()
	_, s0, s1 := newStripes()
	srv := &fakeLayout{epoch: 7, chunkSize: chunkSize, units: [][]*fakeUnit{s0[:], s1[:]}, operators: map[string]string{}}
	for i, stripe := range [][3]*fakeUnit{s0, s1} {
		var endpoints []string
		for j, u := range stripe {
			id, operator := nodeIdentity(tb, uint64(i*100+j+1))
			endpoint := startFakeTLS(tb, u, id)
			srv.operators[endpoint] = operator
			endpoints = append(endpoints, endpoint)
		}
		srv.stripes = append(srv.stripes, endpoints)
	}
	return serveLayout(tb, srv)
}

// BenchmarkUploadSmallFile measures what a Client saves a small file: a 4 KiB
// upload over verified TLS, either through a Client of its own (the
// package-level UploadFile, as the CLI sends a file) or through one Client for
// every file. On loopback the difference is the CPU of the R handshakes and of
// minting the identity; over a network each dial also costs its round trips.
func BenchmarkUploadSmallFile(b *testing.B) {
	key, err := crypto.GenerateKey()
	if err != nil {
		b.Fatal(err)
	}
	opts := testRetry(Options{UserKey: hex.EncodeToString(crypto.FromECDSA(key)), CompleteRetryBackoff: time.Millisecond})
	file := func(i int) []byte {
		data := make([]byte, 4<<10)
		binary.LittleEndian.PutUint64(data, uint64(i))
		return data
	}
	ctx := context.Background()

	b.Run("per-file", func(b *testing.B) {
		conn := secureCluster(b, 1<<20)
		for i := 0; b.Loop(); i++ {
			data := file(i)
			if _, _, err := UploadFile(ctx, conn, testUser, bytes.NewReader(data), int64(len(data)), opts); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("one-client", func(b *testing.B) {
		c := newTestClient(b, secureCluster(b, 1<<20), opts)
		for i := 0; b.Loop(); i++ {
			data := file(i)
			if _, _, err := c.UploadFile(ctx, testUser, bytes.NewReader(data), int64(len(data))); err != nil {
				b.Fatal(err)
			}
		}
	})
}
