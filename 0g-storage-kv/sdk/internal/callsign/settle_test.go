package callsign

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/placement"
	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
)

func testSigner(t *testing.T) *Signer {
	t.Helper()
	k, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(k, relayauth.Testnet(), common.HexToAddress("0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// §4.3, §10: Settle reads what a refusal's entries say: the domain is
// compared by its chain and address bytes, whatever their case; an entry
// it cannot read names a mismatch, never passes; and an expiry without a
// date is returned.
func TestSettleReadsTheRefusalEntries(t *testing.T) {
	s := testSigner(t)
	a, err := s.Sign(context.Background(), kvinstancev1.Instance_Status_FullMethodName, &kvinstancev1.StatusRequest{})
	if err != nil {
		t.Fatal(err)
	}
	unauth := status.Error(codes.Unauthenticated, "unauthenticated")
	a.trailer = metadata.Pairs("x-0g-domain", "16602:"+strings.ToLower(relayauth.TestnetStoragePayouts))
	if again, out := s.Settle(a, unauth); again || out != unauth {
		t.Fatalf("the same domain in lower case: %v, %v", again, out)
	}
	var d *DomainMismatchError
	a.trailer = metadata.Pairs("x-0g-domain", "garbage")
	if _, out := s.Settle(a, unauth); !errors.As(out, &d) || d.Got != "garbage" || status.Code(out) != codes.Unauthenticated {
		t.Fatalf("an unreadable domain: %v", out)
	}
	var m *InstanceMismatchError
	a.trailer = nil
	mismatch := placement.Refuse(codes.Unauthenticated, layoutv1.RefusalReason_REFUSAL_REASON_AUTHORIZATION_MISMATCH, "signed for another instance; see x-0g-instance")
	if _, out := s.Settle(a, mismatch); !errors.As(out, &m) || m.Got != (common.Address{}) || !strings.Contains(out.Error(), "names no address") {
		t.Fatalf("a mismatch naming no instance: %v", out)
	}
	expired := placement.Refuse(codes.Unauthenticated, layoutv1.RefusalReason_REFUSAL_REASON_AUTHORIZATION_EXPIRED, "signature expired; correct the clock from date")
	if again, out := s.Settle(a, expired); again || out != expired {
		t.Fatalf("an expiry without date: %v, %v", again, out)
	}
	denied := status.Error(codes.PermissionDenied, "key level read does not allow DropStream; it needs own")
	a.trailer = metadata.Pairs("x-0g-domain", "garbage")
	if again, out := s.Settle(a, denied); again || out != denied {
		t.Fatalf("a level refusal: %v, %v", again, out)
	}
}
