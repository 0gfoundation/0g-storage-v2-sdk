package transfer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/object"
)

// Object is an object UploadObject stored: its id, the data hash of its
// piece list, by which it is read and deleted; its size; and how many pieces
// hold it.
type Object struct {
	ID     []byte
	Size   int64
	Pieces int
}

// UploadObject stores size bytes of r on files as an object
// (relayer-design.md §7.4): ordinary files, its pieces, and one more, its
// piece list, which names them. Each piece is pieceSize bytes of r but the
// last, then its trailer. pieceSize 0 is the largest the layout takes,
// object.PieceSize of files' limits (4 GiB at 1 MiB chunks); a smaller one
// must be the chunk size times a power of two.
//
// One pass hashes every piece and builds the list, so the object id is known
// before any byte is sent: r must yield exactly size bytes. The list is
// uploaded first, then each piece, one at a time, its range of r read again.
// A piece whose bytes no longer hash to the list's data hash, its range of r
// changed since the hashing pass, fails the object naming it (ErrChanged)
// before that piece is submitted or billed, as does r holding more than size
// bytes by the last piece. Through a relayer, the list and each piece carry
// their own Upload statement.
//
// An interrupted upload resumes by running it again: the list and the pieces
// stored dedup, and a pending piece resumes. Until every piece is stored, a
// download fails naming the first missing one.
func UploadObject(ctx context.Context, files Files, r io.ReaderAt, size, pieceSize int64) (Object, error) {
	chunkSize, maxFileSize, err := files.Limits(ctx)
	if err != nil {
		return Object{}, fmt.Errorf("transfer: upload object: %w", err)
	}
	largest, err := object.PieceSize(chunkSize, maxFileSize)
	if err != nil {
		return Object{}, fmt.Errorf("transfer: upload object: %w", err)
	}
	switch {
	case pieceSize == 0:
		pieceSize = largest
	case pieceSize > largest:
		return Object{}, fmt.Errorf("transfer: upload object: a %d-byte piece is larger than the largest the layout takes, %d bytes", pieceSize, largest)
	}
	// The list is a file too: a layout whose largest file cannot hold it
	// would store the pieces and never their names. A piece size the format
	// refuses, or more pieces than it allows, Compute refuses below.
	if pieceSize > 0 {
		n := size/pieceSize + min(size%pieceSize, 1)
		if list := object.HeaderSize + n*datahash.Size; n <= object.MaxPieces && list > maxFileSize {
			return Object{}, fmt.Errorf("transfer: upload object: its list of %d pieces is %d bytes, more than the largest file the layout takes, %d bytes", n, list, maxFileSize)
		}
	}
	// One byte past size is read too: an object that grew since its size was
	// taken is refused, as an upload refuses a file that grew.
	res, err := object.Compute(io.NewSectionReader(r, 0, size+1), size, chunkSize, pieceSize)
	if err != nil {
		return Object{}, fmt.Errorf("transfer: upload object: hash: %w", err)
	}
	list := res.List.Encode()
	if err := files.Upload(ctx, bytes.NewReader(list), int64(len(list)), res.ID[:]); err != nil {
		return Object{}, fmt.Errorf("transfer: upload object %x: its list: %w", res.ID, err)
	}
	n := len(res.List.Pieces)
	for i := range n {
		// The pieces hold the object's first size bytes, whatever follows: a
		// source that grew is refused here, the last moment before nothing
		// more is billed.
		if i == n-1 {
			if k, _ := r.ReadAt(make([]byte, 1), size); k > 0 {
				return Object{}, fmt.Errorf("transfer: upload object %x: piece %d of %d: %w: the object holds more than the %d bytes hashed", res.ID, i, n, ErrChanged, size)
			}
		}
		piece := res.List.Piece(r, i)
		if err := files.Upload(ctx, piece, piece.Size(), res.List.Pieces[i][:]); err != nil {
			return Object{}, fmt.Errorf("transfer: upload object %x: piece %d of %d: %w", res.ID, i, n, err)
		}
	}
	return Object{ID: res.ID[:], Size: size, Pieces: n}, nil
}

// ObjectInfo is a stored object, its piece list read and checked: what its
// ranges are read from.
type ObjectInfo struct {
	ID   []byte
	List object.List
}

