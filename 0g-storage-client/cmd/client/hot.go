package main

import (
	"context"
	"io"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
)

// readFile writes the whole file with dataHash to w, as files serves it.
func readFile(ctx context.Context, files transfer.FileReader, dataHash []byte, w io.Writer) error {
	f, err := files.Open(ctx, dataHash)
	if err != nil {
		return err
	}
	return f.ReadRange(ctx, 0, f.Size(), w)
}
