package rpcdetail_test

import (
	"errors"
	"fmt"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	storagev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/storagev1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/rpcdetail"
)

var wrongEpoch = &storagev1.Refusal{Reason: storagev1.RefusalReason_REFUSAL_REASON_WRONG_EPOCH, CurrentEpoch: 7}

// NR-03: a detail Status packs is read back by Of, from the status or from an
// error wrapping it.
func TestStatusThenOfGivesBackTheDetail(t *testing.T) {
	err := rpcdetail.Status(codes.FailedPrecondition, "unit: wrong epoch", wrongEpoch)
	if st := status.Convert(err); st.Code() != codes.FailedPrecondition || st.Message() != "unit: wrong epoch" {
		t.Fatalf("Status = %v, want FailedPrecondition \"unit: wrong epoch\"", err)
	}
	for _, e := range []error{err, fmt.Errorf("write pos 3: %w", err)} {
		got, ok := rpcdetail.Of[*storagev1.Refusal](e)
		if !ok || !proto.Equal(got, wrongEpoch) {
			t.Errorf("Of(%v) = %v, %v; want %v", e, got, ok, wrongEpoch)
		}
	}
}

// NR-03: Of finds none where there is no detail of its type.
func TestOfFindsNoneWithoutTheDetail(t *testing.T) {
	for name, err := range map[string]error{
		"nil":            nil,
		"not a status":   errors.New("plain"),
		"no details":     status.Error(codes.ResourceExhausted, "overloaded"),
		"another detail": rpcdetail.Status(codes.Internal, "other", &storagev1.ReadRequest{Position: 3}),
	} {
		if got, ok := rpcdetail.Of[*storagev1.Refusal](err); ok || got != nil {
			t.Errorf("%s: Of = %v, %v; want none", name, got, ok)
		}
	}
}

// The first detail of the type is the one read.
func TestOfReadsTheFirstDetailOfItsType(t *testing.T) {
	st, err := status.New(codes.FailedPrecondition, "refused").WithDetails(
		&storagev1.ReadRequest{Position: 3}, wrongEpoch, &storagev1.Refusal{CurrentEpoch: 8})
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := rpcdetail.Of[*storagev1.Refusal](st.Err()); !ok || !proto.Equal(got, wrongEpoch) {
		t.Errorf("Of = %v, %v; want %v", got, ok, wrongEpoch)
	}
}
