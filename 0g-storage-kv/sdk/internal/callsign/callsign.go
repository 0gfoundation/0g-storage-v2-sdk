// Package callsign signs a KV instance's calls with the caller's storage
// key (kv-remote-access-design.md §4, §10): one KVCall statement per call,
// over the bytes of its first message, sent as the four x-0g-* entries. It
// also reads what a guarded instance's refusals say back. The SDK signs at
// its call sites with it, and sdktest's raw calls do too.
package callsign

import (
	"crypto/ecdsa"
	"errors"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
)

// Signer signs calls for one instance under one domain, at its clock plus
// the skew the instance's refusals set.
type Signer struct {
	key      *ecdsa.PrivateKey
	domain   relayauth.Domain
	instance common.Address
	now      func() time.Time

	mu   sync.Mutex
	skew time.Duration // the instance's clock ahead of now
}

// New checks the key, the domain and the instance's operator address: a
// secp256k1 key whose scalar is in range, a domain naming a chain and a
// StoragePayouts, and an address. No error quotes the key.
func New(key *ecdsa.PrivateKey, domain relayauth.Domain, instance common.Address) (*Signer, error) {
	if key == nil || key.D == nil || key.Curve == nil {
		return nil, errors.New("kv: WithKey needs a key")
	}
	s256 := crypto.S256().Params()
	if p := key.Curve.Params(); p.N.Cmp(s256.N) != 0 || p.P.Cmp(s256.P) != 0 || p.B.Cmp(s256.B) != 0 {
		return nil, errors.New("kv: the key is not a secp256k1 key")
	}
	k, err := crypto.ToECDSA(crypto.FromECDSA(key))
	if err != nil {
		return nil, errors.New("kv: the key is not a valid secp256k1 private key")
	}
	if domain.ChainID == 0 || domain.VerifyingContract == (common.Address{}) {
		return nil, errors.New("kv: the signing domain needs a chain id and a StoragePayouts address")
	}
	if instance == (common.Address{}) {
		return nil, errors.New("kv: a key needs the instance's operator address, which Status answers as operator")
	}
	return &Signer{key: k, domain: domain, instance: instance, now: time.Now}, nil
}

// signedAt is the signing clock's Unix seconds.
func (s *Signer) signedAt() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return uint64(s.now().Add(s.skew).Unix())
}

// correct sets the skew to date less the signing clock.
func (s *Signer) correct(date time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.skew = date.Sub(s.now())
}
