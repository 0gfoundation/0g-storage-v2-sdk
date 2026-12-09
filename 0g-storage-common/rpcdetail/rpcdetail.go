// Package rpcdetail reads and builds a gRPC status's typed details: the one
// way Go code tells a refusal's reason (storage-unit-design.md §5).
package rpcdetail

import (
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/protoadapt"
)

// Of is the first detail of err's gRPC status that is a T, if any. err may
// wrap the status (fmt.Errorf with %w).
func Of[T proto.Message](err error) (T, bool) {
	var none T
	st, ok := status.FromError(err)
	if !ok {
		return none, false
	}
	for _, d := range st.Details() {
		if m, ok := d.(T); ok {
			return m, true
		}
	}
	return none, false
}

// Status is the status of code and msg carrying d as its one detail; Go's
// fakes of a node build their refusals with it. A d that cannot be packed
// leaves the status without it.
func Status(code codes.Code, msg string, d proto.Message) error {
	st := status.New(code, msg)
	detailed, err := st.WithDetails(protoadapt.MessageV1Of(d))
	if err != nil {
		return st.Err()
	}
	return detailed.Err()
}
