// Package layout defines the shared data model for 0G Storage v2 layout
// and provides the CorfuDB-faithful placement projection.
package layout

import (
	"encoding/binary"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
)

// NodeRef identifies a storage node by its provider ID and network endpoint.
//
// OperatorAddress is the node operator's on-chain identity as an EIP-55
// checksummed hex address, carried on the client read path (populated from
// the layout service's GetLayout response) so a secure client can verify each
// node's TLS cert binding before dialing it. It is omitted (empty) everywhere
// the operator is not known — the layout service's own config-loaded layout
// never sets it (GetLayout resolves operators separately via the chain), and
// insecure mode leaves it empty — hence the omitempty tag keeps persisted
// snapshots byte-for-byte unchanged.
type NodeRef struct {
	ProviderID      uint64 `json:"provider_id"`
	Endpoint        string `json:"endpoint"`
	OperatorAddress string `json:"operator_address,omitempty"`
}

// Segment describes the placement configuration for positions starting at StartPos.
// Stripes is an ordered list of replication groups; each inner slice holds exactly R NodeRefs.
type Segment struct {
	StartPos uint64      `json:"start_pos"`
	Stripes  [][]NodeRef `json:"stripes"`
}

// Layout is the full placement layout for a single epoch.
// Segments must be ordered by StartPos, and a well-formed Layout always contains
// a Segment with StartPos == 0.
type Layout struct {
	Epoch     uint64    `json:"epoch"`
	R         int       `json:"r"`
	ChunkSize int64     `json:"chunk_size"`
	Segments  []Segment `json:"segments"`
}

// Project maps a logical position to its stripe index and the R nodes that hold it.
//
// Algorithm (CorfuDB-faithful):
//  1. Select the segment with the greatest StartPos ≤ pos.
//     (Segments are ordered by StartPos; a well-formed Layout has one at StartPos==0.)
//  2. stripeIdx = pos % len(segment.Stripes)
//  3. Return stripeIdx and a COPY of segment.Stripes[stripeIdx] (so a caller
//     mutating the result cannot corrupt the Layout's internal stripe slice).
//
// Malformed-input behaviour:
//   - If no segment has StartPos ≤ pos (impossible for a well-formed Layout because
//     StartPos==0 always satisfies this), Project panics with a descriptive message.
//   - If the selected segment has zero stripes, Project panics (division by zero would
//     otherwise occur). Both cases indicate a programmer error in constructing the Layout.
func (l *Layout) Project(pos uint64) (stripeIdx int, nodes []NodeRef) {
	// Walk segments in order and keep the last one whose StartPos ≤ pos.
	// Segments are ordered by StartPos ascending, so we can iterate linearly.
	idx := -1
	for i, seg := range l.Segments {
		if seg.StartPos <= pos {
			idx = i
		} else {
			break
		}
	}
	if idx < 0 {
		panic("layout.Project: no segment with StartPos ≤ pos; Layout is malformed")
	}
	seg := l.Segments[idx]
	if len(seg.Stripes) == 0 {
		panic("layout.Project: selected segment has zero stripes; Layout is malformed")
	}
	stripeIdx = int(pos % uint64(len(seg.Stripes)))
	// Copy the stripe so callers cannot mutate the Layout's internal slice —
	// Project is on the shared read path for the node/SDK.
	stripe := seg.Stripes[stripeIdx]
	nodes = make([]NodeRef, len(stripe))
	copy(nodes, stripe)
	return stripeIdx, nodes
}

// MaxChunkSize is the largest chunk_size a layout may be configured with. A
// chunk travels as ONE gRPC message — the Write request to a node, the Read
// response from it, and the state transfer's copies through the layout — so
// the message size every peer must accept derives from it: MaxMessageSize is
// the chunk plus framing headroom, and the node server, the client's node
// dials and the layout's node dials all set it. The layout refuses a
// chunk_size above MaxChunkSize at boot, where the cause can be named,
// instead of every write failing at a node's transport with a bare
// ResourceExhausted.
const (
	MaxChunkSize   = 4 << 20
	MaxMessageSize = MaxChunkSize + 64<<10
)

// MaxLabelSize is the longest label an upload may carry. A label is opaque
// bytes an application files its uploads under: it joins the dedup key, so
// one owner may hold the same content once per label, and the Upload and
// Delete statements sign it. Empty is no label.
const MaxLabelSize = 32

// MaxChunksPerFile is the most chunks a file may have. Each of a file's lists
// travels as ONE message: its positions (CompleteUpload to the layout, the
// layout's GetEntryStates probe of each holder), its chunk hashes (SubmitUpload;
// leaves back from the probe), both in GetFile, and in GetFileByHash the chunk
// hashes once beside the positions of up to MaxCopiesPerLookup copies. That last
// is the widest: a datahash.Size hash plus MaxCopiesPerLookup positions, each a
// varint of at most binary.MaxVarintLen64 bytes, per chunk. The lists get the
// budget a chunk gets, so MaxMessageSize's headroom covers each message's other
// fields. It bounds the largest file a layout may admit: the layout refuses a
// max_file_size of more chunks than this at boot, and the client a larger file
// before hashing it, instead of an upload failing at the transport with a bare
// ResourceExhausted.
const MaxChunksPerFile = MaxChunkSize / (datahash.Size + MaxCopiesPerLookup*binary.MaxVarintLen64)

// MaxCopiesPerLookup is how many AVAILABLE copies of a data hash one
// GetFileByHash response lists: enough to fall back across when a copy cannot
// be read, few enough that the response stays one message — every listed
// copy's positions travel in it, beside the file's chunk hashes.
const MaxCopiesPerLookup = 4

// MaxTicketsPerCopy is how many read tickets one copy carries in a lookup:
// its reservation's range first, then its runs' in position order; a copy
// with more ranges is read further through GetReadTickets
// (private-reads-design.md §10.3). 4 copies × 32 tickets × about 150 bytes
// is about 19 KB, within MaxMessageSize's headroom over the chunk hashes and
// positions MaxChunksPerFile is sized for. It also bounds a GetReadTickets
// answer.
const MaxTicketsPerCopy = 32

// MaxPublicCandidates is how many public or object-publish copies one hot
// download tries, the reader's own account's first, then the oldest, before
// it answers (private-reads-design.md §4.3).
const MaxPublicCandidates = 32

// MaxFilesAvailable is how many data hashes one FilesAvailable call names
// (hot-storage-design.md §7.4): a hot node revalidates its cache in batches
// of it, each one query at the layout and a few dozen kilobytes each way.
const MaxFilesAvailable = 1000

// MaxGrantsPerPage is how many upload grants one ListUploadGrants page holds:
// an owner's grants are listed by grantee then label, a page at a time.
const MaxGrantsPerPage = 1000
