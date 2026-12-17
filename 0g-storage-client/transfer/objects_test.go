package transfer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/datahash"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/object"
)

// memFiles is one user's files in memory, as an object is stored on them: a
// file is its bytes under their data hash at chunkSize. An upload of bytes
// that hash otherwise than asked is ErrChanged, and of content already
// stored a dedup; a delete is the owner's, reported again afterwards. Every
// call is recorded, as "upload <hash>", "dedup <hash>", "open <hash>",
// "read <hash> <offset> <length>", "delete <hash>" and "list", hashes by
// their first four hex digits; fail, when set, fails a call.
type memFiles struct {
	chunkSize, maxFileSize int64
	stored                 map[datahash.Hash][]byte
	deleted                map[datahash.Hash]Deletion
	calls                  []string
	fail                   func(call string) error
}

func newMemFiles(chunkSize, maxFileSize int64) *memFiles {
	return &memFiles{chunkSize: chunkSize, maxFileSize: maxFileSize, stored: map[datahash.Hash][]byte{}, deleted: map[datahash.Hash]Deletion{}}
}

// short is how a call names a hash.
func short(h []byte) string { return fmt.Sprintf("%x", h[:2]) }

func (m *memFiles) call(c string) error {
	m.calls = append(m.calls, c)
	if m.fail != nil {
		return m.fail(c)
	}
	return nil
}

func (m *memFiles) Limits(context.Context) (int64, int64, error) {
	return m.chunkSize, m.maxFileSize, nil
}

func (m *memFiles) Upload(_ context.Context, r io.ReaderAt, size int64, dataHash []byte) error {
	b := make([]byte, size)
	if _, err := r.ReadAt(b, 0); err != nil && !(errors.Is(err, io.EOF) && size == 0) {
		return err
	}
	sum, err := datahash.Compute(bytes.NewReader(b), size, m.chunkSize)
	if err != nil {
		return err
	}
	if !bytes.Equal(sum.DataHash[:], dataHash) {
		return fmt.Errorf("%w: they hash to %x, not %x", ErrChanged, sum.DataHash, dataHash)
	}
	if _, ok := m.stored[sum.DataHash]; ok {
		return m.call("dedup " + short(dataHash))
	}
	if err := m.call("upload " + short(dataHash)); err != nil {
		return err
	}
	m.stored[sum.DataHash] = b
	delete(m.deleted, sum.DataHash)
	return nil
}

func (m *memFiles) Open(_ context.Context, dataHash []byte) (File, error) {
	if err := m.call("open " + short(dataHash)); err != nil {
		return nil, err
	}
	b, ok := m.stored[datahash.Hash(dataHash)]
	if !ok {
		return nil, fmt.Errorf("%w: %x", ErrNoSuchFile, dataHash)
	}
	return memFile{m: m, hash: dataHash, b: b}, nil
}

func (m *memFiles) Delete(_ context.Context, dataHash []byte) (Deletion, error) {
	if err := m.call("delete " + short(dataHash)); err != nil {
		return Deletion{}, err
	}
	h := datahash.Hash(dataHash)
	if d, ok := m.deleted[h]; ok {
		return d, nil
	}
	b, ok := m.stored[h]
	if !ok {
		return Deletion{}, ErrNoSuchFile
	}
	delete(m.stored, h)
	d := Deletion{FileID: uint64(len(m.deleted) + 1), DeletedAt: time.Unix(1_790_000_000, 0).UTC(), Erasing: uint64(datahash.NumChunks(int64(len(b)), m.chunkSize))}
	m.deleted[h] = d
	d.DeletedNow = true
	return d, nil
}

func (m *memFiles) ListFiles(_ context.Context, limit uint32, _ uint64) (Listing, error) {
	if err := m.call("list"); err != nil {
		return Listing{}, err
	}
	var l Listing
	for h, b := range m.stored {
		if limit > 0 && len(l.Files) == int(limit) {
			break
		}
		l.Files = append(l.Files, ListedFile{FileID: uint64(len(l.Files) + 1), DataHash: h[:], FileSize: int64(len(b))})
	}
	return l, nil
}

