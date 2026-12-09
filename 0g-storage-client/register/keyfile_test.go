package register

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestWriteKeyFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "storage.key")
	if err := WriteKeyFile(p, exampleKey(t)); err != nil {
		t.Fatal(err)
	}
	const want = "0x4c0883a69102937d6231471b5dbb6204fe5129617082792ae468d01a3f362318\n"
	check := func(when string) {
		t.Helper()
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if string(b) != want {
			t.Errorf("%s: the file holds %q, want %q", when, b, want)
		}
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("%s: the file's mode is %#o, want 0600", when, perm)
		}
	}
	check("written")
	if err := WriteKeyFile(p, newKey(t)); !errors.Is(err, fs.ErrExist) {
		t.Errorf("a second write: %v, want an error wrapping fs.ErrExist", err)
	}
	check("after a second write")
}
