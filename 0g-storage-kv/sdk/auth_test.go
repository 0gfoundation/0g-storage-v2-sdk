package sdk_test

import (
	"testing"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvauth"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/fakenode"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

// within5s fails unless issuedAt is within 5 s of now.
func within5s(t *testing.T, issuedAt uint64) {
	t.Helper()
	if d := time.Now().Unix() - int64(issuedAt); d < -5 || d > 5 {
		t.Fatalf("issued_at %d is %d s from now", issuedAt, d)
	}
}

// GO-06, its signing half: readAuth and ownerAuth recover to the client's
// key under its domain, and not under another.
func TestAuthRecovers(t *testing.T) {
	c := dial(t, &fakenode.Node{})
	ra, err := c.ReadAuth("Get", s.ID, kvauth.GetArgs([]byte("k")), 7)
	must(t, err)
	within5s(t, ra.GetIssuedAt())
	read := kvauth.Read{Method: "Get", Stream: s.ID, ArgsHash: kvauth.GetArgs([]byte("k")), At: 7, IssuedAt: ra.GetIssuedAt()}
	if got, err := kvauth.RecoverRead(kvauth.Testnet(), read, ra.GetSignature()); err != nil || got != addr10 {
		t.Fatalf("read auth recovers to %v, %v; want %v", got, err, addr10)
	}

	oa, err := c.OwnerAuth("Status", ownerA, kvauth.StatusArgs())
	must(t, err)
	within5s(t, oa.GetIssuedAt())
	owner := kvauth.Owner{Method: "Status", Owner: ownerA, ArgsHash: kvauth.StatusArgs(), IssuedAt: oa.GetIssuedAt()}
	if got, err := kvauth.RecoverOwner(kvauth.Testnet(), owner, oa.GetSignature()); err != nil || got != addr10 {
		t.Fatalf("owner auth recovers to %v, %v; want %v", got, err, addr10)
	}

	other := dialWith(t, &fakenode.Node{}, sdk.Options{Insecure: true, Domain: kvauth.Domain{ChainID: 1}})
	ra, err = other.ReadAuth("Get", s.ID, kvauth.GetArgs([]byte("k")), 7)
	must(t, err)
	read.IssuedAt = ra.GetIssuedAt()
	if got, err := kvauth.RecoverRead(kvauth.Testnet(), read, ra.GetSignature()); err == nil && got == addr10 {
		t.Fatal("an auth under chain 1 recovers to the signer under the testnet domain")
	}
	oa, err = other.OwnerAuth("Status", ownerA, kvauth.StatusArgs())
	must(t, err)
	owner.IssuedAt = oa.GetIssuedAt()
	if got, err := kvauth.RecoverOwner(kvauth.Testnet(), owner, oa.GetSignature()); err == nil && got == addr10 {
		t.Fatal("an owner auth under chain 1 recovers to the signer under the testnet domain")
	}
}
