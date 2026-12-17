package sdk_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"math/big"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk/sdktest"
)

var someInstance = common.HexToAddress("0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed")

func testKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func p256Key(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// §10, test 22: plaintext is asked for by name and goes to a loopback host
// alone: an IP literal that is loopback, or localhost. Every other host, and
// an address that is not host:port, is refused when the client is made.
func TestDialTakesPlaintextToLoopbackAlone(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:7600", "127.9.9.9:1", "localhost:7600", "LocalHost:7600", "[::1]:7600"} {
		c, err := sdk.Dial(addr, sdk.WithInsecure())
		if err != nil {
			t.Errorf("Dial(%s, WithInsecure) = %v; want a client", addr, err)
			continue
		}
		_ = c.Close()
	}
	for _, addr := range []string{"example.com:7600", "10.0.0.1:7600", "0.0.0.0:7600", "[::]:7600", "localhost.example.com:7600", "kv:7600"} {
		if c, err := sdk.Dial(addr, sdk.WithInsecure()); err == nil {
			_ = c.Close()
			t.Errorf("Dial(%s, WithInsecure) made a client; want plaintext refused beyond loopback", addr)
		}
	}
	for _, addr := range []string{"127.0.0.1", "", ":7600", "unix:///tmp/kv.sock", "127.0.0.1:port"} {
		if c, err := sdk.Dial(addr); err == nil {
			_ = c.Close()
			t.Errorf("Dial(%q) made a client; want an address that is not host:port refused", addr)
		}
	}
	if _, err := sdk.Dial("127.0.0.1:7600", sdk.WithInsecure(), sdk.WithRootCAs(x509.NewCertPool())); err == nil {
		t.Error("Dial with both WithInsecure and WithRootCAs made a client; want them refused together")
	}
}

// §10: making a client connects nothing, so a host nobody listens on gives
// a client; the first call is what fails.
func TestDialConnectsNothing(t *testing.T) {
	c, err := sdk.Dial("127.0.0.1:1")
	if err != nil {
		t.Fatalf("Dial to a closed port = %v; want a client, since it connects nothing", err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
}

// §10, test 22: a key is checked when the client is made: a missing or
// malformed key, a key without the instance's address and a domain without
// a chain or a contract are refused, and no error quotes the key.
func TestWithKeyIsCheckedWhenTheClientIsMade(t *testing.T) {
	good := testKey(t)
	d := relayauth.Testnet()
	outOfRange := &ecdsa.PrivateKey{PublicKey: good.PublicKey, D: new(big.Int).Set(crypto.S256().Params().N)}
	zero := &ecdsa.PrivateKey{PublicKey: good.PublicKey, D: new(big.Int)}
	cases := map[string]sdk.DialOption{
		"no key":          sdk.WithKey(nil, d, someInstance),
		"a scalar of N":   sdk.WithKey(outOfRange, d, someInstance),
		"a zero scalar":   sdk.WithKey(zero, d, someInstance),
		"no instance":     sdk.WithKey(good, d, common.Address{}),
		"no chain id":     sdk.WithKey(good, relayauth.Domain{VerifyingContract: d.VerifyingContract}, someInstance),
		"no payouts":      sdk.WithKey(good, relayauth.Domain{ChainID: d.ChainID}, someInstance),
		"another curve's": sdk.WithKey(p256Key(t), d, someInstance),
	}
	secret := strings.ToLower(common.Bytes2Hex(crypto.FromECDSA(good)))
	for name, opt := range cases {
		if _, err := sdk.Dial("127.0.0.1:7600", sdk.WithInsecure(), opt); err == nil {
			t.Errorf("%s: Dial made a client", name)
		} else if strings.Contains(strings.ToLower(err.Error()), secret) {
			t.Errorf("%s: the error quotes the key", name)
		}
		if _, err := sdk.New(sdktest.Recording(nil), opt); err == nil {
			t.Errorf("%s: New made a client", name)
		}
	}
	c, err := sdk.Dial("127.0.0.1:7600", sdk.WithInsecure(), sdk.WithKey(good, d, someInstance))
	if err != nil {
		t.Fatalf("a good key: %v", err)
	}
	_ = c.Close()
}

// §10.1: New takes a connection its caller built, so it refuses the
// transport options, whose rules bind the connections Dial makes.
func TestNewRefusesTheTransportOptions(t *testing.T) {
	for name, opt := range map[string]sdk.DialOption{"WithInsecure": sdk.WithInsecure(), "WithRootCAs": sdk.WithRootCAs(x509.NewCertPool())} {
		if _, err := sdk.New(sdktest.Recording(nil), opt); err == nil {
			t.Errorf("New(conn, %s) made a client", name)
		}
	}
	c, err := sdk.New(sdktest.Recording(nil), sdk.WithKey(testKey(t), relayauth.Testnet(), someInstance))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("Close on New's client = %v; want nil, it closes nothing", err)
	}
}
