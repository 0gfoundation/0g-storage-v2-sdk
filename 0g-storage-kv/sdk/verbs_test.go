package sdk_test

import (
	"bytes"
	"context"
	"testing"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvrecord"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

// GO-12: each verb, against a node that uploads at 100 and answers
// committed, sends exactly its builder's record.
func TestVerbsSendTheirRecords(t *testing.T) {
	defer sdk.SetNonce(func() [16]byte { return [16]byte{1} })()
	for name, c := range map[string]struct {
		verb func(c *sdk.Client) (sdk.Result, error)
		want kvrecord.Record
	}{
		"create": {func(c *sdk.Client) (sdk.Result, error) { return c.Create(ctx, s) }, sdk.CreateRecord(s)},
		"drop":   {func(c *sdk.Client) (sdk.Result, error) { return c.Drop(ctx, s) }, sdk.DropRecord(s)},
		"grant": {func(c *sdk.Client) (sdk.Result, error) { return c.Grant(ctx, s, ownerW, sdk.Read|sdk.Write) },
			sdk.GrantRecord(s, ownerW, sdk.Read|sdk.Write)},
		"revoke": {func(c *sdk.Client) (sdk.Result, error) { return c.Revoke(ctx, s, ownerW, sdk.Admin) },
			sdk.RevokeRecord(s, ownerW, sdk.Admin)},
		"public": {func(c *sdk.Client) (sdk.Result, error) { return c.SetPublic(ctx, s, true) }, sdk.SetPublicRecord(s, true)},
		"put": {func(c *sdk.Client) (sdk.Result, error) { return c.Put(ctx, s, []byte("k"), []byte("v")) },
			sdk.PutRecord(s, []byte("k"), []byte("v"))},
		"delete": {func(c *sdk.Client) (sdk.Result, error) { return c.Delete(ctx, s, []byte("k")) },
			sdk.DeleteRecord(s, []byte("k"))},
		"run": {func(c *sdk.Client) (sdk.Result, error) {
			return c.Run(ctx, s, func(tx *sdk.Txn) error { tx.Put([]byte("k"), []byte("v")); return nil })
		}, sdk.PutRecord(s, []byte("k"), []byte("v"))},
	} {
		n := uploadedAt(100, committedAt(101))
		r, err := c.verb(dial(t, n))
		if err != nil || r.Position != 100 || r.Outcome.Kind != sdk.KindCommitted {
			t.Errorf("%s: %+v %v", name, r, err)
			continue
		}
		want, err := kvrecord.Encode(c.want)
		must(t, err)
		if recs := n.Records(); len(recs) != 1 || !bytes.Equal(recs[0], want) {
			t.Errorf("%s: sent %d records, not its builder's", name, len(recs))
		}
	}
}

// GO-12: Delete sends one delete of the key, its value empty.
func TestVerbsDeleteSendsAnEmptyValue(t *testing.T) {
	n := uploadedAt(100, committedAt(101))
	_, err := dial(t, n).Delete(context.Background(), s, []byte("k"))
	must(t, err)
	recs := parseAll(t, n.Records())
	if len(recs) != 1 || len(recs[0].Writes) != 1 || !recs[0].Writes[0].Delete ||
		string(recs[0].Writes[0].Key) != "k" || len(recs[0].Writes[0].Value) != 0 {
		t.Fatalf("records %+v", recs)
	}
}

// Client.Stream names the owner's stream with its id.
func TestVerbsStreamNamesTheStream(t *testing.T) {
	if got := dial(t, uploadedAt(100, committedAt(101))).Stream(ownerA, "s"); got != s {
		t.Fatalf("Stream %+v, want %+v", got, s)
	}
}
