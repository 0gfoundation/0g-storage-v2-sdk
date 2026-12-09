package object

import "fmt"

// Span is the part of one piece that a byte range of the object covers.
type Span struct {
	Piece  int   // its index in the list
	Offset int64 // into the piece's file
	Length int64
}

// Spans maps the object's bytes [offset, offset+length) onto its pieces, in
// order, as the v1 S3 gateway maps a range onto its fragments. No span
// reaches a trailer. A range outside the object is an error; an empty one
// covers no piece.
func (l List) Spans(offset, length int64) ([]Span, error) {
	if offset < 0 || length < 0 || offset > l.Size || length > l.Size-offset {
		return nil, fmt.Errorf("object: %d bytes from byte %d are outside the %d-byte object", length, offset, l.Size)
	}
	var out []Span
	for end := offset + length; offset < end; {
		i := int(offset / l.PieceSize)
		start, size := l.pieceRange(i)
		n := min(end, start+size) - offset
		out = append(out, Span{Piece: i, Offset: offset - start, Length: n})
		offset += n
	}
	return out, nil
}

// CheckPiece refuses a file of fileSize bytes as piece i: a piece is its
// range of the object and the trailer, and nothing else is read as one. A
// list naming another file is no object an upload made: ErrNotObject.
func (l List) CheckPiece(i int, fileSize int64) error {
	if _, size := l.pieceRange(i); fileSize != size+TrailerSize {
		return notObject("piece %d is a %d-byte file, want %d: its %d bytes and the trailer", i, fileSize, size+TrailerSize, size)
	}
	return nil
}
