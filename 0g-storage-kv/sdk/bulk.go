package sdk

import (
	"context"
	"errors"
)

// BulkLoad writes the pairs next yields to stream as blind transactions of
// at most batch writes each, and returns the last one's commit. A blind
// write reads nothing, so no other transaction can make it abort; a REFUSED
// or unknown outcome stops the load, with the batches before it committed.
func (c *Client) BulkLoad(ctx context.Context, stream [16]byte, next func() (key, value []byte, ok bool), batch int) (uint64, error) {
	if batch <= 0 {
		return 0, errors.New("kv: a bulk load needs a batch of at least one write")
	}
	var last uint64
	for {
		t, err := c.Begin(ctx)
		if err != nil {
			return last, err
		}
		n := 0
		for ; n < batch; n++ {
			key, value, ok := next()
			if !ok {
				break
			}
			t.Put(stream, key, value)
		}
		if n == 0 {
			return last, nil
		}
		committed, err := t.Commit(ctx)
		if err != nil {
			return last, err
		}
		last = committed
		if n < batch {
			return last, nil
		}
	}
}
