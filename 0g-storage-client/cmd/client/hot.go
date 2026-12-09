package main

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/relayclient"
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

// hotRefused reports a hot download that could not be made, naming why,
// what to do about an account refusal, and the free path, and answers whether err was one. Nothing else is tried in
// its place: the user chose to pay for speed (hot-storage-design.md §11.1).
func hotRefused(stderr io.Writer, err error) bool {
	if !errors.Is(err, relayclient.ErrHotUnavailable) {
		return false
	}
	fmt.Fprintf(stderr, "client: download: %v\n", err)
	fmt.Fprint(stderr, hintLine("download", err))
	fmt.Fprintln(stderr, "client: download: without -hot, the relayer serves the same file free, at its capped rate")
	return true
}