// memFile is a file memFiles stores.
type memFile struct {
	m    *memFiles
	hash []byte
	b    []byte
}

func (f memFile) Size() int64 { return int64(len(f.b)) }

func (f memFile) ReadRange(_ context.Context, offset, length int64, w io.Writer) error {
	if err := f.m.call(fmt.Sprintf("read %s %d %d", short(f.hash), offset, length)); err != nil {
		return err
	}
	if offset < 0 || length < 0 || offset+length > int64(len(f.b)) {
		return ErrRangeNotSatisfiable
	}
	_, err := w.Write(f.b[offset : offset+length])
	return err
}

// objectContent is an object's bytes: byte i is i mod 251.
func objectContent(size int) []byte {
	b := make([]byte, size)
	for i := range b {
		b[i] = byte(i % 251)
	}
	return b
}

// hashedObject is what object.Compute makes of data at 16-byte chunks and
// 64-byte pieces, the cut the tests store objects at.
func hashedObject(t *testing.T, data []byte) object.Result {
	t.Helper()
	res, err := object.Compute(bytes.NewReader(data), int64(len(data)), 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// pieceBytes is piece i of res's object data as it is stored: its range,
// then its trailer.
func pieceBytes(t *testing.T, data []byte, res object.Result, i int) []byte {
	t.Helper()
	b, err := io.ReadAll(res.List.Piece(bytes.NewReader(data), i))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// An object is stored as its list, uploaded first, then each piece, one at a
// time and in order: its range of the object, then its trailer, each a file
// whose data hash is the one the list names.
func TestUploadObject_StoresTheListThenEachPiece(t *testing.T) {
	files := newMemFiles(16, 1<<20)
	data := objectContent(2*64 + 20)
	res := hashedObject(t, data)

	o, err := UploadObject(context.Background(), files, bytes.NewReader(data), int64(len(data)), 64)
	if err != nil {
		t.Fatalf("UploadObject: %v", err)
	}
	if !bytes.Equal(o.ID, res.ID[:]) || o.Size != int64(len(data)) || o.Pieces != 3 {
		t.Fatalf("UploadObject = %x, %d bytes, %d pieces; want %x, %d, 3", o.ID, o.Size, o.Pieces, res.ID, len(data))
	}
	want := []string{"upload " + short(res.ID[:])}
	for _, p := range res.List.Pieces {
		want = append(want, "upload "+short(p[:]))
	}
	if !slices.Equal(files.calls, want) {
		t.Fatalf("calls = %v, want the list then each piece: %v", files.calls, want)
	}
	if !bytes.Equal(files.stored[res.ID], res.List.Encode()) {
		t.Error("the list stored is not the object's list")
	}
	for i, p := range res.List.Pieces {
		if !bytes.Equal(files.stored[p], pieceBytes(t, data, res, i)) {
			t.Errorf("piece %d stored is not its range and trailer", i)
		}
	}
}

// Without a piece size the object is cut at the largest the layout takes;
// a larger one is refused before anything is read or sent, and one that is
// not the chunk size times a power of two before anything is sent.
func TestUploadObject_ThePieceSizeIsTheLayoutsLargest(t *testing.T) {
	files := newMemFiles(16, 128+object.TrailerSize-1) // room for a 64-byte piece and its trailer, not a 128-byte one
	data := objectContent(150)
	o, err := UploadObject(context.Background(), files, bytes.NewReader(data), int64(len(data)), 0)
	if err != nil || o.Pieces != 3 {
		t.Fatalf("UploadObject at the layout's piece size = %+v, %v; want 3 pieces of 64 bytes", o, err)
	}
	for _, p := range []int64{128, 48} {
		files.calls = nil
		if _, err := UploadObject(context.Background(), files, bytes.NewReader(data), int64(len(data)), p); err == nil || len(files.calls) != 0 {
			t.Errorf("a %d-byte piece: %v, calls %v; want it refused before any call", p, err, files.calls)
		}
	}
}

// The list is a file too: an object whose list the layout's largest file
// cannot hold is refused before anything is read or sent.
func TestUploadObject_AListTheLayoutCannotHoldIsRefused(t *testing.T) {
	files := newMemFiles(16, 64+object.TrailerSize) // 64-byte pieces; a list of three is 156 bytes
	data := objectContent(150)
	_, err := UploadObject(context.Background(), files, readNever{}, int64(len(data)), 0)
	if err == nil || !strings.Contains(err.Error(), "156 bytes") || len(files.calls) != 0 {
		t.Fatalf("UploadObject of a 3-piece object = %v, calls %v; want its 156-byte list refused before any call", err, files.calls)
	}
}

// readNever is a source a test fails if read.
type readNever struct{}

func (readNever) ReadAt([]byte, int64) (int, error) { panic("the source was read") }

// A source changed since the object was hashed fails the object naming the
// piece whose bytes changed, before that piece is uploaded; a source that
// grew fails it before the last piece; no piece after it is sent.
func TestUploadObject_ASourceChangedSinceHashingFailsNamingThePiece(t *testing.T) {
	data := objectContent(2*64 + 20)
	res := hashedObject(t, data)
	files := newMemFiles(16, 1<<20)
	src := slices.Clone(data)
	files.fail = func(c string) error {
		if c == "upload "+short(res.List.Pieces[0][:]) {
			src[70] ^= 0xff // piece 1's byte 6
		}
		return nil
	}
	_, err := UploadObject(context.Background(), files, bytes.NewReader(src), int64(len(src)), 64)
	if !errors.Is(err, ErrChanged) || !strings.Contains(err.Error(), "piece 1 of 3") {
		t.Fatalf("UploadObject over a source changed in piece 1 = %v, want ErrChanged naming piece 1 of 3", err)
	}
	if _, ok := files.stored[res.List.Pieces[1]]; ok || slices.Contains(files.calls, "upload "+short(res.List.Pieces[2][:])) {
		t.Fatalf("calls = %v: piece 1 or a piece after it was uploaded", files.calls)
	}

	grown := &growing{b: slices.Clone(data)}
	files = newMemFiles(16, 1<<20)
	files.fail = func(c string) error {
		if c == "upload "+short(res.List.Pieces[1][:]) {
			grown.b = append(grown.b, 'x')
		}
		return nil
	}
	_, err = UploadObject(context.Background(), files, grown, int64(len(data)), 64)
	if !errors.Is(err, ErrChanged) || !strings.Contains(err.Error(), "piece 2 of 3") {
		t.Fatalf("UploadObject over a source that grew = %v, want ErrChanged naming piece 2 of 3", err)
	}
	if _, ok := files.stored[res.List.Pieces[2]]; ok {
		t.Fatal("the last piece was uploaded from a source that grew")
	}
}

// growing is a source whose bytes a test may append to.
type growing struct{ b []byte }

func (g *growing) ReadAt(p []byte, off int64) (int, error) {
	if off >= int64(len(g.b)) {
		return 0, io.EOF
	}
	n := copy(p, g.b[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

// An upload stopped part way resumes by running it again: the list and the
// pieces stored dedup, the rest are uploaded, and the object is the same.
func TestUploadObject_RunAgainResumes(t *testing.T) {
	data := objectContent(2*64 + 20)
	res := hashedObject(t, data)
	files := newMemFiles(16, 1<<20)
	stop := errors.New("stopped")
	files.fail = func(c string) error {
		if c == "upload "+short(res.List.Pieces[1][:]) {
			return stop
		}
		return nil
	}
	if _, err := UploadObject(context.Background(), files, bytes.NewReader(data), int64(len(data)), 64); !errors.Is(err, stop) || !strings.Contains(err.Error(), "piece 1 of 3") {
		t.Fatalf("first run = %v, want it stopped at piece 1 of 3", err)
	}
	files.fail, files.calls = nil, nil
	o, err := UploadObject(context.Background(), files, bytes.NewReader(data), int64(len(data)), 64)
	if err != nil || !bytes.Equal(o.ID, res.ID[:]) {
		t.Fatalf("run again = %+v, %v; want the same object", o, err)
	}
	want := []string{"dedup " + short(res.ID[:]), "dedup " + short(res.List.Pieces[0][:]),
		"upload " + short(res.List.Pieces[1][:]), "upload " + short(res.List.Pieces[2][:])}
	if !slices.Equal(files.calls, want) {
		t.Fatalf("calls = %v, want %v", files.calls, want)
	}
}

// An empty object is its list alone; a source shorter or longer than the
// size given is refused before anything is sent.
func TestUploadObject_AnEmptyObjectAndASourceOfAnotherSize(t *testing.T) {
	files := newMemFiles(16, 1<<20)
	o, err := UploadObject(context.Background(), files, bytes.NewReader(nil), 0, 64)
	if err != nil || o.Pieces != 0 || len(files.calls) != 1 {
		t.Fatalf("an empty object = %+v, %v, calls %v; want its list alone", o, err, files.calls)
	}
	files.calls = nil
	data := objectContent(100)
	for _, size := range []int64{120, 80} {
		if _, err := UploadObject(context.Background(), files, bytes.NewReader(data), size, 64); err == nil || len(files.calls) != 0 {
			t.Errorf("100 bytes as %d: %v, calls %v; want it refused before any call", size, err, files.calls)
		}
	}
}

// put stores b as a file of m's, and answers its data hash.
func (m *memFiles) put(t *testing.T, b []byte) datahash.Hash {
	t.Helper()
	sum, err := datahash.Compute(bytes.NewReader(b), int64(len(b)), m.chunkSize)
	if err != nil {
		t.Fatal(err)
	}
	m.stored[sum.DataHash] = b
	return sum.DataHash
}

// readCalls are the reads among m's calls.
func readCalls(m *memFiles) []string {
	var out []string
	for _, c := range m.calls {
		if strings.HasPrefix(c, "read ") {
			out = append(out, c)
		}
	}
	return out
}

// The id must name a piece list: no such file is ErrNoSuchFile; a file
// larger than any list is refused before it is read, and one that is not a
// list once it is, both object.ErrNotObject.
func TestObjectByID_RefusesWhatIsNotAList(t *testing.T) {
	files := newMemFiles(16, 1<<30)
	if _, err := ObjectByID(context.Background(), files, bytes.Repeat([]byte{0xab}, 32)); !errors.Is(err, ErrNoSuchFile) {
		t.Fatalf("ObjectByID of no file = %v, want ErrNoSuchFile", err)
	}
	big := files.put(t, make([]byte, object.MaxListSize+1))
	if _, err := ObjectByID(context.Background(), files, big[:]); !errors.Is(err, object.ErrNotObject) || len(readCalls(files)) != 0 {
		t.Fatalf("ObjectByID of a file larger than any list = %v, reads %v; want ErrNotObject, nothing read", err, readCalls(files))
	}
	text := files.put(t, []byte("a plain text file, not a list of pieces, whatever its id says"))
	if _, err := ObjectByID(context.Background(), files, text[:]); !errors.Is(err, object.ErrNotObject) {
		t.Fatalf("ObjectByID of a text file = %v, want ErrNotObject", err)
	}
}

// storedObject stores data as an object at 16-byte chunks and 64-byte
// pieces, and answers its files, the calls forgotten, and its list.
func storedObject(t *testing.T, data []byte) (*memFiles, object.Result) {
	t.Helper()
	files := newMemFiles(16, 1<<20)
	if _, err := UploadObject(context.Background(), files, bytes.NewReader(data), int64(len(data)), 64); err != nil {
		t.Fatal(err)
	}
	files.calls = nil
	return files, hashedObject(t, data)
}

// An object's range is read from the pieces it covers, after the list is
// read whole: a piece covered whole as its whole file, the trailer read and
// dropped, a part of one as its span. The whole object, a piece and a part,
// across a piece edge, inside the last piece, its last byte, and nothing at
// all.
func TestDownloadObject_ReadsTheRangeFromThePiecesItCovers(t *testing.T) {
	data := objectContent(2*64 + 20)
	files, res := storedObject(t, data)
	list := fmt.Sprintf("read %s 0 %d", short(res.ID[:]), len(res.List.Encode()))
	p := func(i int, offset, length int64) string {
		return fmt.Sprintf("read %s %d %d", short(res.List.Pieces[i][:]), offset, length)
	}
	for _, tc := range []struct {
		name           string
		offset, length int64
		reads          []string
	}{
		// A piece covered whole is read whole, its trailer with it, so that
		// a reader checking whole files checks it.
		{"the whole object", 0, 148, []string{list, p(0, 0, 112), p(1, 0, 112), p(2, 0, 68)}},
		{"a piece whole and a part", 64, 70, []string{list, p(1, 0, 112), p(2, 0, 6)}},
		{"across a piece edge", 60, 10, []string{list, p(0, 60, 4), p(1, 0, 6)}},
		{"inside the last piece", 130, 5, []string{list, p(2, 2, 5)}},
		{"its last byte", 147, 1, []string{list, p(2, 19, 1)}},
		{"nothing", 148, 0, []string{list}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files.calls = nil
			var got bytes.Buffer
			if err := DownloadObject(context.Background(), files, res.ID[:], tc.offset, tc.length, &got); err != nil {
				t.Fatalf("DownloadObject: %v", err)
			}
			if !bytes.Equal(got.Bytes(), data[tc.offset:tc.offset+tc.length]) {
				t.Fatalf("DownloadObject wrote %d bytes, want the range's %d", got.Len(), tc.length)
			}
			if reads := readCalls(files); !slices.Equal(reads, tc.reads) {
				t.Fatalf("reads = %v, want %v", reads, tc.reads)
			}
		})
	}
}

// A piece's file must be its range of the object and the trailer: one of
// another size is refused before any of it is read.
func TestDownloadObject_APieceOfAnotherSizeIsRefused(t *testing.T) {
	data := objectContent(2*64 + 20)
	files, res := storedObject(t, data)
	files.stored[res.List.Pieces[1]] = append(files.stored[res.List.Pieces[1]], 0)

	if err := DownloadObject(context.Background(), files, res.ID[:], 0, int64(len(data)), io.Discard); err == nil {
		t.Fatal("DownloadObject read a piece of another size")
	}
	for _, c := range readCalls(files) {
		if strings.HasPrefix(c, "read "+short(res.List.Pieces[1][:])) {
			t.Fatalf("reads = %v: the piece of another size was read", readCalls(files))
		}
	}
}

// A range outside the object is refused before any piece is opened.
func TestReadObject_ARangeOutsideTheObjectIsRefused(t *testing.T) {
	files, res := storedObject(t, objectContent(2*64+20))
	o, err := ObjectByID(context.Background(), files, res.ID[:])
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range [][2]int64{{140, 9}, {-1, 1}, {149, 0}, {0, -1}} {
		files.calls = nil
		if err := ReadObject(context.Background(), files, o, r[0], r[1], io.Discard); err == nil || len(files.calls) != 0 {
			t.Errorf("ReadObject(%d, %d) = %v, calls %v; want it refused before any call", r[0], r[1], err, files.calls)
		}
	}
}

// A piece not stored fails the read naming the first piece of the range that
// is missing, and the key and grant, which may not read it; a range of the
// pieces stored still reads.
func TestDownloadObject_APieceMissingFailsNamingTheFirst(t *testing.T) {
	data := objectContent(2*64 + 20)
	files, res := storedObject(t, data)
	delete(files.stored, res.List.Pieces[1])
	delete(files.stored, res.List.Pieces[2])

	err := DownloadObject(context.Background(), files, res.ID[:], 0, int64(len(data)), io.Discard)
	var missing ErrPieceMissing
	if !errors.As(err, &missing) || missing.Index != 1 || missing.Pieces != 3 || !bytes.Equal(missing.DataHash, res.List.Pieces[1][:]) ||
		!errors.Is(err, ErrNoSuchFile) || !strings.Contains(err.Error(), "piece 1 of 3") || !strings.Contains(err.Error(), "not readable with this key or grant") {
		t.Fatalf("DownloadObject with pieces 1 and 2 missing = %v, want piece 1 of 3 named missing", err)
	}
	var got bytes.Buffer
	if err := DownloadObject(context.Background(), files, res.ID[:], 10, 20, &got); err != nil || !bytes.Equal(got.Bytes(), data[10:30]) {
		t.Fatalf("a range of piece 0 = %d bytes, %v; want it read", got.Len(), err)
	}
}

// pieceOpener is memFiles that also opens pieces with their object's list,
// recording each list it is handed.
type pieceOpener struct {
	*memFiles
	lists [][]byte
}

func (p *pieceOpener) OpenPiece(ctx context.Context, list, dataHash []byte) (File, error) {
	p.lists = append(p.lists, list)
	return p.Open(ctx, dataHash)
}

// A reader that opens pieces with their list is handed, with each piece,
// the list's bytes as stored, whose data hash is the object id; the list
// itself is opened by Open.
func TestReadObject_OpensPiecesWithTheList(t *testing.T) {
	data := objectContent(2*64 + 20)
	files, res := storedObject(t, data)
	po := &pieceOpener{memFiles: files}
	var out bytes.Buffer
	if err := DownloadObject(context.Background(), po, res.ID[:], 0, int64(len(data)), &out); err != nil || !bytes.Equal(out.Bytes(), data) {
		t.Fatalf("DownloadObject = %d bytes, %v", out.Len(), err)
	}
	if opens := slices.DeleteFunc(slices.Clone(files.calls), func(c string) bool { return !strings.HasPrefix(c, "open ") }); len(po.lists) != 3 || len(opens) != 4 || opens[0] != "open "+short(res.ID[:]) {
		t.Fatalf("pieces opened with a list %d, opens %v; want each of 3 pieces with the list, the list first", len(po.lists), opens)
	}
	for i, l := range po.lists {
		if !bytes.Equal(l, files.stored[res.ID]) {
			t.Fatalf("piece %d was opened with %x; want the list's stored bytes", i, l)
		}
	}
}

// deleteCalls are the deletes among m's calls.
func deleteCalls(m *memFiles) []string {
	var out []string
	for _, c := range m.calls {
		if strings.HasPrefix(c, "delete ") {
			out = append(out, c)
		}
	}
	return out
}

// An object is deleted piece by piece, then its list, last, each a delete of
// its own.
func TestDeleteObject_DeletesEveryPieceThenTheList(t *testing.T) {
	files, res := storedObject(t, objectContent(2*64+20))
	d, err := DeleteObject(context.Background(), files, files, res.ID[:])
	if err != nil {
		t.Fatalf("DeleteObject: %v", err)
	}
	var want []string
	for _, p := range res.List.Pieces {
		want = append(want, "delete "+short(p[:]))
	}
	want = append(want, "delete "+short(res.ID[:]))
	if got := deleteCalls(files); !slices.Equal(got, want) {
		t.Fatalf("deletes = %v, want every piece, then the list: %v", got, want)
	}
	if !d.List.DeletedNow || len(d.Pieces) != 3 || !d.Pieces[0].DeletedNow || !d.Pieces[2].DeletedNow || len(files.stored) != 0 {
		t.Fatalf("DeleteObject = %+v, %d files left; want the list and its three pieces deleted now, nothing left", d, len(files.stored))
	}
}

// A delete that fails part way leaves the list, by which running it again
// finds the pieces left and finishes; a piece deleted before is reported
// again.
func TestDeleteObject_AFailureLeavesTheListAndRunningAgainFinishes(t *testing.T) {
	files, res := storedObject(t, objectContent(2*64+20))
	down := errors.New("the layout is down")
	files.fail = func(c string) error {
		if c == "delete "+short(res.List.Pieces[1][:]) {
			return down
		}
		return nil
	}
	if _, err := DeleteObject(context.Background(), files, files, res.ID[:]); !errors.Is(err, down) || !strings.Contains(err.Error(), "piece 1 of 3") {
		t.Fatalf("DeleteObject failing at piece 1 = %v, want that failure, naming piece 1 of 3", err)
	}
	if _, ok := files.stored[res.ID]; !ok {
		t.Fatal("the list was deleted though a piece was not")
	}
	files.fail = nil
	d, err := DeleteObject(context.Background(), files, files, res.ID[:])
	if err != nil || d.Pieces[0].DeletedNow || !d.Pieces[0].DeletedAt.Equal(time.Unix(1_790_000_000, 0)) || !d.Pieces[1].DeletedNow || !d.List.DeletedNow || len(files.stored) != 0 {
		t.Fatalf("run again = %+v, %v, %d files left; want piece 0 reported again, the rest deleted now", d, err, len(files.stored))
	}
}

// A piece already gone counts as deleted: it is the zero Deletion, and the
// delete goes on to the list.
func TestDeleteObject_APieceAlreadyGoneCountsAsDeleted(t *testing.T) {
	files, res := storedObject(t, objectContent(2*64+20))
	delete(files.stored, res.List.Pieces[1])
	d, err := DeleteObject(context.Background(), files, files, res.ID[:])
	if err != nil || d.Pieces[1] != (Deletion{}) || !d.Pieces[2].DeletedNow || !d.List.DeletedNow {
		t.Fatalf("DeleteObject with piece 1 gone = %+v, %v; want piece 1 the zero Deletion, the rest deleted", d, err)
	}
}

// Run again once the object is deleted, the delete reports the list's
// deletion: the record of the pieces went with it.
func TestDeleteObject_RunAgainOnceDoneReportsTheListsDeletion(t *testing.T) {
	files, res := storedObject(t, objectContent(2*64+20))
	if _, err := DeleteObject(context.Background(), files, files, res.ID[:]); err != nil {
		t.Fatal(err)
	}
	files.calls = nil
	d, err := DeleteObject(context.Background(), files, files, res.ID[:])
	if err != nil || d.List.DeletedNow || d.List.FileID == 0 || d.Pieces != nil {
		t.Fatalf("run again = %+v, %v; want the list's earlier deletion and no pieces", d, err)
	}
	if got := deleteCalls(files); !slices.Equal(got, []string{"delete " + short(res.ID[:])}) {
		t.Fatalf("deletes = %v, want the list's alone", got)
	}
}

// deletesOnly is memFiles' uploads and deletes without its reads: a Files
// that cannot read the list it is asked to delete.
type deletesOnly struct{ m *memFiles }

func (d deletesOnly) Limits(ctx context.Context) (int64, int64, error) { return d.m.Limits(ctx) }

func (d deletesOnly) Upload(ctx context.Context, r io.ReaderAt, size int64, dataHash []byte) error {
	return d.m.Upload(ctx, r, size, dataHash)
}

func (d deletesOnly) Delete(ctx context.Context, dataHash []byte) (Deletion, error) {
	return d.m.Delete(ctx, dataHash)
}

func (d deletesOnly) ListFiles(ctx context.Context, limit uint32, before uint64) (Listing, error) {
	return d.m.ListFiles(ctx, limit, before)
}

// countingReader is a FileReader counting the files it opens.
type countingReader struct {
	r     FileReader
	opens int
}

func (c *countingReader) Open(ctx context.Context, dataHash []byte) (File, error) {
	c.opens++
	return c.r.Open(ctx, dataHash)
}

// DeleteObject reads the list through lists, the hot reader, and deletes
// through files: an object's files are deleted though files reads nothing
// (deleting an object needs a relayer, like every read).
func TestDeleteObject_ReadsItsListThroughTheHotReader(t *testing.T) {
	files, res := storedObject(t, objectContent(2*64+20))
	lists := &countingReader{r: files}
	d, err := DeleteObject(context.Background(), deletesOnly{files}, lists, res.ID[:])
	if err != nil || !d.List.DeletedNow || len(d.Pieces) != 3 || len(files.stored) != 0 {
		t.Fatalf("DeleteObject = %+v, %v, %d files left; want the list and its three pieces deleted", d, err, len(files.stored))
	}
	if lists.opens != 1 {
		t.Fatalf("the hot reader opened %d files, want the list alone", lists.opens)
	}
}

// othersFiles are files of another user's: the same store, read alike, but
// none of its files is this user's to delete.
type othersFiles struct{ *memFiles }

func (othersFiles) Delete(context.Context, []byte) (Deletion, error) {
	return Deletion{}, ErrNoSuchFile
}

// An object none of whose files is the user's, read through another user's
// list or never stored, is ErrNoSuchFile; a file that is not a list is
// object.ErrNotObject, and nothing is deleted: the file API deletes files.
func TestDeleteObject_RefusesWhatIsNoObjectOfTheUsers(t *testing.T) {
	files, res := storedObject(t, objectContent(2*64+20))
	if _, err := DeleteObject(context.Background(), othersFiles{files}, files, res.ID[:]); !errors.Is(err, ErrNoSuchFile) {
		t.Fatalf("DeleteObject of another user's object = %v, want ErrNoSuchFile", err)
	}
	if _, err := DeleteObject(context.Background(), files, files, bytes.Repeat([]byte{0xab}, 32)); !errors.Is(err, ErrNoSuchFile) {
		t.Fatalf("DeleteObject of no object = %v, want ErrNoSuchFile", err)
	}
	text := files.put(t, []byte("a plain text file, not a list of pieces, whatever its id says"))
	files.calls = nil
	if _, err := DeleteObject(context.Background(), files, files, text[:]); !errors.Is(err, object.ErrNotObject) || len(deleteCalls(files)) != 0 {
		t.Fatalf("DeleteObject of a text file = %v, deletes %v; want ErrNotObject, nothing deleted", err, deleteCalls(files))
	}
}

// noFile is the hot reader of a key with its read flag off: every file reads
// as none, as AuthorizeHotDownload answers a key that may not read.
type noFile struct{}

func (noFile) Open(_ context.Context, dataHash []byte) (File, error) {
	return nil, fmt.Errorf("%w: %x", ErrNoSuchFile, dataHash)
}

// A key with its read flag off (an upload-only key) hears no file for a list
// that is there; its listing is refused limit_read, and that refusal is
// returned with nothing deleted: every piece stays, and so does the list
// (private-reads-design.md §12.1).
func TestDeleteObject_AKeyThatMayNotReadDeletesNothing(t *testing.T) {
	files, res := storedObject(t, objectContent(2*64+20))
	limitRead := errors.New("rpc error: code = PermissionDenied desc = limit_read")
	files.fail = func(c string) error {
		if c == "list" {
			return limitRead
		}
		return nil
	}
	files.calls = nil
	_, err := DeleteObject(context.Background(), files, noFile{}, res.ID[:])
	if !errors.Is(err, limitRead) || errors.Is(err, ErrNoSuchFile) {
		t.Fatalf("DeleteObject by a key that may not read = %v, want the listing's limit_read refusal", err)
	}
	if got := deleteCalls(files); len(got) != 0 || len(files.stored) != 4 {
		t.Fatalf("deletes = %v, %d files left; want none deleted, the list and its three pieces kept", got, len(files.stored))
	}
}
