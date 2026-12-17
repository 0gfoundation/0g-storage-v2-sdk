package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/object"
)

// asObject reports whether an upload of size bytes to files is stored as an
// object (relayer-design.md §7.4): asked for, or bigger than one piece, the
// largest the layout's chunk size and largest file allow. With no piece
// size that fits, it is a file.
func asObject(ctx context.Context, files transfer.Files, size int64, asked bool) (bool, error) {
	if asked {
		return true, nil
	}
	chunkSize, maxFileSize, err := files.Limits(ctx)
	if err != nil {
		return false, err
	}
	p, err := object.PieceSize(chunkSize, maxFileSize)
	return err == nil && size > p, nil
}

// runObjectUpload stores f, size bytes, as an object on files
// (transfer.UploadObject) and prints its id, by which it is downloaded and
// deleted: an object writes no manifest, so a -manifest given is said to be
// left unwritten. A relayer of another signing domain than -chain-id and
// -payouts is the usage error 2; any other failure exits 1, and running the
// same upload again resumes it. A stored object is then handed to after,
// if any, by its id, whose exit code is the upload's.
func runObjectUpload(ctx context.Context, files transfer.Files, f *os.File, size int64, manifest string, stdout, stderr io.Writer, after afterUpload) int {
	o, err := transfer.UploadObject(ctx, files, f, size, 0)
	if otherDomain(stderr, "upload", err) {
		return 2
	}
	if err != nil {
		fmt.Fprintf(stderr, "client: upload: %v\n", err)
		fmt.Fprint(stderr, hintLine("upload", err))
		return 1
	}
	if manifest != "" {
		fmt.Fprintf(stderr, "client: upload: an object writes no manifest; %s was not written\n", manifest)
	}
	fmt.Fprintf(stdout, "client: upload: object %x stored: size=%d pieces=%d\n", o.ID, o.Size, o.Pieces)
	if after != nil {
		return after(o.ID, true)
	}
	return 0
}

// readObject writes the whole object id to w, its list and each piece read
// from files, every byte checked as a file's are.
func readObject(ctx context.Context, files transfer.FileReader, id []byte, w io.Writer) error {
	o, err := transfer.ObjectByID(ctx, files, id)
	if err != nil {
		return err
	}
	return transfer.ReadObject(ctx, files, o, 0, o.List.Size, w)
}

// runObjectDelete deletes the caller's object id from files
// (transfer.DeleteObject), its list read through lists, the relayer's hot
// reader: every piece, then its list. It prints what it
// deleted and how far the erasure of its files from the storage nodes has
// got, or, run again, the earlier delete. A relayer of another signing
// domain than -chain-id and -payouts is the usage error 2; no object of the
// caller's with that id, or any other failure, exits 1, and a delete that
// failed part way finishes when run again.
func runObjectDelete(ctx context.Context, files transfer.Files, lists transfer.FileReader, id []byte, stdout, stderr io.Writer) int {
	d, err := transfer.DeleteObject(ctx, files, lists, id)
	switch {
	case otherDomain(stderr, "delete", err):
		return 2
	case errors.Is(err, transfer.ErrNoSuchFile):
		fmt.Fprintf(stderr, "client: delete: object 0x%x: no object with this id\n", id)
		return 1
	case err != nil:
		fmt.Fprintf(stderr, "client: delete: %v\n", err)
		fmt.Fprint(stderr, hintLine("delete", err))
		return 1
	}
	fmt.Fprintln(stdout, describeObjectDeletion(id, d))
	return 0
}

// describeObjectDeletion renders an object delete's outcome: its pieces and
// list deleted, or deleted earlier, and their erasure from the storage
// nodes.
func describeObjectDeletion(id []byte, d transfer.ObjectDeletion) string {
	erasing := d.List.Erasing
	for _, p := range d.Pieces {
		erasing += p.Erasing
	}
	what := fmt.Sprintf("deleted (%d pieces and its list)", len(d.Pieces))
	if !d.List.DeletedNow && d.Pieces == nil {
		what = "already deleted at " + d.List.DeletedAt.Format(time.RFC3339)
	}
	return fmt.Sprintf("client: delete: object 0x%x %s; %s", id, what, erasure(erasing))
}
