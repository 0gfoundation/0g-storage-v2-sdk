package main

import (
	"crypto/tls"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/fakenode"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/testcert"
)

// GO-38: TLS is the default; -ca names the roots that verify the node, and
// goes with no -insecure.
func TestKvloadVerifiesTheNodeWithCA(t *testing.T) {
	cert, _, pemCert := testcert.Cert(t)
	n := &fakenode.Node{Get: func(*kvinstancev1.GetRequest) ([]*kvinstancev1.GetPart, error) {
		return []*kvinstancev1.GetPart{{Found: true, Version: 1, Applied: 2, Size: 1, Data: []byte("v")}}, nil
	}}
	addr := fakenode.Start(t, n, grpc.Creds(credentials.NewTLS(&tls.Config{Certificates: []tls.Certificate{cert}})))
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pemCert, 0o644); err != nil {
		t.Fatal(err)
	}
	args := append([]string{"get", "-node", addr, "-owner", owner10, "-name", "s", "-k", "k"}, keyFlags(t)...)
	if out := mustKvload(t, append(args, "-ca", ca)...); out != "v\n" {
		t.Fatalf("get printed %q", out)
	}
	if code, _, errOut := kvload(t, args...); code != exitFailed || !strings.Contains(errOut, "x509") || strings.Contains(errOut, "-insecure") {
		t.Fatalf("against the system roots: exit %d, %q; want a verification failure, which no -insecure fixes", code, errOut)
	}
	if code, _, errOut := kvload(t, append(args, "-ca", ca, "-insecure")...); code != exitUsage || !strings.Contains(errOut, "-ca") {
		t.Fatalf("-ca with -insecure: exit %d, %q", code, errOut)
	}
	if code, _, errOut := kvload(t, append(args, "-ca", filepath.Join(t.TempDir(), "none.pem"))...); code != exitUsage || !strings.Contains(errOut, "-ca") {
		t.Fatalf("-ca naming no file: exit %d, %q", code, errOut)
	}
}
