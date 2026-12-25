package main

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"os"
)

// transport is the flags that secure every call: TLS verified against the
// system roots or -ca's, or plaintext to loopback with -insecure.
type transport struct {
	ca       *string
	insecure *bool
}

func newTransport(fs *flag.FlagSet) *transport {
	return &transport{
		ca:       fs.String("ca", "", "path to PEM roots that verify the node's certificate, instead of the system roots"),
		insecure: fs.Bool("insecure", false, "dial in plaintext, to a loopback address alone"),
	}
}

// options are the dial's TLS config (nil: the system roots) and whether it
// is plaintext, or the flags' problem.
func (tr *transport) options() (*tls.Config, bool, error) {
	switch {
	case *tr.ca != "" && *tr.insecure:
		return nil, false, errors.New("-ca verifies a TLS node and -insecure dials in plaintext: drop one")
	case *tr.insecure:
		return nil, true, nil
	case *tr.ca != "":
		roots, err := readRoots(*tr.ca)
		if err != nil {
			return nil, false, err
		}
		return &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}, false, nil
	}
	return nil, false, nil
}

// readRoots reads the PEM certificates in path.
func readRoots(path string) (*x509.CertPool, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("-ca: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(b) {
		return nil, fmt.Errorf("-ca %s holds no PEM certificate", path)
	}
	return roots, nil
}
