package sdk_test

import (
	"bytes"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvlimits"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvrecord"
	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/fakenode"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

// GO-12: each builder's record is kvrecord.Encode of the record it means.
func TestBuilderRecords(t *testing.T) {
	defer sdk.SetNonce(func() [16]byte { return [16]byte{1} })()
	blind := func(writes []kvrecord.Write, ops ...kvrecord.Op) kvrecord.Record {
		return kvrecord.Record{Nonce: [16]byte{1}, Stream: s.ID, Snapshot: kvlimits.Blind, Writes: writes, Ops: ops}
	}
	for name, c := range map[string]struct{ got, want kvrecord.Record }{
		"create": {sdk.CreateRecord(s), blind(nil, kvrecord.Op{Code: kvlimits.OpCreate, Name: []byte("s")})},
		"drop":   {sdk.DropRecord(s), blind(nil, kvrecord.Op{Code: kvlimits.OpDrop})},
		"grant":  {sdk.GrantRecord(s, ownerW, sdk.Read|sdk.Write), blind(nil, kvrecord.Op{Code: kvlimits.OpGrant, Account: ownerW, Rights: 3})},
		"revoke": {sdk.RevokeRecord(s, ownerW, sdk.Write), blind(nil, kvrecord.Op{Code: kvlimits.OpRevoke, Account: ownerW, Rights: 2})},
		"public": {sdk.SetPublicRecord(s, true), blind(nil, kvrecord.Op{Code: kvlimits.OpSetPublic, Public: true})},
		"put":    {sdk.PutRecord(s, []byte("k"), []byte("v")), blind([]kvrecord.Write{{Key: []byte("k"), Value: []byte("v")}})},
		"delete": {sdk.DeleteRecord(s, []byte("k")), blind([]kvrecord.Write{{Delete: true, Key: []byte("k")}})},
	} {
		gb, err := kvrecord.Encode(c.got)
		must(t, err)
		wb, err := kvrecord.Encode(c.want)
		must(t, err)
		if !bytes.Equal(gb, wb) {
			t.Errorf("%s: record differs", name)
		}
	}
}

// txnNode answers Get k with "v" at version 40 and every other key not
// found, at applied 90.
func txnNode() *fakenode.Node {
	return &fakenode.Node{Get: func(req *kvinstancev1.GetRequest) ([]*kvinstancev1.GetPart, error) {
		if string(req.GetKey()) == "k" {
			return []*kvinstancev1.GetPart{{Found: true, Version: 40, Applied: 90, Size: 1, Data: []byte("v")}}, nil
		}
		return []*kvinstancev1.GetPart{{Applied: 90}}, nil
	}}
}

// GO-12: a Txn that reads nothing is blind; its writes keep the last per
// key, in first-write order, and its grants and revokes join them in one
// record. A Txn with nothing to write has no record.
func TestTxnWritesAreBlind(t *testing.T) {
	defer sdk.SetNonce(func() [16]byte { return [16]byte{1} })()
	tx := sdk.NewTxn(ctx, dial(t, txnNode()), s)
	if _, err := tx.Record(); err == nil {
		t.Fatal("an empty Txn has a record")
	}
	tx.Put([]byte("k"), []byte("v"))
	tx.Put([]byte("j"), []byte("w"))
	tx.Delete([]byte("k"))
	tx.Grant(ownerW, sdk.Read)
	tx.Revoke(ownerW, sdk.Write)
	got, err := tx.Record()
	must(t, err)
	want := kvrecord.Record{Nonce: [16]byte{1}, Stream: s.ID, Snapshot: kvlimits.Blind,
		Writes: []kvrecord.Write{{Delete: true, Key: []byte("k")}, {Key: []byte("j"), Value: []byte("w")}},
		Ops:    []kvrecord.Op{{Code: kvlimits.OpGrant, Account: ownerW, Rights: 1}, {Code: kvlimits.OpRevoke, Account: ownerW, Rights: 2}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("record %+v, want %+v", got, want)
	}
}

// GO-12: a Txn's record holds every key it asked the node for, found or
// not, once each, its last write per key, and its first read's applied as
// the snapshot.
func TestTxnRecord(t *testing.T) {
	defer sdk.SetNonce(func() [16]byte { return [16]byte{1} })()
	n := txnNode()
	tx := sdk.NewTxn(ctx, dial(t, n), s)
	for _, k := range []string{"k", "k", "k2"} {
		_, err := tx.Get([]byte(k))
		must(t, err)
	}
	tx.Put([]byte("k"), []byte("a"))
	tx.Put([]byte("k"), []byte("b"))
	if v, err := tx.Get([]byte("k")); err != nil || !v.Found || string(v.Value) != "b" || v.Version != 0 {
		t.Fatalf("read-your-write %+v %v", v, err)
	}
	var at []uint64
	for _, m := range n.Calls("Get") {
		at = append(at, m.(*kvinstancev1.GetRequest).GetAt())
	}
	if !reflect.DeepEqual(at, []uint64{0, 90, 90}) {
		t.Fatalf("Gets at %v, want [0 90 90]: one node call per read, pinned after the first", at)
	}
	got, err := tx.Record()
	must(t, err)
	want := kvrecord.Record{Nonce: [16]byte{1}, Stream: s.ID, Snapshot: 90,
		Reads: [][]byte{[]byte("k"), []byte("k2")}, Writes: []kvrecord.Write{{Key: []byte("k"), Value: []byte("b")}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("record %+v, want %+v", got, want)
	}

	// A buffered delete reads as missing, from the buffer.
	tx.Delete([]byte("k"))
	if v, err := tx.Get([]byte("k")); err != nil || v.Found || v.Value != nil || len(n.Calls("Get")) != 3 {
		t.Fatalf("buffered delete %+v %v", v, err)
	}

	// Reads alone: no record.
	tx = sdk.NewTxn(ctx, dial(t, txnNode()), s)
	_, err = tx.Get([]byte("k"))
	must(t, err)
	if _, err := tx.Record(); err == nil {
		t.Fatal("a Txn that only reads has a record")
	}
}

// GO-12: a Txn's scan pins the snapshot like a Get, and every key it
// returns is a read.
func TestTxnScanReads(t *testing.T) {
	defer sdk.SetNonce(func() [16]byte { return [16]byte{1} })()
	n := txnNode()
	n.Scan = func(*kvinstancev1.ScanRequest) (*kvinstancev1.ScanReply, error) {
		return &kvinstancev1.ScanReply{Applied: 80, Entries: entries("a", 2)}, nil
	}
	tx := sdk.NewTxn(ctx, dial(t, n), s)
	es, err := tx.Scan(sdk.ScanOptions{Prefix: []byte("a"), Limit: 10})
	if err != nil || len(es) != 2 || string(es[1].Key) != "a1" {
		t.Fatalf("%+v %v", es, err)
	}
	_, err = tx.Get([]byte("k"))
	must(t, err)
	tx.Put([]byte("a0"), []byte("x"))
	if at := n.Calls("Get")[0].(*kvinstancev1.GetRequest).GetAt(); at != 80 {
		t.Fatalf("Get at %d, want the scan's 80", at)
	}
	got, err := tx.Record()
	must(t, err)
	if got.Snapshot != 80 || !reflect.DeepEqual(got.Reads, [][]byte{[]byte("a0"), []byte("a1"), []byte("k")}) {
		t.Fatalf("record %+v", got)
	}

	// A scan that finds nothing still fixes the snapshot.
	n.Scan = func(*kvinstancev1.ScanRequest) (*kvinstancev1.ScanReply, error) {
		return &kvinstancev1.ScanReply{Applied: 70}, nil
	}
	tx = sdk.NewTxn(ctx, dial(t, n), s)
	_, err = tx.Scan(sdk.ScanOptions{Limit: 1})
	must(t, err)
	tx.Put([]byte("k"), []byte("v"))
	if got, err := tx.Record(); err != nil || got.Snapshot != 70 || len(got.Reads) != 0 {
		t.Fatalf("empty scan %+v %v", got, err)
	}

	// A scan of two pages pins the position it read at: the first page's
	// applied, which the second page is asked at, not the second's applied.
	n.Scan = func(*kvinstancev1.ScanRequest) (*kvinstancev1.ScanReply, error) {
		if len(n.Calls("Scan"))%2 == 1 {
			return &kvinstancev1.ScanReply{Applied: 90, Entries: entries("a", 1), Cursor: []byte("c1")}, nil
		}
		return &kvinstancev1.ScanReply{Applied: 120, Entries: entries("b", 1)}, nil
	}
	tx = sdk.NewTxn(ctx, dial(t, n), s)
	if es, err := tx.Scan(sdk.ScanOptions{Limit: 10}); err != nil || len(es) != 2 {
		t.Fatalf("two pages %+v %v", es, err)
	}
	tx.Put([]byte("a0"), []byte("x"))
	if got, err := tx.Record(); err != nil || got.Snapshot != 90 {
		t.Fatalf("two pages %+v %v, want snapshot 90", got, err)
	}
}

// GO-13: two records of the same body differ in their nonce alone.
func TestNonceIsRandom(t *testing.T) {
	a, err := kvrecord.Encode(sdk.PutRecord(s, []byte("k"), []byte("v")))
	must(t, err)
	b, err := kvrecord.Encode(sdk.PutRecord(s, []byte("k"), []byte("v")))
	must(t, err)
	if bytes.Equal(a[8:24], b[8:24]) || !bytes.Equal(a[:8], b[:8]) || !bytes.Equal(a[24:], b[24:]) {
		t.Fatalf("records\n%x\n%x\nshould differ at bytes 8..24 alone", a, b)
	}
}

// GO-14: a write whose record breaks a K1 limit is refused by the encoding
// every write makes before it sends: no Write and no upload, through the
// node or an Uploader alike. A transaction's scan limit is refused before
// any node call.
func TestRecordLimitsAreLocal(t *testing.T) {
	named := func(name string) sdk.Stream {
		return sdk.Stream{Owner: ownerA, Name: name, ID: sdk.StreamID(ownerA, name)}
	}
	verbs := map[string]func(c *sdk.Client) (sdk.Result, error){
		"empty key": func(c *sdk.Client) (sdk.Result, error) { return c.Put(ctx, s, nil, []byte("v")) },
		"long key": func(c *sdk.Client) (sdk.Result, error) {
			return c.Put(ctx, s, make([]byte, kvlimits.MaxKeySize+1), []byte("v"))
		},
		"empty name": func(c *sdk.Client) (sdk.Result, error) { return c.Create(ctx, named("")) },
		"long name": func(c *sdk.Client) (sdk.Result, error) {
			return c.Create(ctx, named(string(make([]byte, kvlimits.MaxNameSize+1))))
		},
		"no rights":   func(c *sdk.Client) (sdk.Result, error) { return c.Grant(ctx, s, ownerW, 0) },
		"unknown bit": func(c *sdk.Client) (sdk.Result, error) { return c.Grant(ctx, s, ownerW, 8) },
		"over 64 MiB": func(c *sdk.Client) (sdk.Result, error) {
			return c.Put(ctx, s, []byte("k"), make([]byte, kvlimits.MaxRecord))
		},
		"over entries": func(c *sdk.Client) (sdk.Result, error) {
			return c.Run(ctx, s, func(tx *sdk.Txn) error {
				for i := range kvlimits.MaxEntries + 1 {
					tx.Put([]byte{byte(i >> 16), byte(i >> 8), byte(i)}, nil)
				}
				return nil
			})
		},
	}
	for _, direct := range []bool{false, true} {
		n := uploadedAt(100, committedAt(101))
		up := &fakeUploader{fileID: 101}
		o := sdk.Options{Insecure: true, OutcomePoll: 10 * time.Millisecond}
		if direct {
			o.Uploader = up
		}
		c := dialWith(t, n, o)
		for name, verb := range verbs {
			r, err := verb(c)
			var inv *kvrecord.InvalidError
			if !errors.As(err, &inv) || r != (sdk.Result{}) {
				t.Errorf("direct %v, %s: %+v %v; want *kvrecord.InvalidError and no result", direct, name, r, err)
			}
		}
		if len(n.Calls("Write")) != 0 || len(up.uploads) != 0 {
			t.Fatalf("direct %v: %d writes, %d uploads; want none", direct, len(n.Calls("Write")), len(up.uploads))
		}
	}

	n := txnNode()
	tx := sdk.NewTxn(ctx, dial(t, n), s)
	for _, limit := range []int{0, kvlimits.MaxScanLimit + 1} {
		if _, err := tx.Scan(sdk.ScanOptions{Limit: limit}); err == nil {
			t.Errorf("scan limit %d accepted", limit)
		}
	}
	if len(n.Calls("Scan")) != 0 {
		t.Fatal("a refused scan limit reached the node")
	}
}
