package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// TestTheGuideRunsAnInstanceOnAnAccount pins the KV guide's "Run your own
// instance on the testnet" to the account model: the instance's key
// registered with client register, the account paying with its runway and,
// on the testnet, funded by 0G, and writers granted by principal id.
func TestTheGuideRunsAnInstanceOnAnAccount(t *testing.T) {
	b, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	guide := string(b)
	for _, want := range []string{"client register", "-writer <principal id>", "0G funds the account", "runway"} {
		if !strings.Contains(guide, want) {
			t.Errorf("the guide never says %q", want)
		}
	}
}

// TestTheGuideGetsTheSDKAtARelease pins step 6 to a module version: go get
// of the sdk package at a release tag, which records every go.sum entry its
// imports need, with no clone of the repository and no replace directives.
// The tag is the release go.mod names, so the guide moves with each release.
func TestTheGuideGetsTheSDKAtARelease(t *testing.T) {
	b, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	guide := string(b)
	m := regexp.MustCompile(`go get ` + regexp.QuoteMeta("github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk") + `@(v\d+\.\d+\.\d+(?:-[0-9A-Za-z.]+)?)\n`).FindStringSubmatch(guide)
	if m == nil {
		t.Error("the guide never gets the SDK at a release version")
	} else if want := releaseOfSiblings(t); m[1] != want {
		t.Errorf("the guide gets the SDK at %s, but the release is %s, the version go.mod requires 0g-storage-common at", m[1], want)
	}
	for _, gone := range []string{"git clone", "replace (", "go mod edit"} {
		if strings.Contains(guide, gone) {
			t.Errorf("the guide still says %q", gone)
		}
	}
}

// TestTheGuideReachesThePublicRepository pins steps 1 and 6 to the public
// SDK repository: the archive comes from its Releases page, as the client
// README's Install fetches it, and go get takes the SDK by its public module
// path, with no GOPRIVATE and no git credentials.
func TestTheGuideReachesThePublicRepository(t *testing.T) {
	b, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	guide := string(b)
	for _, want := range []string{
		"(../0g-storage-client/README.md#install)",
		"(https://github.com/0gfoundation/0g-storage-v2-sdk/releases)",
	} {
		if !strings.Contains(guide, want) {
			t.Errorf("the guide never says %q", want)
		}
	}
	for _, gone := range []string{"GOPRIVATE", "gh auth setup-git", "0gfoundation/0g-storage-v2/"} {
		if strings.Contains(guide, gone) {
			t.Errorf("the guide still says %q", gone)
		}
	}
}

// releaseOfSiblings is the release the module takes its siblings at: the
// version its go.mod requires 0g-storage-common at.
func releaseOfSiblings(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`\n\t\S+/0g-storage-common (v\S+)\n`).FindSubmatch(b)
	if m == nil {
		t.Fatal("go.mod never requires 0g-storage-common")
	}
	return string(m[1])
}

// TestTheGuideDialsAndSigns pins the guide to the SDK's and kvload's
// transport (kv-remote-access-design.md §10, §14): TLS by default, so a
// local open instance is reached with -insecure and sdk.WithInsecure; a
// guarded one with a storage key, the instance's operator address and,
// for a private CA, its roots; and no hand-built plaintext connection.
func TestTheGuideDialsAndSigns(t *testing.T) {
	b, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	guide := string(b)
	for _, want := range []string{
		"./kvload put -insecure", "sdk.Dial(\"127.0.0.1:7600\", sdk.WithInsecure())",
		"sdk.WithKey(", "sdk.WithRootCAs(", "-user-key", "KVLOAD_USER_KEY", "-operator", "-operators", "-ca", "-chain-id",
		"## Reach an instance from other hosts", "sdk.InstanceMismatchError", "sdk.DomainMismatchError",
	} {
		if !strings.Contains(guide, want) {
			t.Errorf("the guide never says %q", want)
		}
	}
	for _, gone := range []string{"grpc.NewClient", "insecure.NewCredentials", "sdk.New(conn)", "The API is unauthenticated"} {
		if strings.Contains(guide, gone) {
			t.Errorf("the guide still says %q", gone)
		}
	}
}
