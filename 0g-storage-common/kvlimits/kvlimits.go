// Package kvlimits is the instance API's wire limits (kvinstance.v1): bounds
// the SDK keeps and the instance enforces, so that every message stays under
// gRPC's default 4 MiB; and the record format version a commit declares.
// The record format's own limits are the instance's
// (transactional-kv-design.md §13).
package kvlimits

const (
	// MaxPartSize is the most value bytes one Commit data part or Get part
	// carries; a scan page's keys and inline values stop at about as much.
	MaxPartSize = 1 << 20
	// MaxScanLimit is the most keys one scan page returns.
	MaxScanLimit = 1000
	// MaxKeySize is the longest key the API takes or returns (the record
	// format's longest, kvrecord::MAX_KEY_SIZE): a Get's, a write's, a
	// scan page's and its cursor.
	MaxKeySize = 1024
	// RecordVersion is the record format version a commit declares, the only
	// one a layout accepts (kvrecord::VERSION_1, held to it by limits.json's
	// kv_record_version).
	RecordVersion uint32 = 1
)
