package main

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// entries fails t unless dir holds exactly want: no temporary file is left.
func entries(t *testing.T, dir string, want ...string) {
	t.Helper()
	des, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range des {
		got = append(got, e.Name())
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s holds %v, want %v", dir, got, want)
	}
}

// A download writes beside -out and puts the file there only once it is
// whole: while it runs, and after it fails, -out is what it was — absent, or
// an older file — so a killed download leaves no truncated file at -out.
func TestWriteDownloadReplacesOutOnlyOnSuccess(t *testing.T) {
	for name, old := range map[string]string{"no -out": "", "an older -out": "old file"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			out := filepath.Join(dir, "file")
			var before []string
			if old != "" {
				if err := os.WriteFile(out, []byte(old), 0o600); err != nil {
					t.Fatal(err)
				}
				before = []string{"file"}
			}
			unchanged := func(when string) {
				t.Helper()
				b, err := os.ReadFile(out)
				if old == "" && !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("%s: -out = %q, %v; want none", when, b, err)
				}
				if old != "" && string(b) != old {
					t.Errorf("%s: -out = %q, %v; want %q untouched", when, b, err, old)
				}
			}

			_, err := writeDownload(out, func(w io.Writer) error {
				if _, err := w.Write([]byte("first chunks")); err != nil {
					return err
				}
				unchanged("mid-download")
				return errors.New("chunk 3 unavailable")
			})
			if err == nil {
				t.Fatal("writeDownload succeeded with a failing download")
			}
			unchanged("after a failed download")
			entries(t, dir, before...)

			n, err := writeDownload(out, func(w io.Writer) error {
				_, err := w.Write([]byte("the whole file"))
				return err
			})
			if b, rerr := os.ReadFile(out); err != nil || n != 14 || string(b) != "the whole file" {
				t.Errorf("writeDownload = %d, %v; -out = %q, %v; want the whole file", n, err, b, rerr)
			}
			entries(t, dir, "file")
		})
	}
}
