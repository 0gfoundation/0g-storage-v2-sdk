package main

import (
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/relayclient"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/placement"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// refusal is an account refusal (REFUSAL_REASON_ACCOUNT): the account
// reason, when it lifts by itself (zero when only someone acting lifts it, or
// it is retried), and the console where an owner acts.
type refusal struct {
	Reason   string
	ResetsAt time.Time
	Console  string
}

// accountRefusal reads an account refusal (REFUSAL_REASON_ACCOUNT) out of err
// on either path, by placement.RefusalOf: the layout's gRPC status, or a
// relayer's answer, whose relayclient.Error rebuilds the layout's refusal.
// err may wrap either.
func accountRefusal(err error) (refusal, bool) {
	r, ok := placement.RefusalOf(err)
	if !ok || r.GetReason() != layoutv1.RefusalReason_REFUSAL_REASON_ACCOUNT {
		return refusal{}, false
	}
	out := refusal{Reason: r.GetAccountReason(), Console: r.GetConsoleUrl()}
	if s := r.GetResetsAt(); s != 0 {
		out.ResetsAt = time.Unix(s, 0).UTC()
	}
	return out, true
}

// hint is one line of what to do about r: who acts, and where, or when it
// lifts by itself; "" for a reason this client does not know.
func hint(r refusal) string {
	until := ""
	if !r.ResetsAt.IsZero() {
		until = " until " + r.ResetsAt.UTC().Format(time.RFC3339)
	}
	where := " in the 0G account console"
	if r.Console != "" {
		where = " at " + r.Console
	}
	const register = "register one with client register"
	switch r.Reason {
	case "closed":
		return "the account is closed: it stores and serves nothing new"
	case "sponsor_ending":
		return "the sponsorship paying for the account is handing back, and funding the account lifts nothing until it ends: an owner or billing manager leaves the sponsorship" + where
	case "sponsor_cap":
		return "the sponsor's cap for the account is spent" + until
	case "pay_conflict":
		return "Pay has not linked the paying account: its data is kept, and nothing new is admitted until Pay settles it"
	case "no_funds":
		return "the paying account has no funds left: an owner or billing manager tops it up" + where
	case "account_budget", "principal_budget":
		return "the " + strings.TrimSuffix(r.Reason, "_budget") + " budget is spent" + until + ": an owner or billing manager can raise it" + where
	case "key_budget":
		return "the key budget is spent" + until + ": the key's principal, an owner or admin can raise it" + where
	case placement.AccountEmailRequired:
		return "the account needs an email before it holds data: add one" + where
	case placement.AccountRunway:
		return "the paying account does not cover the runway kept for what it would hold: top it up" + where
	case placement.AccountKeyUnknown:
		return "the account service does not know this key: " + register
	case placement.AccountKeyRevoked:
		return "the key is revoked or has expired: register another with client register"
	case placement.AccountKeyNotStorage:
		return "the key is not a storage key: " + register
	case placement.AccountInactive:
		return "the account, or your principal in it, is not active"
	case placement.AccountUnavailable:
		return "the account service cannot be reached just now: try again shortly"
	case placement.AccountLookupRate:
		return "too many requests with unknown keys from this address: try again in a minute"
	case placement.AccountNoPrice:
		return "storage has no price recorded yet: try again shortly"
	case placement.AccountContention:
		return "the account is busy with another request: try again"
	case placement.AccountErasing:
		return "the account's data is being erased: try again once it is done"
	}
	if name, ok := strings.CutPrefix(r.Reason, "limit_"); ok && name != "" {
		return "the account's " + name + " limit stops this: an owner or admin can change it" + where
	}
	return ""
}

// The hints of a failed download that is no account refusal.
const (
	hintNotFound       = "not found, or not readable with this key or grant: pass -user-key with a key of the account that uploaded it, or -grant with a grant shared for it"
	hintOwnerCannotPay = "the file's owner, or the account paying for its downloads, cannot pay now (its funds, a budget, its storage.hot or its standing): only that account can change it"
	hintBadGrant       = "the -grant does not open this file: check it was shared for this -hash or -object and has not expired"
	hintReaderPays     = "each reader pays for this file's downloads: pass -user-key with a key of your account, which the download is charged to"
	hintNoDownloads    = "this deployment serves no downloads: it runs no hot storage"
	hintNoHotNode      = "no hot node can serve the file now: run it again later"
)

// downloadHint is what to do about a failed download that is no account
// refusal, or "": no file the key or grant reads (the relayer's 404; an
// object's missing piece says what to do itself), an owner or a payer that
// cannot pay (relayclient.ErrOwnerCannotPay), a grant that does not open the file
// (READ_GRANT_INVALID, READ_GRANT_EXPIRED), a file whose readers pay asked
// for without a key (READER_PAYS), a deployment that runs no hot
// storage (relayclient.ErrNoDownloads), or no hot node to serve it
// (NO_HOT_NODE). None names another path: there is none.
func downloadHint(err error) string {
	var missing transfer.ErrPieceMissing
	var e *relayclient.Error
	switch {
	case errors.As(err, &missing):
		return ""
	case errors.Is(err, transfer.ErrNoSuchFile):
		return hintNotFound
	case errors.Is(err, relayclient.ErrOwnerCannotPay):
		return hintOwnerCannotPay
	case errors.As(err, &e) && (e.Reason == "READ_GRANT_INVALID" || e.Reason == "READ_GRANT_EXPIRED"):
		return hintBadGrant
	case errors.As(err, &e) && e.Reason == "READER_PAYS":
		return hintReaderPays
	case errors.Is(err, relayclient.ErrNoDownloads):
		return hintNoDownloads
	case errors.As(err, &e) && e.Reason == "NO_HOT_NODE":
		return hintNoHotNode
	}
	return ""
}

// hintLine is "client: <verb>: <hint>\n" for an account refusal in err with
// a hint, or a download's failure downloadHint names, else "": the line
// every failing request prints after its error.
func hintLine(verb string, err error) string {
	h := ""
	if r, ok := accountRefusal(err); ok {
		h = hint(r)
	} else if verb == "download" {
		h = downloadHint(err)
	}
	if h == "" {
		return ""
	}
	return fmt.Sprintf("client: %s: %s\n", verb, h)
}

// fatal logs "client: <verb>: <err>" and its hint, if any, then exits 1.
func fatal(verb string, err error) {
	log.Printf("client: %s: %v", verb, err)
	if h := hintLine(verb, err); h != "" {
		log.Print(h)
	}
	os.Exit(1)
}