// ErrPieceMissing is an object read meeting a piece that is not stored, or
// not readable: the object's upload has not finished, its delete has begun,
// or the key or grant read with may not read the piece. Index is the first
// piece of the range read that is missing, of Pieces.
type ErrPieceMissing struct {
	ObjectID, DataHash []byte
	Index, Pieces      int
	err                error // the piece's lookup
}

func (e ErrPieceMissing) Error() string {
	return fmt.Sprintf("transfer: object %x: piece %d of %d (%x) is not stored: the object's upload has not finished, it is being deleted, or it is not readable with this key or grant",
		e.ObjectID, e.Index, e.Pieces, e.DataHash)
}

func (e ErrPieceMissing) Unwrap() error { return e.err }

// PieceOpener is a FileReader that opens an object's pieces with the
// object's list, its stored bytes, which a hot ticket for a piece carries
// so that the object's grant or publish opens it (private-reads-design.md
// §6.3). ReadObject opens pieces through it when its reader is one.
type PieceOpener interface {
	OpenPiece(ctx context.Context, list, dataHash []byte) (File, error)
}

// ObjectByID reads the piece list of the object id, the list's data hash,
// from files and checks it: a file larger than any list is refused before it
// is read, and one that is not a list once it is, both object.ErrNotObject.
// No such file is ErrNoSuchFile. The list is read whole, as any range of a
// file is: verified.
func ObjectByID(ctx context.Context, files FileReader, id []byte) (ObjectInfo, error) {
	f, err := files.Open(ctx, id)
	if err != nil {
		return ObjectInfo{}, fmt.Errorf("transfer: object %x: %w", id, err)
	}
	if err := object.CheckListSize(f.Size()); err != nil {
		return ObjectInfo{}, fmt.Errorf("transfer: object %x: %w", id, err)
	}
	var b bytes.Buffer
	if err := f.ReadRange(ctx, 0, f.Size(), &b); err != nil {
		return ObjectInfo{}, fmt.Errorf("transfer: object %x: its list: %w", id, err)
	}
	l, err := object.Decode(b.Bytes())
	if err != nil {
		return ObjectInfo{}, fmt.Errorf("transfer: object %x: %w", id, err)
	}
	return ObjectInfo{ID: id, List: l}, nil
}

// ReadObject writes bytes [offset, offset+length) of the object o to w. For
// each piece the range covers, in order, the piece's file is found by its
// data hash, its size checked to be its range of the object and the
// trailer, and the span read from it, the trailer never written. A span
// covering its piece's whole range is read as the whole file, trailer and
// all, so that a reader checking whole files against their data hash (the
// relayer client does) checks every byte of it; a part of a piece is a
// range of its file, which the reader verifies as it verifies any range. A
// piece not stored fails the read with ErrPieceMissing; the pieces before
// it may be in w. A range outside the object is an error, before any piece
// is looked up. When files is a PieceOpener, each piece is opened with the
// list's bytes, encoded once: Decode is strict and Encode its inverse, so
// they are the stored list's, whose data hash is the object id.
func ReadObject(ctx context.Context, files FileReader, o ObjectInfo, offset, length int64, w io.Writer) error {
	spans, err := o.List.Spans(offset, length)
	if err != nil {
		return fmt.Errorf("transfer: object %x: %w", o.ID, err)
	}
	n := len(o.List.Pieces)
	open := files.Open
	if po, ok := files.(PieceOpener); ok {
		list := o.List.Encode()
		open = func(ctx context.Context, hash []byte) (File, error) { return po.OpenPiece(ctx, list, hash) }
	}
	for _, s := range spans {
		hash := o.List.Pieces[s.Piece][:]
		f, err := open(ctx, hash)
		if errors.Is(err, ErrNoSuchFile) {
			return ErrPieceMissing{ObjectID: o.ID, DataHash: hash, Index: s.Piece, Pieces: n, err: err}
		}
		if err != nil {
			return fmt.Errorf("transfer: object %x: piece %d of %d: %w", o.ID, s.Piece, n, err)
		}
		if err := o.List.CheckPiece(s.Piece, f.Size()); err != nil {
			return fmt.Errorf("transfer: object %x: %w", o.ID, err)
		}
		if err := readSpan(ctx, f, s, w); err != nil {
			return fmt.Errorf("transfer: object %x: piece %d of %d: %w", o.ID, s.Piece, n, err)
		}
	}
	return nil
}

