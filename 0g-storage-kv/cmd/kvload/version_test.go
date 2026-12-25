package main

import (
	"strings"
	"testing"
)

// GO-41: kvload version prints the build's version, which a release build
// sets (deploy/release.sh, by -ldflags -X), alone on stdout; the usage names
// it.
func TestVersionPrintsTheBuildsVersion(t *testing.T) {
	defer func(v string) { Version = v }(Version)
	Version = "v9.8.7"
	if out := mustKvload(t, "version"); out != "v9.8.7\n" {
		t.Errorf("kvload version printed %q, want %q", out, "v9.8.7\n")
	}
	if _, _, errOut := kvload(t); !strings.Contains(errOut, "|version") {
		t.Errorf("kvload's usage lacks version: %q", errOut)
	}
}

// GO-41: an unreleased build says it is one: dev.
func TestTheVersionIsDevUnlessTheReleaseSetsIt(t *testing.T) {
	if Version != "dev" {
		t.Errorf("Version = %q, want dev in a build without -ldflags", Version)
	}
}

// GO-41: kvload version takes no arguments: one is a usage error.
func TestVersionTakesNoArguments(t *testing.T) {
	code, out, errOut := kvload(t, "version", "extra")
	if code != exitUsage || out != "" || !strings.Contains(errOut, "kvload version") {
		t.Errorf("kvload version extra: exit %d, stdout %q, stderr %q; want 2 naming the command", code, out, errOut)
	}
}
