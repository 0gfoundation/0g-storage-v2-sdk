package tomlconf

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
)

// doc is the shape the tests decode into: a top-level key, a section and an
// array of tables.
type doc struct {
	Name  string `toml:"name"`
	Limit struct {
		Parts int64 `toml:"parts"`
	} `toml:"limits"`
	Nodes []struct {
		ID uint64 `toml:"id"`
	} `toml:"nodes"`
}

// decode decodes text strictly, as the configs do, and names its keys.
func decode(text string) error {
	dec := toml.NewDecoder(bytes.NewReader([]byte(text)))
	dec.DisallowUnknownFields()
	var d doc
	return NameKeys([]byte(text), dec.Decode(&d))
}

// An unknown key's error lists every unknown key, by its section.
func TestNameKeysListsUnknownKeys(t *testing.T) {
	err := decode("name = \"a\"\nnmae = \"b\"\n[limits]\nparts = 1\nprats = 2\n")
	if err == nil || err.Error() != "unknown key(s): nmae, limits.prats" {
		t.Errorf("NameKeys = %v, want unknown key(s): nmae, limits.prats", err)
	}
}

// An error go-toml places on a `key = value` line names that key, under the
// last section header above it, an array of tables' too, and keeps the
// error itself.
func TestNameKeysNamesTheKeyOnTheLine(t *testing.T) {
	for _, c := range []struct {
		text, key string
	}{
		{"name = 7\n", "name: "},
		{"name = \"a\"\n\n[limits]  # caps\n# a comment\nparts = \"many\"\n", "limits.parts: "},
		{"[limits]\nparts = 1.5\n", "limits.parts: "},
		{"[limits]\nparts = 9223372036854775808\n", "limits.parts: "},
		{"[[nodes]]\nid = 1\n[[nodes]]\nid = \"two\"\n", "nodes.id: "},
	} {
		err := decode(c.text)
		var de *toml.DecodeError
		if err == nil || !strings.HasPrefix(err.Error(), c.key) || !errors.As(err, &de) {
			t.Errorf("NameKeys(%q) = %v, want it prefixed %q, wrapping go-toml's", c.text, err, c.key)
		}
	}
}

// Any other error passes through as it came: one placed on a line that is
// not a key's, and one that is not go-toml's.
func TestNameKeysPassesOthersThrough(t *testing.T) {
	text := "[limits\nparts = 1\n"
	dec := toml.NewDecoder(strings.NewReader(text))
	var d doc
	orig := dec.Decode(&d)
	if orig == nil {
		t.Fatal("an unclosed header decoded")
	}
	if err := NameKeys([]byte(text), orig); err != orig {
		t.Errorf("NameKeys(an error on a header line) = %v, want %v as it came", err, orig)
	}
	other := errors.New("read failed")
	if err := NameKeys(nil, other); err != other {
		t.Errorf("NameKeys(%v) = %v, want it as it came", other, err)
	}
	if err := NameKeys([]byte("name = \"a\"\n"), nil); err != nil {
		t.Errorf("NameKeys(nil) = %v, want nil", err)
	}
}
