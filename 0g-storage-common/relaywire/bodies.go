package relaywire

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/ethereum/go-ethereum/common"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/object"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
)

// The bodies of the API's requests and answers (relayer-design.md §6.2), by
// endpoint.

// Info is GET /v1/info's answer: what a client needs before it hashes and
// splits a file, and the signing domain.
type Info struct {
	ChunkSize        int64  `json:"chunkSize"`
	MaxFileSize      int64  `json:"maxFileSize"`
	MaxChunksPerFile int    `json:"maxChunksPerFile"`
	MaxPartBytes     int64  `json:"maxPartBytes"`
	Replicas         int    `json:"replicas"`
	Domain           Domain `json:"domain"`
}

// Domain is the signing domain as /v1/info names it (relayer-design.md
// §3.1): the verifying contract, StoragePayouts, is a hex address.
type Domain struct {
	Name              string `json:"name"`
	Version           string `json:"version"`
	ChainID           uint64 `json:"chainId"`
	VerifyingContract string `json:"verifyingContract"`
}

// DomainOf is d as /v1/info names it: relayauth's name and version, d's
// chain and its StoragePayouts, EIP-55.
func DomainOf(d relayauth.Domain) Domain {
	return Domain{Name: relayauth.Name, Version: relayauth.Version, ChainID: d.ChainID, VerifyingContract: d.VerifyingContract.Hex()}
}

// Is reports whether d names the signing domain want: relayauth's name and
// version, want's chain, and want's StoragePayouts, in either case. A client
// signs under its own domain whatever a relayer names: comparing the two
// tells a misconfigured client before the layout bills a stranger.
func (d Domain) Is(want relayauth.Domain) bool {
	return d.Name == relayauth.Name && d.Version == relayauth.Version && d.ChainID == want.ChainID &&
		common.IsHexAddress(d.VerifyingContract) && common.HexToAddress(d.VerifyingContract) == want.VerifyingContract
}

// String names d's chain and StoragePayouts, and its name and version when
// they are not relayauth's.
func (d Domain) String() string {
	s := fmt.Sprintf("chain %d, StoragePayouts %s", d.ChainID, d.VerifyingContract)
	if d.Name != relayauth.Name || d.Version != relayauth.Version {
		s += fmt.Sprintf(" (%q version %q)", d.Name, d.Version)
	}
	return s
}

// BeginRequest is POST /v1/uploads's body (§5.1): the file's size, data hash
// and leaves, packed; and for a resume, resume and the moved map. FileSize
// is a pointer so that a body without it is told from an empty file's.
type BeginRequest struct {
	FileSize    *int64 `json:"fileSize"`
	DataHash    Hash   `json:"dataHash"`
	ChunkHashes []byte `json:"chunkHashes"`
	Resume      bool   `json:"resume,omitempty"`
	Moved       Moved  `json:"moved,omitempty"`
}

// Begun is POST /v1/uploads's answer: the upload's file, its reservation's
// first position, the chunks it is cut into, whether the content is stored
// already, and whether this begin's probe completed it (the client's own
// upload, every chunk stored, rather than content stored before it), the
// write permission its parts carry (none on a dedup), and the chunks not yet
// stored.
type Begun struct {
	FileID     Decimal     `json:"fileId"`
	StartPos   Decimal     `json:"startPos"`
	ChunkSize  int64       `json:"chunkSize"`
	Chunks     int         `json:"chunks"`
	Dedup      bool        `json:"dedup"`
	Completed  bool        `json:"completed"`
	Capability []byte      `json:"capability,omitempty"`
	Missing    ChunkRanges `json:"missing"`
}

// Written is a part's answer (§5.3): its chunks now committed, at their
// reservation position or moved, and where chunks moved.
type Written struct {
	Stored ChunkRanges `json:"stored"`
	Moved  Moved       `json:"moved"`
}

// CompleteRequest is POST /v1/uploads/{fileId}/complete's body (§5.5):
// where the chunks that moved landed.
type CompleteRequest struct {
	Moved Moved `json:"moved"`
}

// Completed is a completion's answer: the file, now available.
type Completed struct {
	FileID   Decimal `json:"fileId"`
	DataHash Hash    `json:"dataHash"`
}

// Deletion is DELETE /v1/files/{dataHash}'s answer: the file deleted, when
// (unix seconds), whether this call deleted it, and how many of its
// positions the nodes have yet to erase.
type Deletion struct {
	FileID     Decimal `json:"fileId"`
	DeletedAt  int64   `json:"deletedAt"`
	DeletedNow bool    `json:"deletedNow"`
	Erasing    uint64  `json:"erasing"`
}

