package kvlimits

import (
	"testing"

	"google.golang.org/protobuf/proto"

	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
)

// grpcDefaultMaxMessage is gRPC's default receive limit, which the instance
// API's messages stay under so neither end needs to raise it.
const grpcDefaultMaxMessage = 4 << 20

// A-07: the largest messages of the instance API fit gRPC's default.
func TestTheInstanceAPIsLargestMessagesFitGRPCsDefault(t *testing.T) {
	data := &kvinstancev1.CommitPart{Part: &kvinstancev1.CommitPart_Data{Data: make([]byte, MaxPartSize)}}
	if n := proto.Size(data); n >= grpcDefaultMaxMessage {
		t.Errorf("a Commit data part of MaxPartSize is %d bytes", n)
	}
	part := &kvinstancev1.GetPart{Found: true, Version: ^uint64(0), At: ^uint64(0), Size: ^uint64(0), Data: make([]byte, MaxPartSize)}
	if n := proto.Size(part); n >= grpcDefaultMaxMessage {
		t.Errorf("a GetPart of MaxPartSize is %d bytes", n)
	}
	// A scan page: MaxScanLimit keys of the longest size, then inline values
	// up to MaxPartSize in all, plus the one entry that crosses it.
	page := &kvinstancev1.ScanResponse{At: ^uint64(0), Cursor: make([]byte, MaxKeySize)}
	for range MaxScanLimit {
		page.Entries = append(page.Entries, &kvinstancev1.ScanEntry{Key: make([]byte, MaxKeySize), Version: ^uint64(0), Size: ^uint64(0)})
	}
	page.Entries[0].Value = make([]byte, MaxPartSize)
	page.Entries[1].Value = make([]byte, MaxPartSize)
	if n := proto.Size(page); n >= grpcDefaultMaxMessage {
		t.Errorf("the largest scan page is %d bytes", n)
	}
}
