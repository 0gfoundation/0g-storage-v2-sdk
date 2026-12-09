package main

import (
	"bytes"
	"encoding/hex"
	"testing"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
)

// The outcome line: deleted now or earlier, and the erasure's progress, a
// lone chunk in the singular.
func TestDescribeDeletion(t *testing.T) {
	hash := bytes.Repeat([]byte{0x5b}, 32)
	at := time.Date(2026, 11, 4, 10, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		d    transfer.Deletion
		want string
	}{
		{transfer.Deletion{FileID: 4109, DeletedAt: at, DeletedNow: true, Erasing: 3}, "deleted (file 4109); erasing 3 chunks from the storage nodes"},
		{transfer.Deletion{FileID: 4109, DeletedAt: at, Erasing: 1}, "already deleted at 2026-11-04T10:00:00Z (file 4109); erasing 1 chunk from the storage nodes"},
		{transfer.Deletion{FileID: 4109, DeletedAt: at}, "already deleted at 2026-11-04T10:00:00Z (file 4109); erased from every node"},
	} {
		if got, want := describeDeletion(hash, c.d), "client: delete: 0x"+hex.EncodeToString(hash)+" "+c.want; got != want {
			t.Errorf("describeDeletion(%+v) = %q, want %q", c.d, got, want)
		}
	}
}
