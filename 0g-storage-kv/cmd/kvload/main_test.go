package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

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
	if code != exitOK {
		t.Fatalf("kvload %s: exit %d\n%s%s", strings.Join(args, " "), code, out, errOut)
	}
	return out
}

// owner10 is kvtest's account 10 as -owner takes it.
var owner10 = kvexample.Account(10).String()

// GO-38: no command, an unknown one, a missing flag, a key on the command
// line and a readable key file are usage errors, exit 2, before any call;
// no message shows the key. A -relayer that is not a relayer's root URL, or
// plaintext to a host that is not loopback, is one too.
func TestUsage(t *testing.T) {
	t.Setenv(keyEnv, "")
	code, _, errOut := kvload(t)
	if code != exitUsage || !strings.Contains(errOut, "create|put|get|outcome|status|cleanup|version") {
		t.Errorf("kvload: exit %d, %q; want 2 listing the commands", code, errOut)
	}
	k := kvexample.Key(10)
	for _, c := range []struct {
		args []string
		says string
	}{
		{[]string{"nope"}, "nope"},
		{[]string{"put", "-insecure", "-name", "s", "-k", "k"}, "-owner"},
		{[]string{"put", "-insecure", "-owner", "nope", "-name", "s", "-k", "k"}, "-owner"},
		{[]string{"put", "-insecure", "-owner", owner10, "-k", "k"}, "-name"},
		{[]string{"get", "-insecure", "-owner", owner10, "-name", "s"}, "-k"},
		{[]string{"outcome", "-insecure", "-owner", owner10, "-name", "s"}, "-position"},
		{[]string{"cleanup", "-insecure", "-owner", owner10}, "-relayer"},
		{[]string{"cleanup", "-insecure", "-owner", owner10, "-relayer", "relayer.example"}, "-relayer"},
		{[]string{"cleanup", "-insecure", "-owner", owner10, "-relayer", "http://relayer.example"}, "-relayer"},
		{[]string{"cleanup", "-insecure", "-owner", owner10, "-relayer", "https://relayer.example/v1"}, "-relayer"},
		{[]string{"cleanup", "-insecure", "-owner", owner10, "-relayer", "https://relayer.example/?x=1"}, "-relayer"},
		{[]string{"cleanup", "-insecure", "-owner", owner10, "-relayer", "https://relayer.example/#x"}, "-relayer"},
		{[]string{"cleanup", "-insecure", "-owner", owner10, "-relayer", "https://u:p@relayer.example"}, "-relayer"},
		{[]string{"status", "-insecure", "-owner", owner10, "-key", keyHex(k)}, "leaked"},
		{[]string{"status", "-insecure", "-owner", owner10, "-key", keyFile(t, k, 0o644)}, "chmod 600"},
	} {
		code, _, errOut := kvload(t, c.args...)
		if code != exitUsage || !strings.Contains(errOut, c.says) || strings.Contains(errOut, keyHex(k)[2:]) {
			t.Errorf("kvload %v: exit %d, %q; want 2 naming %s, never the key", c.args, code, errOut, c.says)
		}
	}
}
