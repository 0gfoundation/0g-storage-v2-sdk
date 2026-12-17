package proto_test

import (
	"testing"

	"google.golang.org/protobuf/reflect/protoreflect"

	lv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// Enum NUMBERS are the wire contract, and they are the one thing about generated
// code worth a test.
//
// A renumbered enum is a silent protocol break: the Go, Rust and TS stubs still
// compile and typecheck, while a value the layout stored (kv_streams.state) or a
// conformance vector the SDKs check (testdata/conformance/refusals.json) now
// names another member. Nothing else in the toolchain catches that — protobuf
// is deliberately permissive about it, and Go sees only ints. The field pins
// and the two refusal-reason lists are exhaustive, so a change to a pinned
// message or a new refusal reason is a deliberate step across every reader;
// the other enum tests pin only the values they list.
//
// Nothing a compiler already enforces is tested here. A missing generated type
// or a changed method signature breaks the BUILD, so a "compile-time smoke
// test" never runs to fail — it just stops compiling, which the build already
// reports. And asserting that `&Response{Epoch: 42}` has `Epoch == 42` tests
// Go's struct literals, not this project.

// TestFileStatusEnumValues pins the FileStatus wire numbers.
func TestFileStatusEnumValues(t *testing.T) {
	for _, tc := range []struct {
		name string
		got  lv1.FileStatus
		want int32
	}{
		{"FILE_STATUS_UNSPECIFIED", lv1.FileStatus_FILE_STATUS_UNSPECIFIED, 0},
		{"FILE_STATUS_PENDING", lv1.FileStatus_FILE_STATUS_PENDING, 1},
		{"FILE_STATUS_AVAILABLE", lv1.FileStatus_FILE_STATUS_AVAILABLE, 2},
	} {
		if int32(tc.got) != tc.want {
			t.Errorf("FileStatus_%s = %d, want %d", tc.name, int32(tc.got), tc.want)
		}
	}
}

// TestReconfigStateEnumValues pins the ReconfigState wire numbers. These travel
// in GetReconfigStatus, which layoutctl and the capacity watcher both branch on,
// so a renumbering would silently turn TRANSFERRING into SEALING for an operator
// deciding whether a reconfiguration is safe to abort.
func TestReconfigStateEnumValues(t *testing.T) {
	for _, tc := range []struct {
		name string
		got  lv1.ReconfigState
		want int32
	}{
		{"RECONFIG_STATE_UNSPECIFIED", lv1.ReconfigState_RECONFIG_STATE_UNSPECIFIED, 0},
		{"RECONFIG_STATE_ACTIVE", lv1.ReconfigState_RECONFIG_STATE_ACTIVE, 1},
		{"RECONFIG_STATE_SEALING", lv1.ReconfigState_RECONFIG_STATE_SEALING, 2},
		{"RECONFIG_STATE_TRANSFERRING", lv1.ReconfigState_RECONFIG_STATE_TRANSFERRING, 3},
	} {
		if int32(tc.got) != tc.want {
			t.Errorf("ReconfigState_%s = %d, want %d", tc.name, int32(tc.got), tc.want)
		}
	}
}

// V-17: the layout's refusal reasons are wire contract: a client acts on the
// reason (give up, wait for the owner to pay, ask for a grant), so a
// renumbered one would send it the wrong way. The list is exhaustive on
// purpose: a reason added without a line here fails, the reminder to decide
// what clients do with it.
func TestLayoutRefusalReasonEnumValues(t *testing.T) {
	want := map[string]int32{
		"REFUSAL_REASON_UNSPECIFIED":        0,
		"REFUSAL_REASON_RECONFIG_PENDING":   1,
		"REFUSAL_REASON_STRIPE_DOWN":        2,
		"REFUSAL_REASON_RETRY_BUDGET":       3,
		"REFUSAL_REASON_PENDING_CAP":        4,
		"REFUSAL_REASON_KV_RECORD_CAP":      5,
		"REFUSAL_REASON_STREAM_UNKNOWN":     6,
		"REFUSAL_REASON_STREAM_DROPPED":     8,
		"REFUSAL_REASON_NOT_A_WRITER":       9,
		"REFUSAL_REASON_RECORD_UNAVAILABLE": 12,
		"REFUSAL_REASON_FORMAT_VERSION":     13,
		"REFUSAL_REASON_DECLARATION":        14,
		"REFUSAL_REASON_RELEASED":           15,
		// A relayer's statement: the relayer maps each to its 401 (relayer-design.md §6.5).
		"REFUSAL_REASON_AUTHORIZATION_MISSING":  16,
		"REFUSAL_REASON_AUTHORIZATION_INVALID":  17,
		"REFUSAL_REASON_AUTHORIZATION_EXPIRED":  18,
		"REFUSAL_REASON_AUTHORIZATION_MISMATCH": 19,
		// No live hot node to serve a download: the relayer's 503, which a
		// client retries (hot-storage-design.md §3.2).
		"REFUSAL_REASON_NO_HOT_NODE": 20,
		// A refusal on account grounds: the client acts on its account reason
		// (storage-accounts-design.md §6, §10.2).
		"REFUSAL_REASON_ACCOUNT": 21,
		// A read grant's refusals: the relayer's 401 (private-reads-design.md §6.2).
		"REFUSAL_REASON_READ_GRANT_INVALID": 22,
		"REFUSAL_REASON_READ_GRANT_EXPIRED": 23,
		// An outside reader's owner cannot pay: the relayer's 402, no account
		// detail (§7.4).
		"REFUSAL_REASON_OWNER_CANNOT_PAY": 24,
		// The owner's outside admissions busy: the relayer's 503 with
		// Retry-After, which a client retries (§7.3).
		"REFUSAL_REASON_HOT_BUSY": 25,
		// A key's KV reads past their rate: the instance retries it after its
		// backoff (private-reads-design.md §11.2).
		"REFUSAL_REASON_KV_READ_RATE": 26,
	}
	for name, num := range want {
		got, ok := lv1.RefusalReason_value[name]
		if !ok {
			t.Errorf("RefusalReason_%s is missing from the generated enum", name)
			continue
		}
		if got != num {
			t.Errorf("RefusalReason_%s = %d, want %d", name, got, num)
		}
	}
	if len(lv1.RefusalReason_value) != len(want) {
		t.Errorf("the generated enum has %d reasons, this test knows %d: decide what clients do with the new one, then list it",
			len(lv1.RefusalReason_value), len(want))
	}
}

// V-17: the Refusal every reasoned refusal of the layout carries, with an
// account refusal's reason, resets_at and the console, which every account
// refusal carries.
func TestLayoutRefusalFields(t *testing.T) {
	pinFields(t, &lv1.Refusal{}, map[string]int32{
		"reason": 1, "retry": 2, "account_reason": 3, "resets_at": 4, "console_url": 5, "changed_at": 6,
	})
}

// DeleteFile's messages are wire contract: the CLI and the SDKs read every
// field of the answer, and the layout reads the request by number.
func TestDeleteFileFields(t *testing.T) {
	pinFields(t, &lv1.DeleteFileRequest{}, map[string]int32{"user": 1, "data_hash": 2, "authorization": 3})
	pinFields(t, &lv1.DeleteFileResponse{}, map[string]int32{"file_id": 1, "deleted_at": 2, "deleted_now": 3, "erasing": 4})
}

// The relayer's fields are wire contract: the relayer, the layout and the
// Go, Rust and TS stubs read a statement, the reservation's start and the
// size cap by number (relayer-design.md §3.2, §9).
func TestRelayerFields(t *testing.T) {
	pinFields(t, &lv1.RelayAuthorization{}, map[string]int32{"data_hash": 1, "file_size": 2, "signed_at": 3, "signature": 4})
	pinFields(t, &lv1.SubmitUploadRequest{}, map[string]int32{"user": 1, "file_size": 2, "data_hash": 3, "chunk_hashes": 4, "kv": 5, "authorization": 6})
	pinFields(t, &lv1.NextTokensRequest{}, map[string]int32{"count": 1, "file_id": 2, "authorization": 3})
	pinFields(t, &lv1.CompleteUploadRequest{}, map[string]int32{"file_id": 1, "positions": 2, "authorization": 3})
	pinFields(t, &lv1.GetFileResponse{}, map[string]int32{"user": 1, "file_size": 2, "data_hash": 3, "status": 4, "positions": 5, "chunk_hashes": 6, "start_pos": 7, "submitted_at": 8, "available_at": 9})
	pinFields(t, &lv1.GetLayoutResponse{}, map[string]int32{"epoch": 1, "r": 2, "chunk_size": 3, "segments": 4, "max_file_size": 5})
}

// The listing is wire contract: a browser app pages through it with the
// relayer's own encoding of these fields (relayer-design.md §6.7), and a
// relayer carries the key's List statement (storage-accounts-design.md §6).
func TestListFilesFields(t *testing.T) {
	pinFields(t, &lv1.ListFilesRequest{}, map[string]int32{"user": 1, "limit": 2, "before_file_id": 3, "authorization": 4})
	pinFields(t, &lv1.ListedFile{}, map[string]int32{"file_id": 1, "data_hash": 2, "file_size": 3, "available_at": 4,
		"public": 5, "object": 6})
	pinFields(t, &lv1.ListFilesResponse{}, map[string]int32{"files": 1, "next_before_file_id": 2})
}

// Hot storage's messages are wire contract: the relayer, the hot nodes, the
// clients and the layout each read the others' fields by number
// (hot-storage-design.md §5, §6, §7.4, §8.1).
func TestHotFields(t *testing.T) {
	pinFields(t, &lv1.AuthorizeHotDownloadRequest{}, map[string]int32{"data_hash": 1, "authorization": 2, "avoid_provider_ids": 3,
		"grant": 4, "object_list": 5, "owner_account_id": 6})
	pinFields(t, &lv1.AuthorizeHotDownloadResponse{}, map[string]int32{"provider_id": 2, "url": 3, "file_size": 4,
		"chunk_size": 5, "expires_at": 6, "ticket_id": 7, "max_bytes": 11, "nonce": 12, "reader": 13, "signature": 14})
	pinFields(t, &lv1.HotTicketUsage{}, map[string]int32{"ticket_id": 1, "cumulative_bytes": 2})
	pinFields(t, &lv1.ReportHotUsageRequest{}, map[string]int32{"url": 1, "max_downloads": 2, "downloads": 3, "free_disk_bytes": 4, "usage": 5,
		"now": 6})
	pinFields(t, &lv1.ReportHotUsageResponse{}, map[string]int32{"deleted_data_hashes": 1, "refused_lines": 2})
	pinFields(t, &lv1.FilesAvailableRequest{}, map[string]int32{"data_hashes": 1})
	pinFields(t, &lv1.FilesAvailableResponse{}, map[string]int32{"available": 1})
}

// The ids left the hot ticket's answer for good (private-reads-design.md
// §13.1): their numbers and names are reserved, so no later field reuses them.
func TestHotResponseReservesTheIDs(t *testing.T) {
	d := (&lv1.AuthorizeHotDownloadResponse{}).ProtoReflect().Descriptor()
	for _, n := range []protoreflect.FieldNumber{8, 9, 10} {
		if !d.ReservedRanges().Has(n) || d.Fields().ByNumber(n) != nil {
			t.Errorf("field %d is not reserved", n)
		}
	}
	for _, name := range []protoreflect.Name{"account_id", "principal_id", "key_id"} {
		if !d.ReservedNames().Has(name) {
			t.Errorf("name %s is not reserved", name)
		}
	}
}

// Standing is signed and names the account it shows (storage-accounts-design.md
// §6, §13): a relayer carries the key's Standing statement, and the answer
// names the account, principal and key the signer resolved to, the verdict,
// and what the signer's budgets alone leave (§13, S15). No budget bounding
// the signer is an absent allowance, not 0 (S15), so allowance_micros has
// presence where resets_at, 0 for none, has none. The payer's figures are
// in payer alone, for an owner of an account paying for itself (§13).
func TestStandingFields(t *testing.T) {
	pinFields(t, &lv1.GetStandingRequest{}, map[string]int32{"user": 1, "authorization": 2})
	pinFields(t, &lv1.GetStandingResponse{}, map[string]int32{"account_id": 8, "principal_id": 9, "key_id": 10,
		"verdict": 11, "reason": 12, "resets_at": 13, "allowance_micros": 14, "payer": 15})
	pinFields(t, &lv1.PayerStanding{}, map[string]int32{"payer_id": 1, "live_micros": 2, "recurring_micros": 3,
		"runway_secs": 4, "lasts": 5})
	fields := (&lv1.GetStandingResponse{}).ProtoReflect().Descriptor().Fields()
	if f := fields.ByName("allowance_micros"); f == nil || !f.HasPresence() {
		t.Errorf("GetStandingResponse.allowance_micros is %v, want a proto3 optional, whose absence differs from 0", f)
	}
	if f := fields.ByName("resets_at"); f == nil || f.HasPresence() {
		t.Errorf("GetStandingResponse.resets_at is %v, want a plain field without presence", f)
	}
}

// The prices in effect are answered to anyone (storage-accounts-design.md
// §13): a client, the SDKs and the console estimate a charge from them, so a
// renumbered field would price storage at the hot rate.
func TestGetPricesFields(t *testing.T) {
	pinFields(t, &lv1.GetPricesRequest{}, map[string]int32{})
	pinFields(t, &lv1.GetPricesResponse{}, map[string]int32{
		"window_start": 1, "storage_micros_per_tib_hour": 2, "hot_micros_per_gib": 3, "replicas": 4,
	})
}

// The read grant a relayer carries is wire contract: the relayer writes it and
// the layout reads it by number (private-reads-design.md §6.1, §13.1).
func TestReadGrantFields(t *testing.T) {
	pinFields(t, &lv1.ReadGrant{}, map[string]int32{"data_hash": 1, "signed_at": 2, "expires_at": 3, "signature": 4, "object": 5})
}

// The read ticket a hot node or a KV instance presents is wire contract: the
// layout, the hot nodes, the KV instance and the SDKs read it by number
// (private-reads-design.md §10.2, §13.1).
func TestReadTicketFields(t *testing.T) {
	pinFields(t, &lv1.ReadTicket{}, map[string]int32{"start_pos": 1, "count": 2, "token": 3, "expires_at": 4})
}

// A lookup's copy carries the read tickets a hot node reads it with: the
// layout, the hot nodes and transfer read them by number
// (private-reads-design.md §10.3, §13.1).
func TestFileCopyFields(t *testing.T) {
	pinFields(t, &lv1.FileCopy{}, map[string]int32{"file_id": 1, "positions": 2, "tickets": 3})
}

// GetReadTickets' messages are wire contract: the hot nodes, the KV instance
// and the layout read them by number (private-reads-design.md §10.3, §13.1).
func TestGetReadTicketsFields(t *testing.T) {
	pinFields(t, &lv1.GetReadTicketsRequest{}, map[string]int32{"file_id": 1, "data_hash": 2, "position": 3})
	pinFields(t, &lv1.GetReadTicketsResponse{}, map[string]int32{"tickets": 1})
}

// VerifyFile's messages are wire contract: layoutctl and soak read the answer
// by number (private-reads-design.md §10.8).
func TestVerifyFileFields(t *testing.T) {
	pinFields(t, &lv1.VerifyFileRequest{}, map[string]int32{"file_id": 1, "provider_id": 2})
	pinFields(t, &lv1.VerifyFileResponse{}, map[string]int32{"chunks": 1, "bad": 2})
}

// SetFileVisibility's messages are wire contract: the relayer, the SDKs and
// the layout read them by number (private-reads-design.md §5.2, §13.1).
func TestVisibilityFields(t *testing.T) {
	pinFields(t, &lv1.SetFileVisibilityRequest{}, map[string]int32{
		"user": 1, "data_hash": 2, "public": 3, "object": 4, "authorization": 5,
	})
	pinFields(t, &lv1.SetFileVisibilityResponse{}, map[string]int32{"file_id": 1, "public": 2, "object": 3, "account_id": 4})
}

// EndReadGrants' messages are wire contract: the relayer, the SDKs and the
// layout read them by number (private-reads-design.md §6.4, §13.1).
func TestEndReadGrantsFields(t *testing.T) {
	pinFields(t, &lv1.EndReadGrantsRequest{}, map[string]int32{"user": 1, "data_hash": 2, "authorization": 3})
	pinFields(t, &lv1.EndReadGrantsResponse{}, map[string]int32{"file_id": 1, "grants_cutoff": 2})
}
