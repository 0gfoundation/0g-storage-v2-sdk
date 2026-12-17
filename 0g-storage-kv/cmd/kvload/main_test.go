package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/kvexample"
)

// kvload runs the tool with args and returns its exit status and output.
func kvload(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := run(context.Background(), args, &out, &errOut)
	return code, out.String(), errOut.String()
}

// mustKvload is kvload that fails t unless the tool exits 0; it returns
// stdout.
func mustKvload(t *testing.T, args ...string) string {
	t.Helper()
	code, out, errOut := kvload(t, args...)
	if code != 0 {
		t.Fatalf("kvload %s: exit %d\n%s%s", strings.Join(args, " "), code, out, errOut)
	}
	return out
}

// operator is the instance's operator, as its Status names it.
func operator(t *testing.T, i *kvexample.Instance) string {
	t.Helper()
	st, err := kvinstancev1.NewInstanceClient(i.Conn()).Status(context.Background(), &kvinstancev1.StatusRequest{})
	if err != nil {
		t.Fatal(err)
	}
	return st.GetOperator()
}

// A missing or malformed flag, or an unknown command, is a usage error,
// exit 2, naming what is wrong.
func TestUsageErrors(t *testing.T) {
	for _, c := range []struct {
		args []string
		says string
	}{
		{nil, "usage"},
		{[]string{"nope"}, "nope"},
		{[]string{"create-stream"}, "-name"},
		{[]string{"create-stream", "-insecure", "-instance", "a:1,b:2", "-name", "x"}, "-instance"},
		{[]string{"grant", "-stream", "00"}, "-stream"},
		{[]string{"grant", "-stream", strings.Repeat("ab", 16), "-writer", "bob"}, "-writer"},
		{[]string{"grant", "-stream", strings.Repeat("ab", 16), "-writer", "0x" + strings.Repeat("ab", 20)}, "-writer"},
		{[]string{"cap", "-stream", strings.Repeat("ab", 16), "-writer", "bob", "-clear"}, "-writer"},
		{[]string{"put", "-stream", strings.Repeat("ab", 16)}, "-key"},
		{[]string{"get", "-stream", strings.Repeat("ab", 16), "-key", "k", "-bogus"}, "bogus"},
		{[]string{"bank", "-stream", strings.Repeat("ab", 16), "-accounts", "1"}, "-accounts"},
		{[]string{"bank", "-stream", strings.Repeat("ab", 16), "-initial", "0"}, "-initial"},
		{[]string{"counter", "-stream", strings.Repeat("ab", 16), "-workers", "0"}, "-workers"},
	} {
		code, _, errOut := kvload(t, c.args...)
		if code != 2 || !strings.Contains(errOut, c.says) {
			t.Errorf("kvload %v: exit %d, %q; want 2 naming %s", c.args, code, errOut, c.says)
		}
	}
}

// A stream id is 32 hex digits, with or without 0x.
func TestParseStream(t *testing.T) {
	want := [16]byte{0xab, 15: 0xcd}
	for _, s := range []string{"ab0000000000000000000000000000cd", "0xab0000000000000000000000000000cd"} {
		if got, err := parseStream(s); err != nil || got != want {
			t.Errorf("parseStream(%q) = %x, %v; want %x", s, got, err, want)
		}
	}
	for _, s := range []string{"", "ab", "0x" + strings.Repeat("zz", 16), strings.Repeat("ab", 17)} {
		if _, err := parseStream(s); err == nil {
			t.Errorf("parseStream(%q) passed", s)
		}
	}
}
