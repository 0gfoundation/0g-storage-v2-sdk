package transfer

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/placement"
)

// stallingWriter collects what is written, calling first, once, before the
// first byte lands.
type stallingWriter struct {
	bytes.Buffer
	once  sync.Once
	first func()
}

func (w *stallingWriter) Write(p []byte) (int, error) {
	w.once.Do(w.first)
	return w.Buffer.Write(p)
}

// A download holds at most DownloadConcurrency chunks in memory, whatever the
// file size: each is written as soon as it is next, and no chunk is fetched
// while that many are waiting. With the writer stalled on chunk 0, at most
// that many chunks have been read — not the whole file.
func TestDownloadHoldsAtMostConcurrencyChunks(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, _ := startClusterConn(t, 64, s0, s1)
	const chunks, window = 12, 2
	data := mkData(chunks * 64)
	m, err := uploadForTest(context.Background(), conn, bytes.NewReader(data), int64(len(data)), insecureOpts)
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}
	reads := func() (n int) {
		for _, u := range allUnits(s0, s1) {
			n += u.count("Read")
		}
		return n
	}
	before := reads()

	w := &stallingWriter{first: func() {
		time.Sleep(200 * time.Millisecond) // room for any fetch not held back
		if got := reads() - before; got > window {
			t.Errorf("%d chunks read while chunk 0 waited to be written, want at most %d", got, window)
		}
	}}
	opts := insecureOpts
	opts.DownloadConcurrency = window
	if err := Download(context.Background(), placement.New(conn), m, w, opts); err != nil {
		t.Fatalf("Download: %v", err)
	}
	if !bytes.Equal(w.Bytes(), data) {
		t.Fatal("downloaded bytes differ from the file")
	}
}

// A download whose ctx is cancelled while no read is in flight — the window
// full of fetched chunks, the writer slow — returns the ctx error rather than
// waiting forever for a result no worker will send.
func TestDownloadReturnsWhenCancelledWithNoReadInFlight(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, _ := startClusterConn(t, 64, s0, s1)
	data := mkData(12 * 64)
	m, err := uploadForTest(context.Background(), conn, bytes.NewReader(data), int64(len(data)), insecureOpts)
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := &stallingWriter{first: func() {
		time.Sleep(100 * time.Millisecond) // the window's other chunk is fetched
		cancel()
	}}
	opts := insecureOpts
	opts.DownloadConcurrency = 2
	done := make(chan error, 1)
	go func() { done <- Download(ctx, placement.New(conn), m, w, opts) }()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Download = %v, want the cancellation", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Download did not return after its ctx was cancelled")
	}
}
