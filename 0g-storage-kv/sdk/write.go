package sdk

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/ethereum/go-ethereum/common"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvkeys"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvlimits"
	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
)

// send uploads record as a zg-kv file of owner and answers its position:
// verdict is the node's pre-check refusal, conflict its pre-check conflict
// (nothing uploaded either way). An err means the record's fate is
// unknown, since it may have been uploaded: the caller never re-sends it.
// With an Uploader the record is the caller's own upload, with no
// pre-check (K7), at position file id − 1 (K3); an uploader error is
// returned unchanged.
func (c *Client) send(ctx context.Context, owner AccountID, record []byte) (position uint64, verdict *Refused, conflict bool, err error) {
	if c.uploader != nil {
		id, err := c.uploader.UploadLabelled(ctx, owner.String(), []byte(kvkeys.Label), bytes.NewReader(record), int64(len(record)))
		if err != nil {
			return 0, nil, false, err
		}
		return id - 1, nil, false, nil
	}
	h, err := c.header(owner, record)
	if err != nil {
		return 0, nil, false, err
	}
	r, err := c.write(ctx, h, record)
	if err != nil {
		return 0, nil, false, fmt.Errorf("kv: write: %w", err)
	}
	switch r.GetVerdict() {
	case kvinstancev1.WriteVerdict_WRITE_VERDICT_UPLOADED:
		return r.GetPosition(), nil, false, nil
	case kvinstancev1.WriteVerdict_WRITE_VERDICT_CONFLICT:
		return 0, nil, true, nil
	case kvinstancev1.WriteVerdict_WRITE_VERDICT_REFUSED:
		return 0, &Refused{Kind: KindRefused}, false, nil
	case kvinstancev1.WriteVerdict_WRITE_VERDICT_INVALID:
		reason, err := reasonOf(r.GetReason())
		if err != nil {
			return 0, nil, false, err
		}
		if reason == 0 {
			return 0, nil, false, errors.New("kv: the node answered an INVALID write with no reason")
		}
		return 0, &Refused{Kind: precheckKind(reason), Reason: reason, EntryIndex: r.GetEntryIndex()}, false, nil
	default:
		return 0, nil, false, fmt.Errorf("kv: the node answered write verdict %v", r.GetVerdict())
	}
}

// precheckKind is the kind replay would store for a record the pre-check
// found invalid for reason (K5): a missing right is denied, the rest
// invalid.
func precheckKind(reason Reason) Kind {
	if reason >= ReasonNotOwner {
		return KindDenied
	}
	return KindInvalid
}

// header is record's Write header: the relayer's Upload statement of a
// zg-kv file of owner, over the record's data hash at the node's chunk
// size, signed now. It always names the owner, the writer's own account
// included, so the node recovers one statement form.
func (c *Client) header(owner AccountID, record []byte) (*kvinstancev1.WriteHeader, error) {
	h, err := datahash.Compute(bytes.NewReader(record), int64(len(record)), int64(c.chunkSize))
	if err != nil {
		return nil, err
	}
	st := relayauth.Statement{
		Kind:     relayauth.Upload,
		Owner:    owner.String(),
		Label:    []byte(kvkeys.Label),
		DataHash: common.Hash(h.DataHash),
		FileSize: uint64(len(record)),
		SignedAt: uint64(time.Now().Unix()),
	}
	sig, err := relayauth.Sign(relayauth.Domain(c.domain), st, c.key)
	if err != nil {
		return nil, err
	}
	return &kvinstancev1.WriteHeader{Owner: owner[:], DataHash: h.DataHash[:], Size: st.FileSize, SignedAt: st.SignedAt, Signature: sig}, nil
}

// write streams h, then record in parts of at most kvlimits.MaxPartSize,
// and answers the node's reply.
func (c *Client) write(ctx context.Context, h *kvinstancev1.WriteHeader, record []byte) (*kvinstancev1.WriteReply, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	st, err := c.node.Write(ctx)
	if err != nil {
		return nil, err
	}
	err = st.Send(&kvinstancev1.WritePart{Part: &kvinstancev1.WritePart_Header{Header: h}})
	for off := 0; err == nil && off < len(record); off += kvlimits.MaxPartSize {
		part := record[off:min(off+kvlimits.MaxPartSize, len(record))]
		err = st.Send(&kvinstancev1.WritePart{Part: &kvinstancev1.WritePart_Data{Data: part}})
	}
	// io.EOF: the node ended the call, and CloseAndRecv has its status.
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return st.CloseAndRecv()
}
