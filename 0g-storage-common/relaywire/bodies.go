package relaywire

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/object"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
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
// and leaves, packed; for a resume, resume and the moved map; and the
// account the file is for and its label, each left out when empty (the
// signer's own account, no label), both covered by the Upload statement.
// FileSize is a pointer so that a body without it is told from an empty
// file's.
type BeginRequest struct {
	FileSize    *int64 `json:"fileSize"`
	DataHash    Hash   `json:"dataHash"`
	ChunkHashes []byte `json:"chunkHashes"`
	Resume      bool   `json:"resume,omitempty"`
	Moved       Moved  `json:"moved,omitempty"`
	Owner       string `json:"owner,omitempty"`
	Label       Label  `json:"label,omitempty"`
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
// seconds; Public whether anyone may read it, Object whether it is
// public as an object's piece list, opening its pieces too
// (private-reads-design.md §5.2, §13.5), and PaidBy the account that pays
// for a public file's downloads, "" each reader's own (paid-by-design.md
// §2). All are always written.
type ListedFile struct {
	FileID      Decimal `json:"fileId"`
	DataHash    Hash    `json:"dataHash"`
	FileSize    int64   `json:"fileSize"`
	AvailableAt int64   `json:"availableAt"`
	Public      bool    `json:"public"`
	Object      bool    `json:"object"`
	PaidBy      string  `json:"paidBy"`
}

// PublishRequest is the body of PUT /v1/files/{dataHash}/public: who pays
// for the file's downloads (paid-by-design.md §3), "owner" for the file's
// account; a body without it, or none, is each reader's own. Another account,
// by its id, comes with its agreement (§4): when it was signed, unix
// seconds, and the signature, 65 bytes, R ‖ S ‖ V.
type PublishRequest struct {
	PaidBy         string        `json:"paidBy,omitempty"`
	PayerSignedAt  uint64        `json:"payerSignedAt,omitempty"`
	PayerSignature hexutil.Bytes `json:"payerSignature,omitempty"`
}

// PayerStopped is the answer of DELETE /v1/files/{dataHash}/payer
// (paid-by-design.md §4): whether the signer's account was paying for the
// file; false changed nothing.
type PayerStopped struct {
	Stopped bool `json:"stopped"`
}

// Visibility is the answer of PUT and DELETE /v1/files/{dataHash}/public
// (private-reads-design.md §8.4): the file, whether it is now public and as
// an object, its account's id, and the id of the account that pays for its
// downloads, "" each reader's own.
type Visibility struct {
	FileID    Decimal `json:"fileId"`
	Public    bool    `json:"public"`
	Object    bool    `json:"object"`
	AccountID string  `json:"accountId"`
	PaidBy    string  `json:"paidBy"`
}

// GrantsEnded is DELETE /v1/files/{dataHash}/grants's answer (§6.4, §8.4):
// the file and its grant cutoff, unix seconds; a grant signed at or before
// it reads nothing.
type GrantsEnded struct {
	FileID       Decimal `json:"fileId"`
	GrantsCutoff int64   `json:"grantsCutoff"`
}

// GrantRequest is PUT /v1/grants/{grantee}?label='s body: the bytes the
// grantee's uploads may take a UTC day, 0 for uncapped; a body without it
// is uncapped.
type GrantRequest struct {
	DailyByteCap Decimal `json:"dailyByteCap"`
}

// UploadGrant is an upload grant the signing key's account made, as PUT
// /v1/grants/{grantee} answers it and GET /v1/grants lists it: its grantee,
// an account id; its label, "" for unlabelled uploads; its daily cap, 0 for
// uncapped; when it was first made, unix seconds; and the bytes admitted
// under it on today's UTC day, which only a listing reports.
type UploadGrant struct {
	Grantee      string  `json:"grantee"`
	Label        Label   `json:"label"`
	DailyByteCap Decimal `json:"dailyByteCap"`
	CreatedAt    int64   `json:"createdAt"`
	UsedToday    Decimal `json:"usedToday"`
}

// UploadGrants is GET /v1/grants's answer: a page of the signing key's
// account's grants in (grantee, label) order, and More while a later page
// holds others, read from the last grant's grantee and label.
type UploadGrants struct {
	Grants []UploadGrant `json:"grants"`
	More   bool          `json:"more,omitzero"`
}

// GrantRevoked is DELETE /v1/grants/{grantee}?label='s answer: whether
// there was a grant to revoke.
type GrantRevoked struct {
	Revoked bool `json:"revoked"`
}

// LogReaderGrant is a log-reader grant the signing key's account made
// (kv-replay design S6), as PUT /v1/log-readers/{reader}?label= answers it
// and GET /v1/log-readers lists it: its reader, an account id whose keys may
// list, settle and read the account's uploads of the label; the label; and
// when it was first made, unix seconds.
type LogReaderGrant struct {
	Reader    string `json:"reader"`
	Label     Label  `json:"label"`
	CreatedAt int64  `json:"createdAt"`
}

// LogReaders is GET /v1/log-readers's answer: a page of the signing key's
// account's log readers in (reader, label) order, and More while a later
// page holds others, read from the last one's reader and label.
type LogReaders struct {
	Readers []LogReaderGrant `json:"readers"`
	More    bool             `json:"more,omitzero"`
}

// LogReaderRevoked is DELETE /v1/log-readers/{reader}?label='s answer:
// whether there was a grant to revoke.
type LogReaderRevoked struct {
	Revoked bool `json:"revoked"`
}

// UploadListing is GET /v1/uploads?label=&from=&limit='s answer
// (kv-replay-design.md §4 S4): a page of the signing key's account's
// uploads under the label, in first-position order, unfinished ones
// included. Every upload of the account below CompleteThrough has
// committed: a reader advances only to it. State is the account's, read
// after the rows (OwnerStateName): a closing or erasing account lists none.
// ErasedThrough is the sequencer's next position when the account's latest
// erasure finished, 0 for none; RegistryID names the database the page came
// from, 32 lowercase hex digits (ParseRegistryID).
type UploadListing struct {
	Uploads         []ListedUpload `json:"uploads"`
	CompleteThrough Decimal        `json:"completeThrough"`
	State           string         `json:"state"`
	ErasedThrough   Decimal        `json:"erasedThrough"`
	RegistryID      string         `json:"registryId"`
}

// ListedUpload is an upload a listing names: its file id and first reserved
// position; its status, pending or available (UploadStatusName); the
// account and key, a 0x-address, that uploaded it; its size, data hash and
// leaves, packed in chunk order; and when the layout admitted it, unix
// seconds.
type ListedUpload struct {
	FileID          Decimal `json:"fileId"`
	StartPos        Decimal `json:"startPos"`
	Status          string  `json:"status"`
	UploaderAccount string  `json:"uploaderAccount"`
	UploaderKey     string  `json:"uploaderKey"`
	FileSize        int64   `json:"fileSize"`
	DataHash        Hash    `json:"dataHash"`
	ChunkHashes     []byte  `json:"chunkHashes"`
	SubmittedAt     int64   `json:"submittedAt"`
}

// The owner states a listing names, and its uploads' statuses.
const (
	OwnerActive     = "active"
	OwnerClosing    = "closing"
	OwnerErasing    = "erasing"
	UploadPending   = "pending"
	UploadAvailable = "available"
)

var (
	ownerStates = map[layoutv1.OwnerState]string{layoutv1.OwnerState_OWNER_STATE_ACTIVE: OwnerActive,
		layoutv1.OwnerState_OWNER_STATE_CLOSING: OwnerClosing, layoutv1.OwnerState_OWNER_STATE_ERASING: OwnerErasing}
	uploadStatuses = map[layoutv1.FileStatus]string{layoutv1.FileStatus_FILE_STATUS_PENDING: UploadPending,
		layoutv1.FileStatus_FILE_STATUS_AVAILABLE: UploadAvailable}
)

// OwnerStateName is s as a listing spells it; false for a state a listing
// never names.
func OwnerStateName(s layoutv1.OwnerState) (string, bool) {
	name, ok := ownerStates[s]
	return name, ok
}

// ParseOwnerState reads a listing's state.
func ParseOwnerState(name string) (layoutv1.OwnerState, error) {
	return parseName(ownerStates, "an owner state", name)
}

// UploadStatusName is s as a listing spells it; false for a status a
// listing never names.
func UploadStatusName(s layoutv1.FileStatus) (string, bool) {
	name, ok := uploadStatuses[s]
	return name, ok
}

// ParseUploadStatus reads a listed upload's status.
func ParseUploadStatus(name string) (layoutv1.FileStatus, error) {
	return parseName(uploadStatuses, "an upload status", name)
}

// parseName is the key names maps to name.
func parseName[K comparable](names map[K]string, what, name string) (K, error) {
	for k, n := range names {
		if n == name {
			return k, nil
		}
	}
	var zero K
	return zero, fmt.Errorf("%q is not %s", name, what)
}

// ParseRegistryID reads a listing's registry id: 32 lowercase hex digits.
func ParseRegistryID(s string) ([16]byte, error) {
	var id [16]byte
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != len(id) || strings.ToLower(s) != s {
		return id, fmt.Errorf("%q is not a registry id: want 32 lowercase hex digits", s)
	}
	copy(id[:], b)
	return id, nil
}

// HotRequest is POST /v1/hot/{dataHash}'s body (private-reads-design.md
// §8.1): the hot nodes a client failed on, by provider id, which the layout
// skips for a ticket the reader's own account pays for or an owner's log
// reader's (kv-replay design S6); a read grant, its
// 152-character encoding (§6.1); an object's piece list, standard base64 on
// the wire, for a piece read under the object's grant or publish (§6.3); and
// the account to read from, an account id (§4.3); and one file of that
// account by id, whose data hash must be the path's, the one candidate,
// which an owner's own keys and its log readers read labelled files by
// (kv-replay design S6). Each is left out when empty.
type HotRequest struct {
	Avoid      []Decimal `json:"avoid,omitempty"`
	Grant      string    `json:"grant,omitempty"`
	ObjectList []byte    `json:"objectList,omitempty"`
	Owner      string    `json:"owner,omitempty"`
	FileID     Decimal   `json:"fileId,omitempty"`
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
// which is not 0. UnpaidSince and ReclaimAt are, while the account is
// unpaid, since when and from when its data may be erased (unix seconds,
// both 0 otherwise); EmailBound says whether anyone is warned by email
// before that. Payer is the paying account's figures, set only for an
// owner of an account that pays for itself: nil, and no key in the body,
// for anyone else.
type Standing struct {
	AccountID       string         `json:"accountId"`
	PrincipalID     string         `json:"principalId"`
	KeyID           string         `json:"keyId"`
	Verdict         string         `json:"verdict"`
	Reason          string         `json:"reason"`
	ResetsAt        int64          `json:"resetsAt"`
	UnpaidSince     int64          `json:"unpaidSince"`
	ReclaimAt       int64          `json:"reclaimAt"`
	EmailBound      bool           `json:"emailBound"`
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
// an UPLOAD_GRANT_CAP carries ResetsAt alone, the next 00:00 UTC; any other
// leaves them out. A visibility change refused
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
