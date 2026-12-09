package object

import (
	"bytes"
	"fmt"
	"io"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
)

// Result is what one pass over an object yields: its piece list, so the
// object id is known before any byte is sent.
type Result struct {
	List List
	// Raw are the pieces' data hashes without their trailers, which the
	// content id commits to.
	Raw []datahash.Hash
	// ID is the object id: the list's data hash, as a file of chunkSize-byte
	// chunks.
	ID datahash.Hash
}

// Compute reads exactly size bytes of an object from r and hashes it, cut
// into pieces of pieceSize bytes and chunks of chunkSize. A full piece's
// trailer starts a chunk of its own, and the piece has 2^k chunks, at least
// as many as the trailer, so its stored root is Root([raw root, root of the
// trailer's chunks]): one pass yields every piece's data hash, holding no
// full piece's leaves. Only the last piece's leaves and its final partial
// chunk are kept, for its trailer to complete once the content id is known.
// A reader that yields fewer or more bytes than size is an error, as it is
// to datahash.Compute.
func Compute(r io.Reader, size, chunkSize, pieceSize int64) (Result, error) {
	if size < 0 {
		return Result{}, fmt.Errorf("object: size must be non-negative, got %d", size)
	}
	if err := checkPieceSize(pieceSize, chunkSize); err != nil {
		return Result{}, err
	}
	count := numPieces(uint64(size), uint64(pieceSize))
	if count > MaxPieces {
		return Result{}, fmt.Errorf("object: %d bytes is %d pieces of %d bytes, more than %d", size, count, pieceSize, MaxPieces)
	}
	n := int(count)
	perPiece := pieceSize / chunkSize
	lastFirst := int64(n-1) * perPiece   // the last piece's first chunk
	roots := make([]datahash.Hash, 0, n) // the full pieces' raw roots
	var tree perfectTree
	var kept []datahash.Hash // the last piece's whole chunks' leaves
	var tail []byte          // and its final partial chunk
	buf := make([]byte, chunkSize)
	for i, read := int64(0), int64(0); read < size; i++ {
		want := min(chunkSize, size-read)
		if _, err := io.ReadFull(r, buf[:want]); err != nil {
			return Result{}, fmt.Errorf("object: reader yielded %d bytes, want declared size %d: %w", read, size, err)
		}
		read += want
		switch leaf := datahash.Leaf(buf[:want]); {
		case i < lastFirst:
			if tree.add(leaf) == perPiece {
				roots = append(roots, tree.root())
				tree = perfectTree{}
			}
		case want == chunkSize:
			kept = append(kept, leaf)
		default:
			tail = bytes.Clone(buf[:want])
		}
	}
	if extra, _ := io.CopyN(io.Discard, r, 1); extra > 0 {
		return Result{}, fmt.Errorf("object: reader yields more than the declared size %d", size)
	}

	res := Result{List: List{Size: size, PieceSize: pieceSize}, Raw: make([]datahash.Hash, n)}
	for i, root := range roots {
		res.Raw[i] = datahash.Of(chunkSize, pieceSize, root)
	}
	lastSize := size - int64(len(roots))*pieceSize
	if n > 0 {
		raw := kept
		if tail != nil {
			raw = append(raw[:len(raw):len(raw)], datahash.Leaf(tail))
		}
		res.Raw[n-1] = datahash.Of(chunkSize, lastSize, datahash.Root(raw))
	}
	cid := ContentID(chunkSize, size, pieceSize, res.Raw)
	res.List.ContentID = cid
	res.List.Pieces = make([]datahash.Hash, n)
	for i, root := range roots {
		tr := Trailer(cid, i, n)
		res.List.Pieces[i] = datahash.Of(chunkSize, pieceSize+TrailerSize, pair(root, datahash.Root(leaves(tr[:], chunkSize))))
	}
	if n > 0 {
		tr := Trailer(cid, n-1, n)
		stored := append(kept, leaves(append(tail, tr[:]...), chunkSize)...)
		res.List.Pieces[n-1] = datahash.Of(chunkSize, lastSize+TrailerSize, datahash.Root(stored))
	}
	list := res.List.Encode()
	res.ID = datahash.Of(chunkSize, int64(len(list)), datahash.Root(leaves(list, chunkSize)))
	return res, nil
}

// perfectTree folds the 2^k leaves of a full piece into their root as they
// arrive, holding one subtree root per level.
type perfectTree struct {
	stack []datahash.Hash
	n     int64
}

// add folds in the next leaf and returns how many the tree holds.
func (t *perfectTree) add(h datahash.Hash) int64 {
	t.n++
	for c := t.n; c&1 == 0; c >>= 1 {
		h = pair(t.stack[len(t.stack)-1], h)
		t.stack = t.stack[:len(t.stack)-1]
	}
	t.stack = append(t.stack, h)
	return t.n
}

// root is the tree's root once it holds a power of two of leaves.
func (t *perfectTree) root() datahash.Hash { return t.stack[0] }

// pair is the inner node over a and b: the root of a two-leaf tree.
func pair(a, b datahash.Hash) datahash.Hash { return datahash.Root([]datahash.Hash{a, b}) }

// leaves are the leaves of b cut into chunkSize-byte chunks, the last
// possibly shorter.
func leaves(b []byte, chunkSize int64) []datahash.Hash {
	out := make([]datahash.Hash, 0, datahash.NumChunks(int64(len(b)), chunkSize))
	for len(b) > 0 {
		k := min(int64(len(b)), chunkSize)
		out = append(out, datahash.Leaf(b[:k]))
		b = b[k:]
	}
	return out
}
