package sdk_test

import (
	"testing"

	"google.golang.org/grpc"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/kvexample"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk/sdktest"
)

// Q-18: the contract suite runs against the Rust instance alone — kvtest's
// example, the real engine and kvserver over the Rust fakes — each case on
// an instance of its own.
func TestContractAgainstTheRustInstance(t *testing.T) {
	sdktest.Run(t, func(t *testing.T) grpc.ClientConnInterface { return kvexample.Start(t).Conn() })
}
