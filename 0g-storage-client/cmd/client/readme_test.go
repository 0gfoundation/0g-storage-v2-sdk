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
		// An email is optional: without one the balance alone says from when
		// unpaid files may be erased.
		"its files may be erased from", "no email is bound",
		// A wallet's user binds one, and email_required's row says how.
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

// TestTheGuideTeachesPrivateReads pins the client README to private reads:
// files are private to their account until published or shared, and every
// download goes through a relayer to hot nodes; storage nodes and hot
// providers still hold the bytes in plaintext; the whole download is checked
// and a range read trusts the hot node; nothing teaches files public by
// default, a free download or a manifest of positions.
func TestTheGuideTeachesPrivateReads(t *testing.T) {
	b, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	guide := strings.Join(strings.Fields(string(b)), " ")
	for _, want := range []string{
		"Files are private to their account", "not found, or not readable with this key",
		"hold the bytes in plaintext", "sees every file that is downloaded",
		"trusts the hot node", "NO_HOT_NODE", "relayclient.ErrNoDownloads",
		"billed as a download",
	} {
		if !strings.Contains(guide, want) {
			t.Errorf("the guide never says %q", want)
		}
	}
	if m := regexp.MustCompile(`-hot\b|download -manifest|positions=\[|free download|Downloads are free|Files are public|Anyone can download|where each chunk was stored`).FindString(guide); m != "" {
		t.Errorf("the guide still teaches %q", m)
	}
}

// TestTheGuideDownloadsWithAKeyAGrantOrNeither pins the client README's
// download to its three readers: a key of the file's account, a grant
// shared for it, or neither for a public file (-owner naming who pays); the
// listing's visibility; and the refusals only a reader from outside the
// account meets, with the hints the CLI prints for them.
func TestTheGuideDownloadsWithAKeyAGrantOrNeither(t *testing.T) {
	b, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	guide := strings.Join(strings.Fields(string(b)), " ")
	for _, want := range []string{
		"./client download -grant <grant> -hash <hash> -out photo.jpg",
		"./client download -owner <account id> -hash <hash> -out photo.jpg",
		"Without `-user-key` the download is anonymous",
		"visibility=private", "visibility=public", "visibility=object",
		"paidBy=<account id>", "paidBy=readers",
		"OWNER_CANNOT_PAY", hintOwnerCannotPay, hintNotFound, hintBadGrant, "READER_PAYS", hintReaderPays,
		"HOT_BUSY", "waits up to 3 minutes for a live hot node", "`Retry-After`",
	} {
		if !strings.Contains(guide, want) {
			t.Errorf("the guide never says %q", want)
		}
	}
}

// TestTheGuideSharesAndPublishes pins the client README's sharing: share
// prints a grant and its link, end-links its cutoff and the clock-behind
// warning, publish the public link, upload -public what a failed publish
// leaves; another account's pay-for, the publish by its agreement and its
// stop-paying; the outside readers' bill and the browser's unverified bytes;
// and the relayclient calls behind each verb.
func TestTheGuideSharesAndPublishes(t *testing.T) {
	b, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	guide := strings.Join(strings.Fields(string(b)), " ")
	for _, want := range []string{
		"## Share and publish",
		"./client share -user-key user.key -hash <hash>", "# grant=", "# link=", "# expiresAt=",
		"./client end-links -user-key user.key -hash <hash>", "links signed at or before",
		"client: end-links: warning:",
		"./client publish -user-key user.key -hash <hash>", "./client publish -user-key user.key -object -hash <id>",
		"./client publish -user-key user.key -hash <hash> -paid-by owner", "each reader pays for its own downloads",
		"the account pays for its downloads", "client: publish: a reader runs client download -hash <hash> -owner <account id> -user-key <its key>",
		"?owner=", "./client unpublish -user-key user.key -hash <hash>",
		"./client upload -user-key user.key -file photo.jpg -public -paid-by owner", "is stored and private",
		"never `share -object`", "unverified", "storage.publish", "set an account budget",
		"`SetPublic(ctx, dataHash, public, payer...)`", "`PublishObject(ctx, objectID, payer...)`", "`transfer.OwnerPays`", "`EndLinks(ctx, dataHash)`",
		"`Share(ctx, dataHash, expiresIn)`", "`ShareObject(ctx, objectID, expiresIn)`",
		"Options.ShareExpiry", "relayclient.ErrShareExpiry",
		"./client pay-for -user-key payer.key -hash <hash> -owner <account id>", "# agreement=",
		"./client publish -user-key user.key -hash <hash> -paid-by <agreement>", "pays for its downloads",
		"./client stop-paying -user-key payer.key -hash <hash> -owner <account id>", "each reader pays for its own", "PAYER_SIGNATURE_INVALID",
		"`PayForDownloads(ctx, owner, dataHash, object)`", "`StopPaying(ctx, owner, dataHash)`", "`relayauth.ParsePayer`",
	} {
		if !strings.Contains(guide, want) {
			t.Errorf("the guide never says %q", want)
		}
	}
}

