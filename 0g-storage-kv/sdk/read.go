package sdk

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvauth"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvlimits"
	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
)

// ReadOptions pick the position a read is answered at.
type ReadOptions struct {
	At uint64 // 0: the stream's applied position
}

// Value is a key's value at a position. Version is the position of the
// record that wrote it; Applied is the position the node answered at.
type Value struct {
	Found            bool
	Version, Applied uint64
	Value            []byte // nil when not found
}

// Get reads key from s, signed as a ZgKvRead. The node streams the value in
// parts; the first names the metadata and the size the parts must add up
// to exactly, else ErrShortValue. A key outside 1–kvlimits.MaxKeySize
// bytes, which the node refuses, is refused before any call.
func (c *Client) Get(ctx context.Context, s Stream, key []byte, opts ReadOptions) (Value, error) {
	if len(key) == 0 || len(key) > kvlimits.MaxKeySize {
		return Value{}, fmt.Errorf("kv: a %d-byte key, outside 1–%d", len(key), kvlimits.MaxKeySize)
	}
	auth, err := c.readAuth("Get", s.ID, kvauth.GetArgs(key), opts.At)
	if err != nil {
		return Value{}, err
	}
	st, err := c.node.Get(ctx, &kvinstancev1.GetRequest{Stream: s.ID[:], Key: key, At: opts.At, Auth: auth})
	if err != nil {
		return Value{}, err
	}
	first, err := st.Recv()
	if errors.Is(err, io.EOF) {
		return Value{}, errors.New("kv: the node answered a Get with no part")
	}
	if err != nil {
		return Value{}, err
	}
	size := first.GetSize()
	if size > kvlimits.MaxRecord { // no value outgrows the record holding it
		return Value{}, fmt.Errorf("%w: size %d exceeds a record", ErrShortValue, size)
	}
	v := Value{Found: first.GetFound(), Version: first.GetVersion(), Applied: first.GetApplied()}
	data := make([]byte, 0, size)
	for part := first; ; {
		if uint64(len(data))+uint64(len(part.GetData())) > size {
			return Value{}, ErrShortValue
		}
		data = append(data, part.GetData()...)
		if part, err = st.Recv(); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return Value{}, err
		}
	}
	if uint64(len(data)) != size {
		return Value{}, ErrShortValue
	}
	if v.Found {
		v.Value = data
	}
	return v, nil
}
