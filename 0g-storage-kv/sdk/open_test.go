package sdk_test

import (
	"context"
	"testing"

	"github.com/ethereum/go-ethereum/common"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/kvexample"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

// §4.3, §10: an open instance ignores the four entries, so a client with
// a key works against one, and the real instance's server takes a signed
// call's content type and pinned bytes in every shape: unary calls, Get,
// a Scan page, a Commit and the stream calls.
func TestAClientWithAKeyWorksAgainstAnOpenInstance(t *testing.T) {
	i := kvexample.Start(t)
	ctx := context.Background()
	st, err := sdk.Dial(i.Addr(), sdk.WithInsecure())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	status, err := st.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	c, err := sdk.Dial(i.Addr(), sdk.WithInsecure(), sdk.WithKey(testKey(t), relayauth.Testnet(), common.HexToAddress(status.Operator)))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	info, err := c.CreateStream(ctx, "s")
	if err != nil {
		t.Fatal(err)
	}
	s := [16]byte(info.Stream)
	if _, err := c.GrantWriter(ctx, s, info.CreatorPrincipal); err != nil {
		t.Fatal(err)
	}
	n, err := c.RunTxn(ctx, func(tx *sdk.Txn) error { return tx.Put(s, []byte("k"), []byte("v")) })
	if err != nil {
		t.Fatal(err)
	}
	if v, err := c.Get(ctx, s, []byte("k"), sdk.At(n)); err != nil || string(v.Value) != "v" {
		t.Fatalf("Get = %+v, %v", v, err)
	}
	it := c.Scan(ctx, s, sdk.ScanOptions{At: n})
	keys := 0
	for it.Next() {
		keys++
	}
	if it.Err() != nil || keys != 1 {
		t.Fatalf("Scan found %d keys, %v", keys, it.Err())
	}
}
