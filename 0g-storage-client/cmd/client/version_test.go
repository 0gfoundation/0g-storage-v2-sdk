package main

import (
	"bytes"
	"strings"
	"testing"
)

// client version prints the build's version, which a release build sets
// (deploy/release.sh, by -ldflags -X), alone on stdout, and succeeds; the
// usage lists the verb.
func TestVersionPrintsTheBuildsVersion(t *testing.T) {
	defer func(v string) { Version = v }(Version)
	Version = "v9.8.7"
	var stdout, stderr bytes.Buffer
	if code := run([]string{"version"}, strings.NewReader(""), &stdout, &stderr); code != 0 {
		t.Fatalf("client version: exit %d, stderr %q; want 0", code, stderr.String())
	}
	if got := stdout.String(); got != "v9.8.7\n" {
		t.Errorf("client version printed %q, want %q", got, "v9.8.7\n")
	}
	stderr.Reset()
	run([]string{"-h"}, strings.NewReader(""), &stdout, &stderr)
	if !strings.Contains(stderr.String(), "\n  client version\n") {
		t.Errorf("client -h lacks the version verb:\n%s", stderr.String())
	}
}

// An unreleased build says it is one: dev.
func TestTheVersionIsDevUnlessTheReleaseSetsIt(t *testing.T) {
	if Version != "dev" {
		t.Errorf("Version = %q, want dev in a build without -ldflags", Version)
	}
}

// client version takes no arguments: one is a usage error.
func TestVersionTakesNoArguments(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"version", "extra"}, strings.NewReader(""), &stdout, &stderr); code != 2 {
		t.Errorf("client version extra: exit %d, want 2", code)
	}
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), "usage: client version") {
		t.Errorf("client version extra: stdout %q, stderr %q; want the usage line alone", stdout.String(), stderr.String())
	}
}
