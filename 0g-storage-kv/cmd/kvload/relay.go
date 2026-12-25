package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"google.golang.org/grpc/codes"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relaywire"
)

// maxAnswer bounds how much of a relayer's answer is read.
const maxAnswer = 64 << 10

// relayDeleter is cleanup's Uploader: it deletes files through the
// relayer's HTTP API, signed by key under domain, and uploads nothing.
// Cleanup forgets what it says it deleted, so it trusts the relayer's own
// answers alone: it follows no redirect, it checks once, before its first
// delete, that base's /v1/info names domain (so base is a relayer's API on
// the signing domain), and it counts a delete only as the relayer's
// Deletion of the expected file id or its NotFound.
type relayDeleter struct {
	base    string // the relayer's URL, with no trailing slash
	key     *ecdsa.PrivateKey
	domain  relayauth.Domain
	http    *http.Client
	checked bool // base's /v1/info named domain
}

// newRelayDeleter is a relayDeleter of base whose client follows no
// redirect: a redirected DELETE turns into a GET of another route.
func newRelayDeleter(base string, key *ecdsa.PrivateKey, domain relayauth.Domain) *relayDeleter {
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &relayDeleter{base: base, key: key, domain: domain, http: &http.Client{CheckRedirect: noRedirect}}
}

// UploadLabelled refuses: cleanup's client never writes.
func (d *relayDeleter) UploadLabelled(context.Context, string, []byte, io.ReaderAt, int64) (uint64, error) {
	return 0, errors.New("kvload: writes go through the node")
}

// DeleteLabelled is DELETE <base>/v1/files/<data hash>?label=&expectedFileId=,
// signed as a Delete of the data hash under label, after the relayer's
// check. A 2xx is deleted when its body is the relayer's Deletion of
// expectedFileID; a 404 whose body is the relayer's NotFound refusal is done
// too, since no file of the owner's has that hash and id. Any other answer
// is an error carrying its body, and a redirect's its Location.
func (d *relayDeleter) DeleteLabelled(ctx context.Context, label, dataHash []byte, expectedFileID uint64) error {
	if len(dataHash) != 32 {
		return fmt.Errorf("kvload: a data hash of %d bytes", len(dataHash))
	}
	if err := d.check(ctx); err != nil {
		return err
	}
	signedAt := uint64(time.Now().Unix())
	st := relayauth.Statement{Kind: relayauth.Delete, Label: label, DataHash: [32]byte(dataHash), SignedAt: signedAt}
	sig, err := relayauth.Sign(d.domain, st, d.key)
	if err != nil {
		return err
	}
	target := fmt.Sprintf("%s/v1/files/%x?label=%x&expectedFileId=%d", d.base, dataHash, label, expectedFileID)
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, target, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-0G-Signature", "0x"+hex.EncodeToString(sig))
	req.Header.Set("X-0G-Signed-At", strconv.FormatUint(signedAt, 10))
	a, err := d.do(req)
	if err != nil {
		return err
	}
	var del relaywire.Deletion
	var e relaywire.Error
	switch {
	case a.status/100 == 2 && json.Unmarshal(a.body, &del) == nil && uint64(del.FileID) == expectedFileID:
		return nil
	case a.status == http.StatusNotFound && json.Unmarshal(a.body, &e) == nil && e.Code == codes.NotFound.String():
		return nil
	}
	return fmt.Errorf("the relayer answered the delete of %x (file id %d) %s", dataHash, expectedFileID, a.said)
}

// check asks base's /v1/info once and requires it to name the signing
// domain: a URL that is no relayer's API, or a relayer of another chain,
// deletes nothing.
func (d *relayDeleter) check(ctx context.Context) error {
	if d.checked {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.base+"/v1/info", nil)
	if err != nil {
		return err
	}
	a, err := d.do(req)
	if err != nil {
		return err
	}
	var info relaywire.Info
	if a.status != http.StatusOK || json.Unmarshal(a.body, &info) != nil {
		return fmt.Errorf("%s is no relayer: its info answered %s", d.base, a.said)
	}
	if !info.Domain.Is(d.domain) {
		return fmt.Errorf("the relayer at %s names the signing domain %s, not %s", d.base, info.Domain, relaywire.DomainOf(d.domain))
	}
	d.checked = true
	return nil
}

// answer is a relayer's answer: its status, at most maxAnswer bytes of its
// body, and what an error names it by.
type answer struct {
	status int
	body   []byte
	said   string
}

// do sends req and reads its answer. A redirect is said with its Location,
// which kvload never follows.
func (d *relayDeleter) do(req *http.Request) (answer, error) {
	resp, err := d.http.Do(req)
	if err != nil {
		return answer{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 == 3 {
		return answer{status: resp.StatusCode, said: fmt.Sprintf("%s, a redirect to %q, which kvload never follows", resp.Status, resp.Header.Get("Location"))}, nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	if err != nil {
		return answer{}, err
	}
	return answer{status: resp.StatusCode, body: body, said: fmt.Sprintf("%s: %s", resp.Status, bytes.TrimSpace(body))}, nil
}
