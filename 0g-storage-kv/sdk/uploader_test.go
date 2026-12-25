package sdk_test

import (
	"context"
	"errors"
	"fmt"
	"io"
)

// fakeUploader is the caller's storage client: it records each labelled
// upload and answers fileID, or err, and each delete, answering failOn's
// error for its data hash.
type fakeUploader struct {
	fileID  uint64
	err     error
	uploads []uploadCall
	failOn  map[[32]byte]error
	deletes []deleteCall
}

type deleteCall struct {
	label    string
	dataHash [32]byte
	expected uint64
}

type uploadCall struct {
	owner, label string
	data         []byte
	size         int64
}

func (u *fakeUploader) UploadLabelled(_ context.Context, owner string, label []byte, r io.ReaderAt, size int64) (uint64, error) {
	data := make([]byte, size)
	if _, err := r.ReadAt(data, 0); err != nil && !errors.Is(err, io.EOF) {
		return 0, err
	}
	u.uploads = append(u.uploads, uploadCall{owner: owner, label: string(label), data: data, size: size})
	return u.fileID, u.err
}

func (u *fakeUploader) DeleteLabelled(_ context.Context, label []byte, dataHash []byte, expectedFileID uint64) error {
	var h [32]byte
	if copy(h[:], dataHash) != len(h) || len(dataHash) != len(h) {
		return fmt.Errorf("fakeUploader: a data hash of %d bytes", len(dataHash))
	}
	if err := u.failOn[h]; err != nil {
		return err
	}
	u.deletes = append(u.deletes, deleteCall{label: string(label), dataHash: h, expected: expectedFileID})
	return nil
}
