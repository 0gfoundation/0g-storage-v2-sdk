package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// GO-42
// TestTheGuideMatchesTheTool pins the module's README to the SDK and the
// tool: every kvload command it names is one, it teaches Dial, its options,
// direct writes, MaxResends, Cleanup and a pending position, the node's
// account an owner grants before the operator follows it, Status' wait, and its halts
// section gives the owner's storage client steps for a record that halted
// its stream, which the SDK never deletes (K4, K10). It names no IP but
// loopback's.
func TestTheGuideMatchesTheTool(t *testing.T) {
	b, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	guide := string(b)
	words := regexp.MustCompile(`\bkvload ([a-z-]+)`).FindAllStringSubmatch(guide, -1)
	if len(words) == 0 {
		t.Error("the guide names no kvload command")
	}
	for _, w := range words {
		if _, ok := commands[w[1]]; !ok {
			t.Errorf("the guide names kvload %s, which is no command", w[1])
		}
	}
	for _, want := range []string{
		"sdk.Dial(", "sdk.Options{", "Uploader:", "MaxResends", "Cleanup(", "pending <position>",
		"uploads -label zg-kv", "delete -label zg-kv -expect-file-id",
		// DK-02: both steps for a node to replay an owner.
		"c.Account()", "client grant-log-reader -reader <node account id> -label zg-kv", "follow",
		// K8: Status says why the node waits on the owner.
		"Status.Wait", "not_a_log_reader", "owner_cannot_pay",
	} {
		if !strings.Contains(guide, want) {
			t.Errorf("the guide never says %q", want)
		}
	}
	for _, ip := range regexp.MustCompile(`\b\d{1,3}(\.\d{1,3}){3}\b`).FindAllString(guide, -1) {
		if ip != "127.0.0.1" {
			t.Errorf("the guide names the IP %s", ip)
		}
	}
}

// TestTheInstallLineNamesTheRelease pins Install's go get to the release the
// module ships in, the version go.mod requires 0g-storage-common at: a
// release commit that misses it fails here, not at publish.sh's check of the
// public copy after the tags are pushed.
func TestTheInstallLineNamesTheRelease(t *testing.T) {
	b, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	mod, err := os.ReadFile("../../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`\n\t\S+/0g-storage-common (v\S+)\n`).FindSubmatch(mod)
	if m == nil {
		t.Fatal("go.mod never requires 0g-storage-common")
	}
	lines := regexp.MustCompile(`\ngo get github\.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/\S*@(\S+)\n`).FindAllSubmatch(b, -1)
	if len(lines) == 0 {
		t.Error("Install never goes get the KV SDK at a version")
	}
	for _, l := range lines {
		if string(l[1]) != string(m[1]) {
			t.Errorf("Install names %s, but the release is %s, the version go.mod requires 0g-storage-common at", l[1], m[1])
		}
	}
}
