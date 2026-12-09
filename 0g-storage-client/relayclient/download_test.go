package relayclient

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/internal/relayfake"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
)

// Download writes what the relayer streams once it hashes to the data hash;
// other bytes are an error.
func TestDownload(t *testing.T) {
	f := relayfake.New(t)
	c := client(t, f.URL())
	data := []byte("the quick brown fox")
	_, m, err := c.UploadFile(context.Background(), bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	h, _ := hex.DecodeString(m.DataHash)
	var out bytes.Buffer
	if err := c.Download(context.Background(), h, &out); err != nil || !bytes.Equal(out.Bytes(), data) {
		t.Fatalf("Download = %q, %v", out.Bytes(), err)
	}
	f.Corrupt = true
	if err := c.Download(context.Background(), h, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "hashing to") {
		t.Fatalf("Download of other bytes = %v, want a hash mismatch", err)
	}
	var e *Error
	if err := c.Download(context.Background(), make([]byte, 32), &bytes.Buffer{}); !errors.As(err, &e) || e.Status != http.StatusNotFound {
		t.Fatalf("Download of no file = %v, want a 404", err)
	}
}

// uploaded is data uploaded through f, and its data hash.
func uploaded(t *testing.T, f *relayfake.Relayer, data []byte) []byte {
	t.Helper()
	_, m, err := client(t, f.URL()).UploadFile(context.Background(), bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	h, _ := hex.DecodeString(m.DataHash)
	return h
}

// cutOnce plans f's first download to be cut at byte 7, and the downloads
// after it as then.
func cutOnce(f *relayfake.Relayer, then *relayfake.DownloadPlan) {
	n := 0
	f.OnDownload = func(*relayfake.Upload) *relayfake.DownloadPlan {
		if n++; n == 1 {
			return &relayfake.DownloadPlan{CutAt: 7}
		}
		return then
	}
}

// A stream cut midway is resumed where it was cut, with Range and If-Match
// naming the first answer's ETag, so that the rest is of the same content,
// and the file is whole (relayer-design.md §6.3). A resume finding other
// content fails, whether the relayer refuses its If-Match or answers another
// ETag.
func TestDownloadResumesACutStream(t *testing.T) {
	f := relayfake.New(t)
	data := []byte("the quick brown fox jumps over")
	h := uploaded(t, f, data)
	c := client(t, f.URL())
	cutOnce(f, nil)
	var out bytes.Buffer
	if err := c.Download(context.Background(), h, &out); err != nil || !bytes.Equal(out.Bytes(), data) {
		t.Fatalf("Download = %q, %v; want the file whole", out.Bytes(), err)
	}
	etag := `"` + hex.EncodeToString(h) + `"`
	if got := f.Asked(); len(got) != 2 || got[0] != (relayfake.Asked{}) || got[1] != (relayfake.Asked{Range: "bytes=7-", IfMatch: etag}) {
		t.Fatalf("downloads asked %+v; want the whole file, then from byte 7 if it is still %s", got, etag)
	}
	for name, then := range map[string]*relayfake.DownloadPlan{
		"If-Match refused": {ETag: `"other"`},
		"another ETag":     {ETag: `"other"`, IgnoreIfMatch: true},
	} {
		cutOnce(f, then)
		if err := c.Download(context.Background(), h, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "other content") {
			t.Errorf("%s: Download = %v, want it failed on other content", name, err)
		}
	}
}

// A stream cut after its last byte, before a chunked answer's end, has
// brought the whole file: nothing is asked for after it.
func TestDownloadWholeWhenCutAfterItsLastByte(t *testing.T) {
	f := relayfake.New(t)
	data := []byte("the quick brown fox jumps over")
	h := uploaded(t, f, data)
	f.OnDownload = func(*relayfake.Upload) *relayfake.DownloadPlan {
		return &relayfake.DownloadPlan{Chunked: true, CutLast: true}
	}
	var out bytes.Buffer
	if err := client(t, f.URL()).Download(context.Background(), h, &out); err != nil || !bytes.Equal(out.Bytes(), data) {
		t.Fatalf("Download = %q, %v; want the file whole", out.Bytes(), err)
	}
	if got := f.Asked(); len(got) != 1 {
		t.Fatalf("downloads asked %+v; want the one", got)
	}
}

// A file deleted between Open and a read of it is transfer.ErrNoSuchFile,
// as one never found is.
func TestReadOfAFileDeletedSinceOpenIsNoSuchFile(t *testing.T) {
	f := relayfake.New(t)
	data := []byte("the quick brown fox jumps over")
	h := uploaded(t, f, data)
	c := client(t, f.URL())
	file, err := c.Open(context.Background(), h)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Delete(context.Background(), h); err != nil {
		t.Fatal(err)
	}
	if err := file.ReadRange(context.Background(), 0, file.Size(), &bytes.Buffer{}); !errors.Is(err, transfer.ErrNoSuchFile) {
		t.Fatalf("ReadRange of a deleted file = %v, want ErrNoSuchFile", err)
	}
}

// A stream silent for Options.BodyIdle is given up on and resumed, as a cut
// one is, long before a stalled relayer would let it go.
func TestDownloadResumesAStalledStream(t *testing.T) {
	f := relayfake.New(t)
	data := []byte("the quick brown fox jumps over")
	h := uploaded(t, f, data)
	n := 0
	f.OnDownload = func(*relayfake.Upload) *relayfake.DownloadPlan {
		if n++; n == 1 {
			return &relayfake.DownloadPlan{CutAt: 7, Stall: true}
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	start := time.Now()
	var out bytes.Buffer
	err := client(t, f.URL(), func(o *Options) { o.BodyIdle = 200 * time.Millisecond }).Download(ctx, h, &out)
	if took := time.Since(start); err != nil || !bytes.Equal(out.Bytes(), data) || took > 3*time.Second {
		t.Fatalf("Download = %q, %v after %v; want the file whole, resumed once silent 200 ms", out.Bytes(), err, took)
	}
	if got := f.Asked(); len(got) != 2 || got[1].Range != "bytes=7-" {
		t.Fatalf("downloads asked %+v, want a resume from byte 7", got)
	}
}

// A stream is never read past the file: an answer declaring more bytes than
// the rest of it is refused before it is read, even when it sends only the
// rest, and one without a length fails once it runs past the file, not
// after the relayer stops. None is resumed.
func TestDownloadNotReadPastTheFile(t *testing.T) {
	f := relayfake.New(t)
	data := []byte("the quick brown fox jumps over")
	h := uploaded(t, f, data)
	for name, plan := range map[string]*relayfake.DownloadPlan{
		"declared":   {Extra: bytes.Repeat([]byte("x"), 1<<20)},
		"undeclared": {Extra: bytes.Repeat([]byte("x"), 1<<20), Chunked: true},
		// Read, it would end early, as a cut does, and be resumed.
		"declaring a byte the stream lacks": {Overstate: 1},
	} {
		f.OnDownload = func(*relayfake.Upload) *relayfake.DownloadPlan { return plan }
		before := len(f.Asked())
		var out bytes.Buffer
		err := client(t, f.URL()).Download(context.Background(), h, &out)
		if err == nil || out.Len() > len(data)+1 || len(f.Asked()) != before+1 {
			t.Errorf("%s: Download = %v, %d bytes written, %d requests; want it failed once, at most a byte past the file's %d",
				name, err, out.Len(), len(f.Asked())-before, len(data))
		}
	}
}

// failingWriter takes n bytes, then fails every write with err.
type failingWriter struct {
	n   int
	err error
}

func (w *failingWriter) Write(p []byte) (int, error) {
	take := min(len(p), w.n)
	w.n -= take
	if take < len(p) {
		return take, w.err
	}
	return take, nil
}

// A download whose own writer fails, as a full disk under the CLI's
// temporary file does, ends at once with that failure: it is no cut stream,
// and asking the relayer again could not mend it.
func TestDownloadEndsWhenItsWriterFails(t *testing.T) {
	f := relayfake.New(t)
	data := []byte("the quick brown fox jumps over")
	h := uploaded(t, f, data)
	full := errors.New("no space left on device")
	before := len(f.Asked())
	err := client(t, f.URL()).Download(context.Background(), h, &failingWriter{n: 10, err: full})
	if !errors.Is(err, full) || len(f.Asked()) != before+1 {
		t.Fatalf("Download = %v after %d requests; want the writer's failure after one", err, len(f.Asked())-before)
	}
}

// Open finds a file the relayer serves: its size, and ranges of it, each
// asked with Range; a range cut midway resumes for the rest of the range
// alone, against the first answer's ETag. A range outside the file is
// refused before anything is asked, and a file the relayer does not serve is
// transfer.ErrNoSuchFile.
func TestOpenReadsRangesOfAFile(t *testing.T) {
	f := relayfake.New(t)
	data := []byte("the quick brown fox jumps over")
	h := uploaded(t, f, data)
	c := client(t, f.URL())
	file, err := c.Open(context.Background(), h)
	if err != nil || file.Size() != int64(len(data)) {
		t.Fatalf("Open = %v; want the %d-byte file", err, len(data))
	}
	before := len(f.Asked())
	var out bytes.Buffer
	if err := file.ReadRange(context.Background(), 4, 15, &out); err != nil || out.String() != "quick brown fox" {
		t.Fatalf("ReadRange(4, 15) = %q, %v", out.String(), err)
	}
	if got := f.Asked()[before:]; len(got) != 1 || got[0] != (relayfake.Asked{Range: "bytes=4-18"}) {
		t.Fatalf("asked %+v, want bytes 4 to 18", got)
	}

	n := 0
	f.OnDownload = func(*relayfake.Upload) *relayfake.DownloadPlan {
		if n++; n == 1 {
			return &relayfake.DownloadPlan{CutAt: 10}
		}
		return nil
	}
	before, out = len(f.Asked()), bytes.Buffer{}
	if err := file.ReadRange(context.Background(), 4, 15, &out); err != nil || out.String() != "quick brown fox" {
		t.Fatalf("ReadRange cut at byte 10 = %q, %v; want the range whole", out.String(), err)
	}
	etag := `"` + hex.EncodeToString(h) + `"`
	if got := f.Asked()[before:]; len(got) != 2 || got[1] != (relayfake.Asked{Range: "bytes=10-18", IfMatch: etag}) {
		t.Fatalf("asked %+v; want bytes 10 to 18 if it is still %s", got, etag)
	}

	before = len(f.Asked())
	if err := file.ReadRange(context.Background(), 20, 11, &bytes.Buffer{}); !errors.Is(err, transfer.ErrRangeNotSatisfiable) || len(f.Asked()) != before {
		t.Fatalf("ReadRange past the file = %v after %d requests; want ErrRangeNotSatisfiable, none sent", err, len(f.Asked())-before)
	}
	if _, err := c.Open(context.Background(), make([]byte, 32)); !errors.Is(err, transfer.ErrNoSuchFile) {
		t.Fatalf("Open of no file = %v, want transfer.ErrNoSuchFile", err)
	}
}