// readSpan writes the span s of the piece f to w: the whole file less its
// trailer when s covers the piece's whole range, else s as a range.
func readSpan(ctx context.Context, f File, s object.Span, w io.Writer) error {
	if s.Offset == 0 && s.Length == f.Size()-object.TrailerSize {
		return f.ReadRange(ctx, 0, f.Size(), &headWriter{w: w, n: s.Length})
	}
	return f.ReadRange(ctx, s.Offset, s.Length, w)
}

// headWriter writes the first n bytes it is given to w and drops the rest.
type headWriter struct {
	w io.Writer
	n int64
}

func (h *headWriter) Write(p []byte) (int, error) {
	keep := int(min(int64(len(p)), h.n))
	if keep > 0 {
		if _, err := h.w.Write(p[:keep]); err != nil {
			return 0, err
		}
		h.n -= int64(keep)
	}
	return len(p), nil
}

// DownloadObject writes bytes [offset, offset+length) of the object id to w:
// ObjectByID, then ReadObject.
func DownloadObject(ctx context.Context, files FileReader, id []byte, offset, length int64, w io.Writer) error {
	o, err := ObjectByID(ctx, files, id)
	if err != nil {
		return err
	}
	return ReadObject(ctx, files, o, offset, length, w)
}

// ObjectDeletion is what DeleteObject reports: the deletion of the object's
// piece list, and of each of its pieces, in order. A file the user no longer
// had, nor a recent deletion of, is the zero Deletion. Pieces is empty when
// the list was already gone, and the record of the pieces with it.
type ObjectDeletion struct {
	List   Deletion
	Pieces []Deletion
}

// DeleteObject deletes the user's object id from files (relayer-design.md
// §7.4): it reads the list through lists, the hot reader (a keyed hot
// download billed to the deleting account, so deleting an object needs a
// relayer, like every read), then deletes every piece, then the list, each a
// delete of its own, carrying its own Delete statement through a relayer. A
// piece already gone counts as deleted. Erasure is whole: a failure leaves
// the list, and running DeleteObject again finishes it; run again once the
// list is gone, it reports the list's deletion. An object of which the user
// holds no file is ErrNoSuchFile. A file that is not a piece list is
// object.ErrNotObject, and nothing is deleted: the file API deletes files,
// and never looks inside them. A key with its read flag off reads no list,
// its hot read answering as for no file; a one-row listing of the account
// tells that from a list that is gone, and the listing's refusal (limit_read)
// is returned with nothing deleted (private-reads-design.md §12.1).
func DeleteObject(ctx context.Context, files Files, lists FileReader, id []byte) (ObjectDeletion, error) {
	o, err := ObjectByID(ctx, lists, id)
	if errors.Is(err, ErrNoSuchFile) {
		// A key that may not read hears no file for a list that is there:
		// deleting it would orphan every piece, stored and billed.
		if _, lerr := files.ListFiles(ctx, 1, 0); lerr != nil {
			return ObjectDeletion{}, fmt.Errorf("transfer: delete object %x: its list did not read, and the key may not list the account's files, so nothing is deleted: %w", id, lerr)
		}
		// The list is gone: deleted, after every piece, by an earlier run;
		// or never completed, and no piece followed it. Its delete says
		// which.
		d, err := files.Delete(ctx, id)
		if err != nil {
			return ObjectDeletion{}, fmt.Errorf("transfer: delete object %x: %w", id, err)
		}
		return ObjectDeletion{List: d}, nil
	}
	if err != nil {
		return ObjectDeletion{}, err
	}
	n := len(o.List.Pieces)
	out := ObjectDeletion{Pieces: make([]Deletion, n)}
	held := false // whether any of the object's files is the user's
	for i, p := range o.List.Pieces {
		d, err := files.Delete(ctx, p[:])
		switch {
		case errors.Is(err, ErrNoSuchFile):
		case err != nil:
			return ObjectDeletion{}, fmt.Errorf("transfer: delete object %x: piece %d of %d: %w", id, i, n, err)
		default:
			out.Pieces[i], held = d, true
		}
	}
	d, err := files.Delete(ctx, id)
	switch {
	case errors.Is(err, ErrNoSuchFile):
		if !held {
			return ObjectDeletion{}, fmt.Errorf("transfer: delete object %x: %w", id, ErrNoSuchFile)
		}
	case err != nil:
		return ObjectDeletion{}, fmt.Errorf("transfer: delete object %x: its list: %w", id, err)
	default:
		out.List = d
	}
	return out, nil
}