// Listing is GET /v1/files's answer (§6.7): a page of the signing key's
// account's available files, newest first, and Next, the next page's before,
// present while more may follow. File ids start at 1, so a Next of 0 is
// none.
type Listing struct {
	Files []ListedFile `json:"files"`
	Next  Decimal      `json:"next,omitzero"`
}

// ListedFile is a file a listing names, available since AvailableAt, unix
// seconds; Public whether anyone may read it, and Object whether it is
// public as an object's piece list, opening its pieces too
// (private-reads-design.md §5.2, §13.5). Both are always written.
type ListedFile struct {
	FileID      Decimal `json:"fileId"`
	DataHash    Hash    `json:"dataHash"`
	FileSize    int64   `json:"fileSize"`
	AvailableAt int64   `json:"availableAt"`
	Public      bool    `json:"public"`
	Object      bool    `json:"object"`
}

// Visibility is the answer of PUT and DELETE /v1/files/{dataHash}/public
// (private-reads-design.md §8.4): the file, whether it is now public and as
// an object, and its account's id.
type Visibility struct {
	FileID    Decimal `json:"fileId"`
	Public    bool    `json:"public"`
	Object    bool    `json:"object"`
	AccountID string  `json:"accountId"`
}

// GrantsEnded is DELETE /v1/files/{dataHash}/grants's answer (§6.4, §8.4):
// the file and its grant cutoff, unix seconds; a grant signed at or before
// it reads nothing.
type GrantsEnded struct {
	FileID       Decimal `json:"fileId"`
	GrantsCutoff int64   `json:"grantsCutoff"`
}

// HotRequest is POST /v1/hot/{dataHash}'s body (private-reads-design.md
// §8.1): the hot nodes a client failed on, by provider id, which the layout
// skips for a ticket the reader's own account pays for; a read grant, its
// 152-character encoding (§6.1); an object's piece list, standard base64 on
// the wire, for a piece read under the object's grant or publish (§6.3); and
// the account to read from, an account id (§4.3). Each is left out when
// empty.
type HotRequest struct {
	Avoid      []Decimal `json:"avoid,omitempty"`
	Grant      string    `json:"grant,omitempty"`
	ObjectList []byte    `json:"objectList,omitempty"`
	Owner      string    `json:"owner,omitempty"`
}

// HotRequestLimit is the most bytes a HotRequest's body may hold (§8.1): a
// full piece list in padded standard base64 plus 4 KiB for the other fields
// and the JSON around them, 430,844 bytes.
const HotRequestLimit = (object.MaxListSize+2)/3*4 + 4<<10

// HotTicket is POST /v1/hot/{dataHash}'s answer: URL, the hot node's
// https://<node>/v1/files/<dataHash>?ticket=<ticket> to GET; the ticket on
// its own; the node's provider id, for a later request's Avoid; the file's
// size; the ticket's byte cap, the most the node serves on it (file size ×
// the layout's [hot] ticket_reads); the file's chunk size; and when the
// ticket expires, unix seconds.
type HotTicket struct {
	URL        string  `json:"url"`
	Ticket     string  `json:"ticket"`
	ProviderID Decimal `json:"providerId"`
	FileSize   int64   `json:"fileSize"`
	MaxBytes   int64   `json:"maxBytes"`
	ChunkSize  int64   `json:"chunkSize"`
	ExpiresAt  int64   `json:"expiresAt"`
}

// Standing is GET /v1/standing's answer (storage-accounts-design.md §13):
// the signing key's standing as the layout's GetStanding answers it, from
// its cached verdict. AccountID, PrincipalID and KeyID are the account
// service's ids the key resolved to; Verdict is "serve" or "stop", Reason a
// stop's reason ("" while serving) and ResetsAt when a stop on a budget or a
// cap lifts by itself (unix seconds, 0 for none). AllowanceMicros is what
// the signer's budgets alone leave, in micro-USD, never the payer's
// balance: nil, and no key in the body, when no budget bounds the signer,
// which is not 0. Payer is the paying account's figures, set only for an
// owner of an account that pays for itself: nil, and no key in the body,
// for anyone else.
type Standing struct {
	AccountID       string         `json:"accountId"`
	PrincipalID     string         `json:"principalId"`
	KeyID           string         `json:"keyId"`
	Verdict         string         `json:"verdict"`
	Reason          string         `json:"reason"`
	ResetsAt        int64          `json:"resetsAt"`
	AllowanceMicros *int64         `json:"allowanceMicros,omitempty"`
	Payer           *PayerStanding `json:"payer,omitempty"`
}

