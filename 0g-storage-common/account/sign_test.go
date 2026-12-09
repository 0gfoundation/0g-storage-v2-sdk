package account

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
)

// testKey is the well-known example key, whose address is testAddr; RFC 6979
// makes its signatures reproducible, so the tests pin them.
var (
	testKey  = crypto.ToECDSAUnsafe(common.FromHex("4c0883a69102937d6231471b5dbb6204fe5129617082792ae468d01a3f362318"))
	testAddr = common.HexToAddress("0x2c7536E3605D9C16a7a3D7b1898e529396a65c23")
)

// newRequest is a request as a client builds it; a body of "" is none.
func newRequest(t *testing.T, method, url, body string) *http.Request {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, r)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

// The signing string is the service's: its own vector, and a call without a
// body signs the empty body's hash.
func TestSigningStringMatchesTheService(t *testing.T) {
	const want = "0g-account|POST|/v1/x?y=1|1800000000|015abd7f5cc57a2dd94b7590f04ad8084273905ee33ec5cebeae62276a97f862"
	if got := SigningString("POST", "/v1/x?y=1", "1800000000", []byte(`{"a":1}`)); got != want {
		t.Fatalf("SigningString = %q, want %q", got, want)
	}
	const emptyBody = "|e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	if got := SigningString("GET", "/v1/feed", "1", nil); !strings.HasSuffix(got, emptyBody) {
		t.Fatalf("SigningString without a body = %q, want it to end %q", got, emptyBody)
	}
}

// Sign is personal_sign as a wallet makes it, v 27 or 28. Signer recovers the
// signer with or without 0x and with v 27, 28, 0 or 1; anything else, a
// well-formed signature that recovers no key included, is ErrBadSignature.
func TestSignIsPersonalSign(t *testing.T) {
	const (
		msg  = "0g-account|GET|/v1/keys/0x2c7536e3605d9c16a7a3d7b1898e529396a65c23|1800000000|e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
		want = "0x5d0a99f81894771b2184b164eb8e958ddb78aa7da19a89599cf673a3cb806f3208ab3d676560b2dcb3169e06f9e7af674997debc32d95b2f6a76cfd5b3daacbe1b"
	)
	sig, err := Sign(testKey, msg)
	if err != nil || sig != want {
		t.Fatalf("Sign = %s, %v; want %s", sig, err, want)
	}
	for name, s := range map[string]string{
		"as signed":  sig,
		"v 0":        sig[:len(sig)-2] + "00",
		"without 0x": strings.TrimPrefix(sig, "0x"),
	} {
		if got, err := Signer(msg, s); err != nil || got != testAddr {
			t.Errorf("Signer, %s = %s, %v; want %s", name, got.Hex(), err, testAddr.Hex())
		}
	}
	for name, s := range map[string]string{
		"cut to 128 characters": sig[:128],
		"not hex":               "0x" + strings.Repeat("zz", 65),
		"v 29":                  sig[:len(sig)-2] + "1d",
		"empty":                 "",
		"recovering no key":     "0x" + strings.Repeat("00", 64) + "1b", // r and s 0, v 27
	} {
		if _, err := Signer(msg, s); !errors.Is(err, ErrBadSignature) {
			t.Errorf("Signer, %s = %v; want ErrBadSignature", name, err)
		}
	}
}

// SignRequest signs the method and the URI the request goes out with (its
// path, then ? and the raw query), at a timestamp in unix seconds.
// VerifyRequest answers the signer and the body, put back on the request,
// within the skew either way; a body changed after signing does not verify
// as the key, and a timestamp one second past the skew not at all.
func TestSignRequestSignsTheURIAsSent(t *testing.T) {
	signedAt := time.Unix(1_800_000_000, 0)
	const skew = 300 * time.Second

	feed := newRequest(t, http.MethodGet, "http://acct.example/v1/feed?after=5&wait_ms=25000", "")
	if err := SignRequest(feed, testKey, nil, signedAt); err != nil {
		t.Fatal(err)
	}
	if got := feed.Header.Get("X-0G-Timestamp"); got != "1800000000" {
		t.Errorf("X-0G-Timestamp = %q, want 1800000000", got)
	}
	const wantSig = "0x8523801901ee42d6f6d6993141662bba4259b5258f05b2e0bf96697f6888214353e20c7eb55cf8a3a2a3cf9f946bd672834da41af8d77004a8c82e6796dc92041b"
	if got := feed.Header.Get("X-0G-Signature"); got != wantSig {
		t.Errorf("X-0G-Signature = %s, want %s", got, wantSig)
	}
	got, body, err := VerifyRequest(feed, signedAt.Add(skew), skew)
	if err != nil || got != testAddr || len(body) != 0 {
		t.Fatalf("VerifyRequest 300 s later = %s, %q, %v; want %s and no body", got.Hex(), body, err, testAddr.Hex())
	}
	for _, at := range []time.Time{signedAt.Add(skew + time.Second), signedAt.Add(-skew - time.Second)} {
		if got, _, err := VerifyRequest(feed, at, skew); err == nil {
			t.Errorf("VerifyRequest %s from the signing = %s, want an error", at.Sub(signedAt), got.Hex())
		}
	}

	usage := newRequest(t, http.MethodPost, "http://acct.example/v1/usage", `{"items":[]}`)
	if err := SignRequest(usage, testKey, []byte(`{"items":[]}`), signedAt); err != nil {
		t.Fatal(err)
	}
	got, body, err = VerifyRequest(usage, signedAt, skew)
	if err != nil || got != testAddr || string(body) != `{"items":[]}` {
		t.Fatalf("VerifyRequest of the usage call = %s, %q, %v; want %s and its body", got.Hex(), body, err, testAddr.Hex())
	}
	if again, err := io.ReadAll(usage.Body); err != nil || string(again) != `{"items":[]}` {
		t.Fatalf("the body put back reads %q, %v", again, err)
	}
	usage.Body = io.NopCloser(strings.NewReader(`{"items":[1]}`))
	if got, _, err := VerifyRequest(usage, signedAt, skew); err == nil && got == testAddr {
		t.Fatal("a body replaced after signing verifies as the key")
	}
}

// A body VerifyRequest cannot read is its error, wrapped: one past a
// MaxBytesReader's limit stays an *http.MaxBytesError, for a server to answer
// 413.
func TestVerifyRequestKeepsTheBodysReadError(t *testing.T) {
	signedAt := time.Unix(1_800_000_000, 0)
	r := newRequest(t, http.MethodPost, "http://acct.example/v1/usage", `{"items":[]}`)
	if err := SignRequest(r, testKey, []byte(`{"items":[]}`), signedAt); err != nil {
		t.Fatal(err)
	}
	r.Body = http.MaxBytesReader(nil, r.Body, 4)
	_, _, err := VerifyRequest(r, signedAt, 300*time.Second)
	var tooLarge *http.MaxBytesError
	if !errors.As(err, &tooLarge) || tooLarge.Limit != 4 {
		t.Errorf("VerifyRequest of a body past its limit = %v, want an *http.MaxBytesError of limit 4", err)
	}
}
