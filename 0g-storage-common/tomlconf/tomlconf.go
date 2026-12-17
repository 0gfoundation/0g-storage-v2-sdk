// Package tomlconf holds what the services' TOML configs share
// (config-conventions.md): the layout's and the relayer's config packages
// name the keys go-toml's errors are about here.
package tomlconf

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// NameKeys names the keys go-toml's errors are about, which its messages do
// not: an unknown key's error lists every unknown key, and an error it places
// on a `key = value` line (a string where an integer belongs, a float, an
// integer past int64) names that key, under the last section header above
// it. Any other error passes through. doc is the decoded text.
func NameKeys(doc []byte, err error) error {
	var strict *toml.StrictMissingError
	if errors.As(err, &strict) {
		keys := make([]string, len(strict.Errors))
		for i, e := range strict.Errors {
			keys[i] = strings.Join(e.Key(), ".")
		}
		return fmt.Errorf("unknown key(s): %s", strings.Join(keys, ", "))
	}
	var de *toml.DecodeError
	if !errors.As(err, &de) {
		return err
	}
	row, _ := de.Position()
	lines := strings.Split(string(doc), "\n")
	if row < 1 || row > len(lines) {
		return err
	}
	m := keyLine.FindStringSubmatch(lines[row-1])
	if m == nil {
		return err
	}
	key := m[1]
	for i := row - 2; i >= 0; i-- {
		if h := headerLine.FindStringSubmatch(lines[i]); h != nil {
			key = h[1] + "." + key
			break
		}
	}
	return fmt.Errorf("%s: %w", key, err)
}

var (
	keyLine    = regexp.MustCompile(`^\s*([A-Za-z0-9_.-]+)\s*=`)
	headerLine = regexp.MustCompile(`^\s*\[\[?\s*([A-Za-z_][A-Za-z0-9_.-]*)\s*\]\]?\s*(#.*)?$`)
)
