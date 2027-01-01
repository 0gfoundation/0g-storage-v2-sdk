package main

import (
	"strings"
	"testing"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
)

// Each listed file ends with its visibility: object (published as an
// object list) or public, each with who pays for its downloads, an account's
// id or its readers; or private.
func TestDescribeListingVisibility(t *testing.T) {
	at := time.Unix(1_790_000_000, 0).UTC()
	l := transfer.Listing{Files: []transfer.ListedFile{
		{FileID: 3, DataHash: make([]byte, 32), FileSize: 1, AvailableAt: at, Public: true, Object: true, PaidBy: "acct-1"},
		{FileID: 2, DataHash: make([]byte, 32), FileSize: 1, AvailableAt: at, Public: true},
		{FileID: 1, DataHash: make([]byte, 32), FileSize: 1, AvailableAt: at},
	}}
	got := strings.Split(strings.TrimSuffix(describeListing(l), "\n"), "\n")
	for i, want := range []string{"visibility=object paidBy=acct-1", "visibility=public paidBy=readers", "visibility=private"} {
		if !strings.HasSuffix(got[i], " "+want) {
			t.Errorf("line %d = %q; want it to end with %q", i, got[i], want)
		}
	}
}
