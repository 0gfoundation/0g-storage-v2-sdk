package sdk_test

import (
	"bytes"
	"errors"
	"testing"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvauth"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvlimits"
	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/fakenode"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

// getParts is a node whose Get answers parts.
func getParts(parts ...*kvinstancev1.GetPart) *fakenode.Node {
	return &fakenode.Node{Get: func(*kvinstancev1.GetRequest) ([]*kvinstancev1.GetPart, error) { return parts, nil }}
}

// GO-07: parts are assembled to the size the first part names.
func TestGetAssemblesParts(t *testing.T) {
	v := bytes.Repeat([]byte{7}, 5<<19) // 2.5 MiB
	got, err := dial(t, getParts(
		&kvinstancev1.GetPart{Found: true, Version: 40, Applied: 90, Size: uint64(len(v)), Data: v[:1<<20]},
		&kvinstancev1.GetPart{Data: v[1<<20 : 2<<20]}, &kvinstancev1.GetPart{Data: v[2<<20:]},
	)).Get(ctx, s, []byte("k"), sdk.ReadOptions{})
	if err != nil || !got.Found || got.Version != 40 || got.Applied != 90 || !bytes.Equal(got.Value, v) {
		t.Fatalf("%+v %v", got, err)
	}

	for name, size := range map[string]uint64{"one byte short": uint64(len(v)) + 1, "one byte over": uint64(len(v)) - 1, "beyond a record": kvlimits.MaxRecord + 1} {
		_, err := dial(t, getParts(
			&kvinstancev1.GetPart{Found: true, Version: 40, Applied: 90, Size: size, Data: v[:1<<20]},
			&kvinstancev1.GetPart{Data: v[1<<20 : 2<<20]}, &kvinstancev1.GetPart{Data: v[2<<20:]},
		)).Get(ctx, s, []byte("k"), sdk.ReadOptions{})
		if !errors.Is(err, sdk.ErrShortValue) {
			t.Errorf("%s: got %v, want ErrShortValue", name, err)
		}
	}

	got, err = dial(t, getParts(&kvinstancev1.GetPart{Applied: 90})).Get(ctx, s, []byte("k"), sdk.ReadOptions{})
	if err != nil || got.Found || got.Value != nil || got.Applied != 90 {
		t.Fatalf("not found: %+v %v", got, err)
	}

	if _, err := dial(t, getParts()).Get(ctx, s, []byte("k"), sdk.ReadOptions{}); err == nil {
		t.Fatal("a Get answered by no part accepted")
	}
}

// GO-08
func TestGetSendsAndSignsAt(t *testing.T) {
	n := getParts(&kvinstancev1.GetPart{Applied: 9})
	if _, err := dial(t, n).Get(ctx, s, []byte("k"), sdk.ReadOptions{At: 7}); err != nil {
		t.Fatal(err)
	}
	req := n.Calls("Get")[0].(*kvinstancev1.GetRequest)
	if req.GetAt() != 7 || !bytes.Equal(req.GetStream(), s.ID[:]) || string(req.GetKey()) != "k" {
		t.Fatalf("request %v", req)
	}
	read := kvauth.Read{Method: "Get", Stream: s.ID, ArgsHash: kvauth.GetArgs([]byte("k")), At: 7, IssuedAt: req.GetAuth().GetIssuedAt()}
	if got, err := kvauth.RecoverRead(kvauth.Testnet(), read, req.GetAuth().GetSignature()); err != nil || got != addr10 {
		t.Fatalf("recovers to %v, %v; want %v", got, err, addr10)
	}
}

// GO-08, GO-09: a key outside 1–MaxKeySize bytes, or a scan bound longer
// than MaxKeySize, is refused before any node call, as the node would
// refuse it, never a panic of the signature's encoding; a node cursor
// longer than MaxKeySize ends the scan as a malformed reply.
func TestReadsCheckLengths(t *testing.T) {
	n := getParts(&kvinstancev1.GetPart{Applied: 9})
	c := dial(t, n)
	for _, k := range [][]byte{nil, make([]byte, kvlimits.MaxKeySize+1), make([]byte, 1<<16)} {
		if _, err := c.Get(ctx, s, k, sdk.ReadOptions{}); err == nil {
			t.Errorf("Get of a %d-byte key accepted", len(k))
		}
		if _, err := sdk.NewTxn(ctx, c, s).Get(k); err == nil {
			t.Errorf("Txn.Get of a %d-byte key accepted", len(k))
		}
	}
	long := make([]byte, 1<<16)
	for name, o := range map[string]sdk.ScanOptions{"From": {From: long}, "To": {To: long}, "Prefix": {Prefix: long}} {
		if it := c.Scan(ctx, s, o); it.Next() || it.Err() == nil {
			t.Errorf("a scan with a %d-byte %s accepted", len(long), name)
		}
		o.Limit = 1
		if _, err := sdk.NewTxn(ctx, c, s).Scan(o); err == nil {
			t.Errorf("a Txn scan with a %d-byte %s accepted", len(long), name)
		}
	}
	if len(n.Calls("Get"))+len(n.Calls("Scan")) != 0 {
		t.Fatal("a refused length reached the node")
	}

	m := scanPages(&kvinstancev1.ScanReply{Entries: entries("a", 1), Cursor: make([]byte, kvlimits.MaxKeySize+1)}, &kvinstancev1.ScanReply{})
	it := dial(t, m).Scan(ctx, s, sdk.ScanOptions{})
	for it.Next() {
	}
	if it.Err() == nil || len(m.Calls("Scan")) != 1 {
		t.Fatalf("a %d-byte cursor: %v after %d pages", kvlimits.MaxKeySize+1, it.Err(), len(m.Calls("Scan")))
	}
}
