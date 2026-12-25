package sdk_test

import (
	"encoding/binary"
	"errors"
	"reflect"
	"testing"

	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/fakenode"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

// h is the data hash of the record at position p in these tests.
func h(p uint64) [32]byte {
	var d [32]byte
	d[0] = 0xd0
	binary.BigEndian.PutUint64(d[24:], p)
	return d
}

// page answers the deletable entries at positions, each with h, and more.
func page(positions []uint64, more bool) func(*kvinstancev1.DeletableRequest) (*kvinstancev1.DeletableReply, error) {
	return func(*kvinstancev1.DeletableRequest) (*kvinstancev1.DeletableReply, error) {
		r := &kvinstancev1.DeletableReply{More: more}
		for _, p := range positions {
			d := h(p)
			r.Entries = append(r.Entries, &kvinstancev1.DeletableEntry{Position: p, DataHash: d[:]})
		}
		return r, nil
	}
}

func okForget(*kvinstancev1.ForgetRequest) (*kvinstancev1.ForgetReply, error) {
	return &kvinstancev1.ForgetReply{}, nil
}

// forgotten is the positions of each Forget n took.
func forgotten(n *fakenode.Node) [][]uint64 {
	var got [][]uint64
	for _, f := range n.Calls("Forget") {
		got = append(got, f.(*kvinstancev1.ForgetRequest).GetPositions())
	}
	return got
}

// GO-25
func TestCleanupDeletesWithTheExpectedID(t *testing.T) {
	up := &fakeUploader{}
	n := &fakenode.Node{Deletable: page([]uint64{100, 200}, false), Forget: okForget}
	c := dialWith(t, n, sdk.Options{Insecure: true, Uploader: up})
	got, err := c.Cleanup(ctx, ownerA)
	want := []deleteCall{{"zg-kv", h(100), 101}, {"zg-kv", h(200), 201}}
	if err != nil || got != 2 || !reflect.DeepEqual(up.deletes, want) {
		t.Fatalf("%d %v %v", got, err, up.deletes)
	}
	if f := forgotten(n); !reflect.DeepEqual(f, [][]uint64{{100, 200}}) {
		t.Fatal(f)
	}
	if o := n.Calls("Forget")[0].(*kvinstancev1.ForgetRequest).GetOwner(); !reflect.DeepEqual(o, ownerA[:]) {
		t.Fatalf("Forget names owner %x", o)
	}
}

// GO-27
func TestCleanupNeedsAnUploader(t *testing.T) {
	n := &fakenode.Node{Deletable: page([]uint64{100}, false), Forget: okForget}
	got, err := dial(t, n).Cleanup(ctx, ownerA)
	if !errors.Is(err, sdk.ErrNoUploader) || got != 0 {
		t.Fatalf("%d %v", got, err)
	}
	if calls := len(n.Calls("Deletable")); calls != 0 {
		t.Fatalf("%d Deletable calls", calls)
	}
}

// GO-26
func TestCleanupStopsAndForgetsOnlyWhatWent(t *testing.T) {
	fail := errors.New("storage refused")
	up := &fakeUploader{failOn: map[[32]byte]error{h(200): fail}}
	n := &fakenode.Node{Forget: okForget}
	n.Deletable = func(r *kvinstancev1.DeletableRequest) (*kvinstancev1.DeletableReply, error) {
		if len(n.Calls("Deletable")) == 1 {
			return page([]uint64{100, 200}, false)(r)
		}
		return page([]uint64{200}, false)(r) // the node now lists what is left
	}
	c := dialWith(t, n, sdk.Options{Insecure: true, Uploader: up})
	got, err := c.Cleanup(ctx, ownerA)
	if !errors.Is(err, fail) || got != 1 || !reflect.DeepEqual(up.deletes, []deleteCall{{"zg-kv", h(100), 101}}) {
		t.Fatalf("%d %v %v", got, err, up.deletes)
	}
	if f := forgotten(n); !reflect.DeepEqual(f, [][]uint64{{100}}) {
		t.Fatal(f)
	}

	up.failOn, up.deletes = nil, nil
	got, err = c.Cleanup(ctx, ownerA)
	if err != nil || got != 1 || !reflect.DeepEqual(up.deletes, []deleteCall{{"zg-kv", h(200), 201}}) {
		t.Fatalf("again: %d %v %v", got, err, up.deletes)
	}
	if f := forgotten(n); !reflect.DeepEqual(f, [][]uint64{{100}, {200}}) {
		t.Fatal(f)
	}
}

// GO-28
func TestCleanupPages(t *testing.T) {
	first := make([]uint64, 1000)
	for i := range first {
		first[i] = 10 + 2*uint64(i)
	}
	up := &fakeUploader{}
	n := &fakenode.Node{Forget: okForget}
	n.Deletable = func(r *kvinstancev1.DeletableRequest) (*kvinstancev1.DeletableReply, error) {
		if len(n.Calls("Deletable")) == 1 {
			return page(first, true)(r)
		}
		return page([]uint64{5000}, false)(r)
	}
	got, err := dialWith(t, n, sdk.Options{Insecure: true, Uploader: up}).Cleanup(ctx, ownerA)
	if err != nil || got != 1001 || len(up.deletes) != 1001 || up.deletes[1000] != (deleteCall{"zg-kv", h(5000), 5001}) {
		t.Fatalf("%d %v, %d deletes", got, err, len(up.deletes))
	}
	calls := n.Calls("Deletable")
	if len(calls) != 2 || calls[1].(*kvinstancev1.DeletableRequest).GetFromPosition() != first[999]+1 {
		t.Fatalf("%d Deletable calls: %v", len(calls), calls)
	}
	if f := forgotten(n); len(f) != 2 || !reflect.DeepEqual(f[0], first) || !reflect.DeepEqual(f[1], []uint64{5000}) {
		t.Fatalf("%d Forgets", len(f))
	}
}
