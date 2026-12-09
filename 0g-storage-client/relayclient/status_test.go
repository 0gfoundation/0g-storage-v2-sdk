package relayclient

import (
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/placement"
)

// GRPCStatus rebuilds the layout's Refusal only from the relayer's answer
// naming a layout reason: a hot node's answer, or a reason of the relayer's
// own, carries none. A body naming "OK" is no success: its code stays
// Unknown, so the error never reads as status OK.
func TestGRPCStatusCarriesOnlyTheLayoutsRefusal(t *testing.T) {
	for _, c := range []struct {
		name string
		e    *Error
		code codes.Code
	}{
		{"a hot node's ACCOUNT", &Error{Status: 402, Code: "FailedPrecondition", Reason: "ACCOUNT", AccountReason: "no_funds",
			peer: "hot.example:443"}, codes.FailedPrecondition},
		{"the relayer's CHUNK_MISMATCH", &Error{Status: 400, Code: "InvalidArgument", Reason: "CHUNK_MISMATCH"}, codes.InvalidArgument},
		{"the relayer's RATE_LIMITED", &Error{Status: 429, Code: "ResourceExhausted", Reason: "RATE_LIMITED", Retry: true},
			codes.ResourceExhausted},
	} {
		if r, ok := placement.RefusalOf(c.e); ok {
			t.Errorf("%s: RefusalOf = %v, want none", c.name, r)
		}
		if got := status.Code(c.e); got != c.code {
			t.Errorf("%s: code %v, want %v", c.name, got, c.code)
		}
	}
	if got := status.Code(&Error{Status: 500, Code: "OK", Message: "odd"}); got != codes.Unknown {
		t.Errorf(`a body naming "OK": code %v, want Unknown`, got)
	}
}
