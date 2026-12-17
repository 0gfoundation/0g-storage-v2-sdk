package tomlconf

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A secret file loads trimmed only when it is mode 0600 and not blank, and
// no refusal echoes its contents.
func TestReadSecret(t *testing.T) {
	dir := t.TempDir()
	put := func(name, body string, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if got, err := ReadSecret(put("ok", " s3cret\n", 0o600)); err != nil || got != "s3cret" {
		t.Fatalf("ReadSecret = %q, %v; want s3cret", got, err)
	}
	for _, c := range []struct {
		file, body string
		mode       os.FileMode
		want       string
	}{
		{"loose", "s3cret", 0o640, "0600"}, {"blank", " \n", 0o600, "empty"},
	} {
		_, err := ReadSecret(put(c.file, c.body, c.mode))
		if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%s: err = %v, want it to say %q and never the secret", c.file, err, c.want)
		}
	}
	if _, err := ReadSecret(filepath.Join(dir, "absent")); err == nil {
		t.Error("an absent file read")
	}
}
