package sdk_test

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvauth"
	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/fakenode"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

// scanPages is a node whose nth Scan answers pages[n], each at applied 90.
func scanPages(pages ...*kvinstancev1.ScanReply) *fakenode.Node {
	n := &fakenode.Node{}
	n.Scan = func(req *kvinstancev1.ScanRequest) (*kvinstancev1.ScanReply, error) {
		p := pages[len(n.Calls("Scan"))-1]
		p.Applied = 90
		return p, nil
	}
	return n
}

// entries is n entries named prefix0…, each its key as its value.
func entries(prefix string, n int) []*kvinstancev1.ScanEntry {
	var es []*kvinstancev1.ScanEntry
	for i := range n {
		k := []byte(fmt.Sprintf("%s%d", prefix, i))
		es = append(es, &kvinstancev1.ScanEntry{Key: k, Value: k, Size: uint64(len(k)), Version: 40})
	}
	return es
}

// threePages is GO-09's node: cursors c1, c2 and empty, with 2, 2 and 1
// entries.
func threePages() *fakenode.Node {
	return scanPages(
		&kvinstancev1.ScanReply{Entries: entries("a", 2), Cursor: []byte("c1")},
		&kvinstancev1.ScanReply{Entries: entries("b", 2), Cursor: []byte("c2")},
		&kvinstancev1.ScanReply{Entries: entries("c", 1)},
	)
}

// keys drains it.
func keys(t *testing.T, it *sdk.Iterator) []string {
	t.Helper()
	var got []string
	for it.Next() {
		e := it.Entry()
		if !bytes.Equal(e.Key, e.Value) || e.Version != 40 {
			t.Fatalf("entry %+v", e)
		}
		got = append(got, string(e.Key))
	}
	must(t, it.Err())
	return got
}

// asked is every Scan request's limit.
func asked(n *fakenode.Node) []uint32 {
	var l []uint32
	for _, q := range n.Calls("Scan") {
		l = append(l, q.(*kvinstancev1.ScanRequest).GetLimit())
	}
	return l
}

// GO-09: pages follow the cursor, pinned at the first page's applied (At,
// when set, pins every page), each signed over its own cursor; Limit caps
// the total.
func TestScanPages(t *testing.T) {
	n := threePages()
	opts := sdk.ScanOptions{From: []byte("a"), To: []byte("z"), Prefix: []byte("")}
	it := dial(t, n).Scan(ctx, s, opts)
	if got := fmt.Sprint(keys(t, it)); got != "[a0 a1 b0 b1 c0]" || it.Applied() != 90 {
		t.Fatalf("keys %s, applied %d", got, it.Applied())
	}
	calls := n.Calls("Scan")
	if len(calls) != 3 {
		t.Fatalf("%d pages asked", len(calls))
	}
	for i, want := range []struct {
		at     uint64
		cursor string
	}{{0, ""}, {90, "c1"}, {90, "c2"}} {
		req := calls[i].(*kvinstancev1.ScanRequest)
		if req.GetAt() != want.at || string(req.GetCursor()) != want.cursor || !bytes.Equal(req.GetStream(), s.ID[:]) ||
			string(req.GetFrom()) != "a" || string(req.GetTo()) != "z" || req.GetLimit() != 1000 {
			t.Fatalf("request %d: %v", i, req)
		}
		read := kvauth.Read{Method: "Scan", Stream: s.ID, At: want.at, IssuedAt: req.GetAuth().GetIssuedAt(),
			ArgsHash: kvauth.ScanArgs(req.GetFrom(), req.GetTo(), req.GetPrefix(), req.GetLimit(), req.GetReverse(), []byte(want.cursor))}
		if got, err := kvauth.RecoverRead(kvauth.Testnet(), read, req.GetAuth().GetSignature()); err != nil || got != addr10 {
			t.Fatalf("request %d recovers to %v, %v; want %v", i, got, err, addr10)
		}
	}

	n = threePages()
	got := keys(t, dial(t, n).Scan(ctx, s, sdk.ScanOptions{Limit: 3, Reverse: true}))
	if fmt.Sprint(got) != "[a0 a1 b0]" || fmt.Sprint(asked(n)) != "[3 1]" {
		t.Fatalf("Limit 3: keys %v, asked %v", got, asked(n))
	}
	if !n.Calls("Scan")[0].(*kvinstancev1.ScanRequest).GetReverse() {
		t.Fatal("Reverse not sent")
	}

	n = threePages()
	it = dial(t, n).Scan(ctx, s, sdk.ScanOptions{At: 50})
	keys(t, it)
	for i, q := range n.Calls("Scan") {
		if q.(*kvinstancev1.ScanRequest).GetAt() != 50 {
			t.Fatalf("At 50: page %d asked at %d", i, q.(*kvinstancev1.ScanRequest).GetAt())
		}
	}

	it = dial(t, threePages()).Scan(ctx, s, sdk.ScanOptions{Limit: -1})
	if it.Next() || it.Err() == nil {
		t.Fatal("a negative Limit accepted")
	}
}

// GO-10: an omitted value is read by one Get of its key at the scan's
// position; a Get that finds nothing ends the scan with an error.
func TestScanFetchesOmittedValues(t *testing.T) {
	omitted := func(get func(*kvinstancev1.GetRequest) ([]*kvinstancev1.GetPart, error)) *fakenode.Node {
		n := scanPages(&kvinstancev1.ScanReply{Entries: []*kvinstancev1.ScanEntry{
			{Key: []byte("a"), Value: []byte("a"), Size: 1, Version: 40},
			{Key: []byte("big"), Size: 10, Version: 40, ValueOmitted: true},
		}})
		n.Get = get
		return n
	}
	ten := []byte("0123456789")
	n := omitted(func(*kvinstancev1.GetRequest) ([]*kvinstancev1.GetPart, error) {
		return []*kvinstancev1.GetPart{{Found: true, Version: 40, Applied: 90, Size: 10, Data: ten}}, nil
	})
	it := dial(t, n).Scan(ctx, s, sdk.ScanOptions{})
	var got []sdk.Entry
	for it.Next() {
		got = append(got, it.Entry())
	}
	must(t, it.Err())
	if len(got) != 2 || !bytes.Equal(got[1].Value, ten) || string(got[1].Key) != "big" || got[1].Version != 40 {
		t.Fatalf("entries %+v", got)
	}
	gets := n.Calls("Get")
	if len(gets) != 1 || string(gets[0].(*kvinstancev1.GetRequest).GetKey()) != "big" || gets[0].(*kvinstancev1.GetRequest).GetAt() != 90 {
		t.Fatalf("gets %v", gets)
	}

	it = dial(t, omitted(func(*kvinstancev1.GetRequest) ([]*kvinstancev1.GetPart, error) {
		return []*kvinstancev1.GetPart{{Applied: 90}}, nil
	})).Scan(ctx, s, sdk.ScanOptions{})
	for it.Next() {
	}
	if it.Err() == nil {
		t.Fatal("an omitted value not found accepted")
	}
}