// PayerStanding is a standing's payer figures, as the layout's GetStanding
// answers them (storage-accounts-design.md §13): PayerID the account
// service's id of the paying account, LiveMicros its live balance and
// RecurringMicros its daily cost of what it keeps, in micro-USD; RunwaySecs
// how long the live balance lasts at that cost, and Lasts true, with
// RunwaySecs 0, while nothing recurs and the balance is positive. Both are
// 0 and false when the live balance is not positive.
type PayerStanding struct {
	PayerID         string `json:"payerId"`
	LiveMicros      int64  `json:"liveMicros"`
	RecurringMicros int64  `json:"recurringMicros"`
	RunwaySecs      int64  `json:"runwaySecs"`
	Lasts           bool   `json:"lasts"`
}

// Prices is GET /v1/prices's answer (storage-accounts-design.md §9, §13):
// the prices in effect, in micro-USD, as the layout's GetPrices answers
// them. StorageMicrosPerTiBHour is per copy, and Replicas the copies each
// byte is held in, so a TiB kept an hour costs both multiplied;
// HotMicrosPerGiB is a GiB served from hot storage.
type Prices struct {
	StorageMicrosPerTiBHour int64  `json:"storageMicrosPerTibHour"`
	HotMicrosPerGiB         int64  `json:"hotMicrosPerGib"`
	Replicas                uint32 `json:"replicas"`
}

// Error is every refusal's body (§6.5): Code a gRPC code's name, Reason a
// RefusalReason name or one of the relayer's own ("" for none), and Retry
// whether the same request may succeed later unchanged. A part that ended
// early carries Stored and Moved, [] when empty, so they are set, never
// nil, on its refusal; an INCOMPLETE completion carries Missing. A nil one
// is left out. An account refusal (Reason "ACCOUNT") carries AccountReason,
// why (a key's, an account's or a verdict's reason, "no_funds" say),
// ResetsAt, when it lifts by itself in Unix seconds (0 on a retried one,
// which clears unaided, and on one only someone acting lifts), and
// ConsoleURL, where the owner acts (storage-accounts-design.md §6, §10);
// any other leaves them out. A visibility change refused
// AUTHORIZATION_MISMATCH carries ChangedAt, unix seconds, after which a
// re-signed change orders (private-reads-design.md §5.3); 0, and no key in
// the body, on any other.
type Error struct {
	Code          string      `json:"code"`
	Reason        string      `json:"reason"`
	Message       string      `json:"message"`
	Retry         bool        `json:"retry"`
	Stored        ChunkRanges `json:"stored,omitzero"`
	Moved         Moved       `json:"moved,omitzero"`
	Missing       ChunkRanges `json:"missing,omitzero"`
	AccountReason string      `json:"accountReason,omitempty"`
	ResetsAt      int64       `json:"resetsAt,omitzero"`
	ConsoleURL    string      `json:"consoleUrl,omitempty"`
	ChangedAt     int64       `json:"changedAt,omitzero"`
}

// UnmarshalJSON reads a refusal only whole: an answer without its code,
// reason, message and retry is not the API's but something's in front of
// the relayer, a proxy's 502 say.
func (e *Error) UnmarshalJSON(b []byte) error {
	var a struct {
		Code    *string     `json:"code"`
		Reason  *string     `json:"reason"`
		Message *string     `json:"message"`
		Retry   *bool       `json:"retry"`
		Stored  ChunkRanges `json:"stored"`
		Moved   Moved       `json:"moved"`
		Missing ChunkRanges `json:"missing"`

		AccountReason string `json:"accountReason"`
		ResetsAt      int64  `json:"resetsAt"`
		ConsoleURL    string `json:"consoleUrl"`
		ChangedAt     int64  `json:"changedAt"`
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	if a.Code == nil || a.Reason == nil || a.Message == nil || a.Retry == nil {
		return errors.New("not a refusal of the relayer's: want its code, reason, message and retry")
	}
	*e = Error{Code: *a.Code, Reason: *a.Reason, Message: *a.Message, Retry: *a.Retry, Stored: a.Stored, Moved: a.Moved, Missing: a.Missing,
		AccountReason: a.AccountReason, ResetsAt: a.ResetsAt, ConsoleURL: a.ConsoleURL, ChangedAt: a.ChangedAt}
	return nil
}
