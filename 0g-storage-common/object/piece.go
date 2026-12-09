package object

import "io"

// Piece is stored piece i of the object r holds: its range of the object,
// then its trailer, as a section an uploader can hash, rewind and send. An
// object shorter than the list says fails the read with
// io.ErrUnexpectedEOF.
func (l List) Piece(r io.ReaderAt, i int) *io.SectionReader {
	start, size := l.pieceRange(i)
	p := &pieceReader{r: r, start: start, size: size, trailer: Trailer(l.ContentID, i, len(l.Pieces))}
	return io.NewSectionReader(p, 0, size+TrailerSize)
}

// pieceRange is piece i's range of the object: its first byte and its size.
func (l List) pieceRange(i int) (start, size int64) {
	start = int64(i) * l.PieceSize
	return start, min(l.PieceSize, l.Size-start)
}

// pieceReader reads a piece: size bytes of r from start, then the trailer.
type pieceReader struct {
	r           io.ReaderAt
	start, size int64
	trailer     [TrailerSize]byte
}

func (p *pieceReader) ReadAt(b []byte, off int64) (int, error) {
	n := 0
	if off < p.size {
		want := min(int64(len(b)), p.size-off)
		k, err := p.r.ReadAt(b[:want], p.start+off)
		n += k
		if int64(k) < want {
			if err == nil || err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return n, err
		}
		b, off = b[want:], off+want
	}
	if len(b) == 0 {
		return n, nil
	}
	if off-p.size >= TrailerSize {
		return n, io.EOF
	}
	k := copy(b, p.trailer[off-p.size:])
	if n += k; k < len(b) {
		return n, io.EOF
	}
	return n, nil
}
