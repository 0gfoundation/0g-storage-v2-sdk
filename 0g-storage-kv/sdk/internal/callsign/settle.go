package callsign

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/ethereum/go-ethereum/common"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/placement"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// InstanceMismatchError is a call refused AUTHORIZATION_MISMATCH: it was
// signed for Want, the operator address the client was given, and the
// instance is Got, from the answer's x-0g-instance (zero when it named
// none). The client was given the wrong address; it never sends again.
type InstanceMismatchError struct {
	Want, Got common.Address
	Err       error
}

func (e *InstanceMismatchError) Error() string {
	got := "names no address"
	if e.Got != (common.Address{}) {
		got = "is " + e.Got.Hex()
	}
	return fmt.Sprintf("kv: the client signs for the instance %s, but the instance %s: give the client the operator address Status answers", e.Want.Hex(), got)
}

func (e *InstanceMismatchError) Unwrap() error { return e.Err }

// DomainMismatchError is an UNAUTHENTICATED refusal from an instance that
// verifies under Got, the answer's x-0g-domain, while the client signs
// under Want, each as <chain id>:<StoragePayouts>. The client's domain is
// set wrong; it never takes the instance's.
type DomainMismatchError struct {
	Want, Got string
	Err       error
}

func (e *DomainMismatchError) Error() string {
	return fmt.Sprintf("kv: the client signs under the domain %s, but the instance verifies under %s", e.Want, e.Got)
}

func (e *DomainMismatchError) Unwrap() error { return e.Err }

// Settle reads an attempt's outcome, err. again says to sign and send the
// call once more: an AUTHORIZATION_EXPIRED whose date, as the skew it now
// sets, moves signedAt (§4.4). Otherwise out is what the call returns: an
// *InstanceMismatchError, a *DomainMismatchError, or err as it came. A
// caller sends again at most once.
func (s *Signer) Settle(a *Attempt, err error) (again bool, out error) {
	md := metadata.Join(a.header, a.trailer)
	if status.Code(err) != codes.Unauthenticated {
		return false, err
	}
	r, _ := placement.RefusalOf(err)
	switch r.GetReason() {
	case layoutv1.RefusalReason_REFUSAL_REASON_AUTHORIZATION_EXPIRED:
		date, derr := http.ParseTime(first(md, "date"))
		if derr != nil {
			return false, err
		}
		s.correct(date)
		return s.signedAt() != a.signedAt, err
	case layoutv1.RefusalReason_REFUSAL_REASON_AUTHORIZATION_MISMATCH:
		var got common.Address
		if v := first(md, EntryInstance); common.IsHexAddress(v) && strings.HasPrefix(v, "0x") {
			got = common.HexToAddress(v)
		}
		return false, &InstanceMismatchError{Want: s.instance, Got: got, Err: err}
	}
	if d := first(md, EntryDomain); d != "" && !s.isDomain(d) {
		return false, &DomainMismatchError{Want: s.domainString(), Got: d, Err: err}
	}
	return false, err
}

func first(md metadata.MD, key string) string {
	if v := md.Get(key); len(v) > 0 {
		return v[0]
	}
	return ""
}

// domainString is the signer's domain as <chain id>:<StoragePayouts>.
func (s *Signer) domainString() string {
	return strconv.FormatUint(s.domain.ChainID, 10) + ":" + s.domain.VerifyingContract.Hex()
}

// isDomain says whether d, <chain id>:<StoragePayouts>, is the signer's
// domain, the address compared as bytes.
func (s *Signer) isDomain(d string) bool {
	chain, addr, ok := strings.Cut(d, ":")
	id, err := strconv.ParseUint(chain, 10, 64)
	return ok && err == nil && id == s.domain.ChainID && strings.HasPrefix(addr, "0x") &&
		common.IsHexAddress(addr) && common.HexToAddress(addr) == s.domain.VerifyingContract
}
