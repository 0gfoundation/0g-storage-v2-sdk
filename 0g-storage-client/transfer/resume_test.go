package transfer

import (
	"bytes"
	"context"
	"log"
	"os"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// A resume whose question to the layout cannot be answered — its answer,
// naming every replica of every missing position, is larger than one
// message — rewrites every chunk, and says so once, with the reason.
func TestUploadFile_Resume_UnansweredQuestionIsLogged(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	const size = 5 * 64
	data := mkData(size)
	head := stripeOf(0, s0, s1)[0]
	head.mu.Lock()
	head.store[0] = append([]byte(nil), data[:64]...)
	head.mu.Unlock()

	srv.setOnSubmit(func(*layoutv1.SubmitUploadRequest) (*layoutv1.SubmitUploadResponse, error) {
		return &layoutv1.SubmitUploadResponse{FileId: 7, StartPos: 0, ChunkSize: 64}, nil
	})
	asked := false
	srv.setOnComplete(func(*layoutv1.CompleteUploadRequest) (*layoutv1.CompleteUploadResponse, error) {
		if asked {
			return &layoutv1.CompleteUploadResponse{Status: layoutv1.FileStatus_FILE_STATUS_AVAILABLE}, nil
		}
		asked = true
		huge := &layoutv1.CompleteUploadResponse{Status: layoutv1.FileStatus_FILE_STATUS_PENDING}
		for range 200_000 {
			huge.Failures = append(huge.Failures, &layoutv1.ProbeFailure{Position: 1 << 20, Endpoint: "203.0.113.1:50051", State: "EMPTY"})
		}
		return huge, nil
	})

	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	if _, _, err := UploadFile(context.Background(), conn, testUser, bytes.NewReader(data), size, insecureOpts); err != nil {
		t.Fatalf("UploadFile: %v", err)
	}

	if n := head.countAt("Write", 0); n != 1 {
		t.Errorf("head Writes at pos 0 = %d, want 1: with no answer every chunk is written", n)
	}
	lines := strings.Split(strings.TrimSpace(logged.String()), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], "all 5 chunks count as missing") || !strings.Contains(lines[0], "larger than max") {
		t.Errorf("log = %q, want one line saying every chunk counts as missing and why", logged.String())
	}
}

// UploadFile takes Begin's answer: any other failure of its question fails
// the upload with the layout's error, and nothing is written. Here the file
// was deleted meanwhile, which writing every chunk would only have met again
// at the completion.
func TestUploadFile_Resume_AQuestionRefusedFailsTheUpload(t *testing.T) {
	_, s0, s1 := newStripes()
	conn, srv := startClusterConn(t, 64, s0, s1)
	const size = 3 * 64
	data := mkData(size)
	storeChunk(s0, s1, data, 0, 0) // an earlier attempt wrote chunk 0
	resumeAt(srv, 0, 3)
	srv.setOnComplete(func(*layoutv1.CompleteUploadRequest) (*layoutv1.CompleteUploadResponse, error) {
		return nil, status.Error(codes.NotFound, "file 7 not found")
	})

	if _, _, err := UploadFile(context.Background(), conn, testUser, bytes.NewReader(data), size, insecureOpts); status.Code(err) != codes.NotFound {
		t.Fatalf("UploadFile = %v, want the layout's NotFound", err)
	}
	for _, u := range allUnits(s0, s1) {
		if n := u.count("Write"); n != 0 {
			t.Errorf("a unit got %d Writes, want none", n)
		}
	}
}
