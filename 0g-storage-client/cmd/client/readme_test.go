package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// TestTheGuideTeachesTheAccountModel pins the client README to the account
// model: a key registered with client register, the account funded in the
// console and refusals read reason by reason. balance's allowance names every
// bound the layout takes, a sponsorship's cap among them, and both its top-up
// lines; a refusal's error line is told apart by path.
func TestTheGuideTeachesTheAccountModel(t *testing.T) {
	b, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	guide := string(b)
	for _, want := range []string{
		"client register -email", "client register -wallet-key", "client register -mgmt-key", "-wallet-as-key",
		// A wallet sign-up binds its email, and email_required's row says how.
		"client bind-email -wallet-key", "runs `client bind-email -wallet-key wallet.key -email <address>`",
		// An address bound with the wrong wallet moves by unbind-email, then bind-email.
		"./client unbind-email -wallet-key user.key -email ada@example.com\n# client: unbind-email:",
		"top up", "no_funds", "email_required", "runway", "not limited by a budget",
		// The erasing refusal's row: "erasing" alone is in the delete examples.
		"| `erasing` | The account's data is being erased: try again once it is done. |",
		// The allowance is the layout's: a sponsorship's cap bounds it too (D35).
		"sponsorship's cap",
		// balance's two top-up lines, with a console and without one.
		"client: balance: top up at <console>", "client: balance: top up in the 0G account console",
		// A refusal's error line differs by path; only the hint is shared.
		"402 ACCOUNT no_funds", "never says `ACCOUNT`",
		// A hot download's spent ticket, which the client renews itself.
		"TICKET_EXHAUSTED",
	} {
		if !strings.Contains(guide, want) {
			t.Errorf("the guide never says %q", want)
		}
	}
}

// TestTheInstallLinesNameOneRelease pins Install to a single release: the
// archive, the source checkout and the library's go get name one version.
// go get takes the library's packages, transfer, relayclient and register,
// which records every go.sum entry their imports need. The version is the
// release go.mod names, so Install moves with each release.
func TestTheInstallLinesNameOneRelease(t *testing.T) {
	b, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	guide := string(b)
	release := `v\d+\.\d+\.\d+(?:-[0-9A-Za-z.]+)?`
	versions := map[string]string{}
	lines := map[string]string{
		"the archive":  `\nv=(` + release + `) p=`,
		"the checkout": `git clone --branch (` + release + `) `,
	}
	for _, pkg := range libraryPackages {
		lines["the library's "+pkg] = `\ngo get ` + regexp.QuoteMeta(publicModules+"0g-storage-client/"+pkg) + `@(` + release + `)\n`
	}
	for what, re := range lines {
		m := regexp.MustCompile(re).FindStringSubmatch(guide)
		if m == nil {
			t.Errorf("Install never names %s at a release version", what)
			continue
		}
		versions[m[1]] = what
	}
	if len(versions) > 1 {
		t.Errorf("Install names more than one release: %v", versions)
	}
	if want := releaseOfSiblings(t); len(versions) == 1 && versions[want] == "" {
		t.Errorf("Install names %v, but the release is %s, the version go.mod requires 0g-storage-kv at", versions, want)
	}
}

// TestTheInstallIsPublic pins Install to the public SDK repository: the
// archives and SHA256SUMS come from its Releases page by plain HTTPS, the
// source by a clone of it and the library by its module path, with no
// GOPRIVATE and no git credentials; the TS SDK and the relayer's HTTP API
// serve Node.js and browsers.
func TestTheInstallIsPublic(t *testing.T) {
	b, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	guide := string(b)
	for _, want := range []string{
		"\ncurl -fLO https://github.com/0gfoundation/0g-storage-v2-sdk/releases/download/$v/0g-storage-$v-$p.tar.gz\n",
		"\ncurl -fLO https://github.com/0gfoundation/0g-storage-v2-sdk/releases/download/$v/SHA256SUMS\n",
		"https://github.com/0gfoundation/0g-storage-v2-sdk/releases)",
		" https://github.com/0gfoundation/0g-storage-v2-sdk\n",
		"(../0g-storage-v2-ts-sdk/README.md#from-a-browser-the-relayers-http-api)",
	} {
		if !strings.Contains(guide, want) {
			t.Errorf("Install never says %q", want)
		}
	}
	for _, gone := range []string{"GOPRIVATE", "gh auth setup-git", "gh release download", "0gfoundation/0g-storage-v2/", "0gfoundation/0g-storage-v2\n"} {
		if strings.Contains(guide, gone) {
			t.Errorf("Install still says %q", gone)
		}
	}
}

// publicModules is the path the Go SDKs are published under, from the
// public SDK repository, whatever path this copy's go.mod names.
const publicModules = "github.com/0gfoundation/0g-storage-v2-sdk/"

// libraryPackages are the client library's packages an app takes, each named
// in a go get line of its own, as any shell passes it on.
var libraryPackages = []string{"transfer", "relayclient", "register"}

// releaseOfSiblings is the release the module takes its siblings at: the
// version its go.mod requires 0g-storage-kv at.
func releaseOfSiblings(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`\n\t\S+/0g-storage-kv (v\S+)\n`).FindSubmatch(b)
	if m == nil {
		t.Fatal("go.mod never requires 0g-storage-kv")
	}
	return string(m[1])
}
