package tomlconf

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

// ReadSecret reads the secret in the file at path, trimmed: a key, a
// password, a token a config names by file so it need never live in the
// config itself. The file must be mode 0600 (no group or other bit), so a
// secret other users can read never loads, and must hold more than space.
// No error echoes the file's contents; the mode and empty refusals name no
// path either (the caller names the file by its config key), while a stat or
// read error is the os package's, path and all.
func ReadSecret(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return "", fmt.Errorf("the file must be mode 0600 (readable only by its owner), got %s", perm)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	s := strings.TrimSpace(string(b))
	if s == "" {
		return "", errors.New("the file is empty")
	}
	return s, nil
}
