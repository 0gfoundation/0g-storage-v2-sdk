package testcert_test

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"testing"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/testcert"
)

// GO-01 (support): the certificate serves TLS on 127.0.0.1; its pool trusts
// it and an empty pool does not.
func TestCertServesLoopbackTLS(t *testing.T) {
	cert, pool, pemCert := testcert.Cert(t)
	if len(pemCert) == 0 {
		t.Fatal("empty PEM")
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				_ = c.(*tls.Conn).Handshake()
				c.Close()
			}()
		}
	}()

	trusted := x509.NewCertPool()
	if !trusted.AppendCertsFromPEM(pemCert) {
		t.Fatal("PEM does not parse")
	}
	for _, roots := range []*x509.CertPool{pool, trusted} {
		c, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{RootCAs: roots, ServerName: "127.0.0.1"})
		if err != nil {
			t.Fatalf("trusted handshake: %v", err)
		}
		c.Close()
	}

	_, err = tls.Dial("tcp", ln.Addr().String(), &tls.Config{RootCAs: x509.NewCertPool(), ServerName: "127.0.0.1"})
	var unknown x509.UnknownAuthorityError
	if !errors.As(err, &unknown) {
		t.Fatalf("empty pool: want an x509 unknown-authority error, got %v", err)
	}
}
