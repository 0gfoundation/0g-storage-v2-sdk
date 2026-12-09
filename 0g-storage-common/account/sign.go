package account

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
)

// A product call's headers (spec §6, the service's products.md): its unix
// time in seconds, and the product key's EIP-191 signature over
// SigningString. The key is the signer the signature recovers; no header
// names it.
const (
	TimestampHeader = "X-0G-Timestamp"
	SignatureHeader = "X-0G-Signature"
)

// ErrBadSignature is a signature that is not 65 bytes of hex with a v of 27,
// 28, 0 or 1, or that recovers no key.
var ErrBadSignature = errors.New("account: malformed signature")

// SigningString is what a product key signs for a call, as the account
// service rebuilds it: the method, the URI (the path, then ? and the raw
// query when there is one), the timestamp and the body's SHA-256 in lowercase
// hex, so the signature is good for that call alone.
func SigningString(method, uri, timestamp string, body []byte) string {
	sum := sha256.Sum256(body)
	return "0g-account|" + method + "|" + uri + "|" + timestamp + "|" + hex.EncodeToString(sum[:])
}

// Sign signs message as a wallet's personal_sign does (EIP-191): 0x and 65
// bytes in hex, v 27 or 28.
func Sign(key *ecdsa.PrivateKey, message string) (string, error) {
	sig, err := crypto.Sign(personalHash(message), key)
	if err != nil {
		return "", fmt.Errorf("account: sign: %w", err)
	}
	sig[crypto.RecoveryIDOffset] += 27
	return "0x" + hex.EncodeToString(sig), nil
}

// Signer is the address whose key signed message. sig is 65 bytes in hex,
// with or without 0x, its v 27, 28, 0 or 1; any other is ErrBadSignature.
func Signer(message, sig string) (common.Address, error) {
	raw, err := hex.DecodeString(strings.TrimPrefix(sig, "0x"))
	if err != nil || len(raw) != crypto.SignatureLength {
		return common.Address{}, ErrBadSignature
	}
	if raw[crypto.RecoveryIDOffset] >= 27 {
		raw[crypto.RecoveryIDOffset] -= 27
	}
	if raw[crypto.RecoveryIDOffset] > 1 {
		return common.Address{}, ErrBadSignature
	}
	pub, err := crypto.SigToPub(personalHash(message), raw)
	if err != nil {
		return common.Address{}, ErrBadSignature
	}
	return crypto.PubkeyToAddress(*pub), nil
}

// personalHash is EIP-191's hash of a personal message.
func personalHash(message string) []byte {
	return crypto.Keccak256([]byte(fmt.Sprintf("\x19Ethereum Signed Message:\n%d%s", len(message), message)))
}

// SignRequest signs req, whose body is body, with key at now: it signs the
// method and the URI the request is sent with, req.URL.RequestURI() (the path
// as escaped, then ? and the raw query when there is one), and sets both
// headers. The URL must not change after it, or the service refuses the
// call.
func SignRequest(req *http.Request, key *ecdsa.PrivateKey, body []byte, now time.Time) error {
	stamp := strconv.FormatInt(now.Unix(), 10)
	sig, err := Sign(key, SigningString(req.Method, req.URL.RequestURI(), stamp, body))
	if err != nil {
		return err
	}
	req.Header.Set(TimestampHeader, stamp)
	req.Header.Set(SignatureHeader, sig)
	return nil
}

// VerifyRequest checks a signed request as the account service does
// (httpapi.verifySigned at 49551b2f): it reads the body whole and puts it
// back on r, refuses a timestamp more than skew (in whole seconds) from now
// either way, and answers the address that signed the request's method, URI,
// timestamp and body, with the body. A failure reading the body is returned
// wrapped (an *http.MaxBytesError among them), a malformed signature as
// ErrBadSignature. A request changed after signing recovers another address,
// so the caller still compares the signer with the keys it knows.
func VerifyRequest(r *http.Request, now time.Time, skew time.Duration) (common.Address, []byte, error) {
	var body []byte
	if r.Body != nil {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			return common.Address{}, nil, fmt.Errorf("account: read the request body: %w", err)
		}
		body = b
		r.Body = io.NopCloser(bytes.NewReader(body))
	}
	stamp := r.Header.Get(TimestampHeader)
	ts, err := strconv.ParseInt(stamp, 10, 64)
	secs := int64(skew / time.Second)
	if n := now.Unix(); err != nil || ts < n-secs || ts > n+secs {
		return common.Address{}, nil, fmt.Errorf("account: %s %q is not a unix time within %s of %d", TimestampHeader, stamp, skew, n)
	}
	signer, err := Signer(SigningString(r.Method, r.URL.RequestURI(), stamp, body), r.Header.Get(SignatureHeader))
	if err != nil {
		return common.Address{}, nil, err
	}
	return signer, body, nil
}