// TestTheGuideTeachesLabelsAndUploadGrants pins the client README to
// labels and upload grants: upload -owner and -label, the label on
// file-status and delete with the file id it expects, list showing
// unlabelled files only, the grant verbs and uploads, their refusals, and
// the relayclient calls behind them.
func TestTheGuideTeachesLabelsAndUploadGrants(t *testing.T) {
	b, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	guide := strings.Join(strings.Fields(string(b)), " ")
	for _, want := range []string{
		"## Labels and upload grants",
		"./client upload -user-key writer.key -file report.pdf -owner <account id> -label inbox",
		"./client file-status -user-key user.key -hash <hash> -label inbox",
		"./client delete -user-key user.key -hash <hash> -label inbox -expect-file-id 12",
		"./client grant -user-key user.key -grantee <account id> -label inbox -daily-cap 1073741824",
		"./client revoke -user-key user.key -grantee <account id> -label inbox",
		"./client grants -user-key user.key", "./client uploads -user-key user.key -label inbox",
		"unlabelled files only", "an owner or admin", "NO_UPLOAD_GRANT", "UPLOAD_GRANT_CAP",
		"`UploadFileAs(ctx, r, size, transfer.As{Owner, Label})`", "`DeleteFile(ctx, label, dataHash, expectedFileID)`",
		"`GrantUpload(ctx, grantee, label, dailyByteCap)`", "`RevokeUpload(ctx, grantee, label)`",
		"`ListUploadGrants(ctx)`", "`ListUploads(ctx, label, from, limit)`",
	} {
		if !strings.Contains(guide, want) {
			t.Errorf("the guide never says %q", want)
		}
	}
}

// DK-02: TestTheGuideTeachesLogReaders pins the client README to log-reader
// grants: the three verbs, the relayclient calls behind them, what a
// reader's keys may do, billed to the owner, and the refusal a reader not
// granted meets.
func TestTheGuideTeachesLogReaders(t *testing.T) {
	b, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	guide := strings.Join(strings.Fields(string(b)), " ")
	for _, want := range []string{
		"./client grant-log-reader -user-key user.key -reader <account id> -label zg-kv",
		"./client log-readers -user-key user.key",
		"./client revoke-log-reader -user-key user.key -reader <account id> -label zg-kv",
		"`GrantLogReader(ctx, reader, label)`", "`RevokeLogReader(ctx, reader, label)`", "`ListLogReaders(ctx)`",
		"billed to your account", "NOT_A_LOG_READER",
	} {
		if !strings.Contains(guide, want) {
			t.Errorf("the guide never says %q", want)
		}
	}
}

// RM-04: TestTheInstallLinesNameOneRelease pins Install to a single release:
// the archive, the source checkout and the library's go get name one version.
// go get takes the library's packages, transfer, relayclient and register,
// which records every go.sum entry their imports need. The version is the one
// go.mod requires 0g-storage-common at, so Install moves with each release.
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
		t.Errorf("Install names %v, but the release is %s, the version go.mod requires 0g-storage-common at", versions, want)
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
