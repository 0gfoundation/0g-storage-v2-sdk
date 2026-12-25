// Package kvlimits holds the KV record format's constants (K1) and the KV
// node API's wire limits (kvinstance.v1). Go and Rust share them; limits.json
// holds the two to each other.
package kvlimits

import "math"

// The K1 record header: magic, version, flags, nonce, stream, snapshot and
// the three entry counts, big-endian with no padding.
const (
	// Magic opens every record.
	Magic = "ZGKV"
	// Version is the only record format version a node replays.
	Version uint16 = 1
	// HeaderSize is the header's length in bytes.
	HeaderSize = 76
	// StablePrefix is the header's first bytes (magic through stream), whose
	// layout every version keeps, so a node can always tell which stream a
	// record names.
	StablePrefix = 56
)

// The K1 record's bounds.
const (
	// MinRecord is the shortest record of every version: a bare header.
	MinRecord = HeaderSize
	// MaxRecord is the longest record of every version, in bytes.
	MaxRecord = 64 << 20
	// MaxEntries bounds n_reads + n_writes + n_ops.
	MaxEntries = 65536
	// MaxKeySize is the longest key (keys are 1–MaxKeySize bytes): a
	// record's, and a Get's, a scan page's and its cursor.
	MaxKeySize = 1024
	// MaxNameSize is the longest stream name (names are 1–MaxNameSize bytes).
	MaxNameSize = 256
	// Blind is the snapshot of a blind write, which never conflicts.
	Blind uint64 = math.MaxUint64
	// WholeRecord is the entry index of an error no single entry causes.
	WholeRecord uint32 = 0xFFFFFFFF
)

// Write kinds.
const (
	WritePut    uint8 = 1
	WriteDelete uint8 = 2
)

// Op codes.
const (
	OpCreate    uint8 = 1
	OpGrant     uint8 = 2
	OpRevoke    uint8 = 3
	OpSetPublic uint8 = 4
	OpDrop      uint8 = 5
)

// Rights, a bit set.
const (
	RightRead  uint8 = 1
	RightWrite uint8 = 2
	RightAdmin uint8 = 4
)

// The node API's wire limits, which keep every message under gRPC's default
// 4 MiB.
const (
	// MaxPartSize is the most value bytes one Write data part or Get part
	// carries; a scan page's keys and inline values stop at about as much.
	MaxPartSize = 1 << 20
	// MaxScanLimit is the most keys one scan page returns.
	MaxScanLimit = 1000
)
