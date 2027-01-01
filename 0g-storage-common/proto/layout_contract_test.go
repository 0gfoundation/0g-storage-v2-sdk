package proto_test

import (
	"slices"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	lv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// Enum NUMBERS are the wire contract, and they are the one thing about generated
// code worth a test.
//
// A renumbered enum is a silent protocol break: the Go, Rust and TS stubs still
// compile and typecheck, while a value the layout stored or a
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

// V-17, RM-31: the layout's refusal reasons are wire contract: a client acts on the
// reason (give up, wait for the owner to pay, ask for a grant), so a
// renumbered one would send it the wrong way. The list is exhaustive on
// purpose: a reason added without a line here fails, the reminder to decide
// what clients do with it.
func TestLayoutRefusalReasonEnumValues(t *testing.T) {
	want := map[string]int32{
		"REFUSAL_REASON_UNSPECIFIED":      0,
		"REFUSAL_REASON_RECONFIG_PENDING": 1,
		"REFUSAL_REASON_STRIPE_DOWN":      2,
		"REFUSAL_REASON_RETRY_BUDGET":     3,
		"REFUSAL_REASON_PENDING_CAP":      4,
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
		// LB-04: an upload for another owner without a grant (owner,
		// uploader account, label): not retried.
		"REFUSAL_REASON_NO_UPLOAD_GRANT": 30,
		// GR-19: an upload past its grant's daily byte cap: not retried
		// before resets_at, the next 00:00 UTC.
		"REFUSAL_REASON_UPLOAD_GRANT_CAP": 31,
		// LG-02: a key of an account with storage.read whose committed read
		// found no log-reader grant from the owner for the label: not
		// retried, it passes once the owner grants.
		"REFUSAL_REASON_NOT_A_LOG_READER": 32,
		// An unsigned download of a public file whose readers pay: the
		// relayer's 401, not retried: the client signs it (paid-by-design.md §2).
		"REFUSAL_REASON_READER_PAYS": 33,
		// A publish whose payer's agreement does not hold: the relayer's 401,
		// not retried: the paying account signs again (§4).
		"REFUSAL_REASON_PAYER_SIGNATURE_INVALID": 34,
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

// RM-32: the KV refusals' numbers and names are reserved, so no new reason
// takes one a deployed peer still reads as a KV refusal.
func TestLayoutRefusalReasonReservesTheKVValues(t *testing.T) {
	d := lv1.RefusalReason(0).Descriptor()
	var nums []int32
	for i := 0; i < d.ReservedRanges().Len(); i++ {
		r := d.ReservedRanges().Get(i)
		for n := r[0]; n <= r[1]; n++ {
			nums = append(nums, int32(n))
		}
	}
	if want := []int32{5, 6, 8, 9, 12, 13, 14, 15, 26, 27, 28, 29}; !slices.Equal(nums, want) {
		t.Errorf("reserved values %v, want %v", nums, want)
	}
	var names []string
	for i := 0; i < d.ReservedNames().Len(); i++ {
		names = append(names, string(d.ReservedNames().Get(i)))
	}
	want := []string{"REFUSAL_REASON_ACL_VERSION", "REFUSAL_REASON_DECLARATION", "REFUSAL_REASON_FORMAT_VERSION", "REFUSAL_REASON_KV_LEVEL",
		"REFUSAL_REASON_KV_READ_RATE", "REFUSAL_REASON_KV_RECORD_CAP", "REFUSAL_REASON_NOT_A_WRITER", "REFUSAL_REASON_RECORD_UNAVAILABLE",
		"REFUSAL_REASON_RELEASED", "REFUSAL_REASON_STREAM_DROPPED", "REFUSAL_REASON_STREAM_UNKNOWN", "REFUSAL_REASON_TRANSACTION_SETTLED"}
	if slices.Sort(names); !slices.Equal(names, want) {
		t.Errorf("reserved names %v, want %v", names, want)
	}
}

// RM-33: SubmitUploadRequest's KV record field is reserved by number and name.
func TestSubmitUploadRequestReservesTheKVField(t *testing.T) {
	d := (&lv1.SubmitUploadRequest{}).ProtoReflect().Descriptor()
	if r := d.ReservedRanges(); r.Len() != 1 || r.Get(0) != [2]protoreflect.FieldNumber{5, 6} {
		t.Errorf("reserved ranges %v, want [5, 6)", r)
	}
	if n := d.ReservedNames(); n.Len() != 1 || n.Get(0) != "kv" {
		t.Errorf("reserved names %v, want [kv]", n)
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
	// LB-04: a delete names the file's label and, optionally, its id.
	pinFields(t, &lv1.DeleteFileRequest{}, map[string]int32{"user": 1, "data_hash": 2, "authorization": 3, "label": 4, "expected_file_id": 5})
	pinKinds(t, &lv1.DeleteFileRequest{}, map[string]protoreflect.Kind{"label": protoreflect.BytesKind, "expected_file_id": protoreflect.Uint64Kind})
	pinFields(t, &lv1.DeleteFileResponse{}, map[string]int32{"file_id": 1, "deleted_at": 2, "deleted_now": 3, "erasing": 4})
}

// The relayer's fields are wire contract: the relayer, the layout and the
// Go, Rust and TS stubs read a statement, the reservation's start and the
// size cap by number (relayer-design.md §3.2, §9).
func TestRelayerFields(t *testing.T) {
	// LB-04: an Upload statement names its owner and label, a Delete its
	// label; GR-19: a GrantUpload its grantee and daily byte cap.
	pinFields(t, &lv1.RelayAuthorization{}, map[string]int32{"data_hash": 1, "file_size": 2, "signed_at": 3, "signature": 4,
		"owner": 5, "label": 6, "grantee": 7, "daily_byte_cap": 8, "paid_by": 9})
	pinKinds(t, &lv1.RelayAuthorization{}, map[string]protoreflect.Kind{"owner": protoreflect.StringKind, "label": protoreflect.BytesKind,
		"grantee": protoreflect.StringKind, "daily_byte_cap": protoreflect.Uint64Kind, "paid_by": protoreflect.StringKind})
	pinFields(t, &lv1.NextTokensRequest{}, map[string]int32{"count": 1, "file_id": 2, "authorization": 3})
	pinFields(t, &lv1.CompleteUploadRequest{}, map[string]int32{"file_id": 1, "positions": 2, "authorization": 3})
	pinFields(t, &lv1.GetLayoutResponse{}, map[string]int32{"epoch": 1, "r": 2, "chunk_size": 3, "segments": 4, "max_file_size": 5})
}

// LB-04: an upload names its owner ("" = the caller's own account) and its
// label; field 5, the KV record's, stays reserved.
func TestSubmitUploadOwnerLabelFields(t *testing.T) {
	pinFields(t, &lv1.SubmitUploadRequest{}, map[string]int32{"user": 1, "file_size": 2, "data_hash": 3, "chunk_hashes": 4,
		"authorization": 6, "owner": 7, "label": 8})
	pinKinds(t, &lv1.SubmitUploadRequest{}, map[string]protoreflect.Kind{"owner": protoreflect.StringKind, "label": protoreflect.BytesKind})
}

// GR-19: the upload grant RPCs and their messages are wire contract: the
// relayer, the SDKs and the layout read them by number, and a client calls
// each method by its name.
func TestUploadGrantFields(t *testing.T) {
	methods := lv1.File_layout_v1_layout_proto.Services().ByName("LayoutService").Methods()
	for name, io := range map[string][2]string{
		"GrantUpload":      {"GrantUploadRequest", "GrantUploadResponse"},
		"RevokeUpload":     {"RevokeUploadRequest", "RevokeUploadResponse"},
		"ListUploadGrants": {"ListUploadGrantsRequest", "ListUploadGrantsResponse"},
	} {
		m := methods.ByName(protoreflect.Name(name))
		if m == nil || string(m.Input().Name()) != io[0] || string(m.Output().Name()) != io[1] {
			t.Errorf("LayoutService.%s: %v; want (%s) returns (%s)", name, m, io[0], io[1])
		}
	}
	pinFields(t, &lv1.GrantUploadRequest{}, map[string]int32{"user": 1, "grantee": 2, "label": 3, "daily_byte_cap": 4, "authorization": 5})
	pinKinds(t, &lv1.GrantUploadRequest{}, map[string]protoreflect.Kind{"grantee": protoreflect.StringKind, "label": protoreflect.BytesKind,
		"daily_byte_cap": protoreflect.Uint64Kind})
	pinFields(t, &lv1.GrantUploadResponse{}, map[string]int32{"created_at": 1})
	pinFields(t, &lv1.RevokeUploadRequest{}, map[string]int32{"user": 1, "grantee": 2, "label": 3, "authorization": 4})
	pinFields(t, &lv1.RevokeUploadResponse{}, map[string]int32{"revoked": 1})
	pinFields(t, &lv1.ListUploadGrantsRequest{}, map[string]int32{"user": 1, "after_grantee": 2, "after_label": 3, "authorization": 4})
	pinKinds(t, &lv1.ListUploadGrantsRequest{}, map[string]protoreflect.Kind{"after_grantee": protoreflect.StringKind,
		"after_label": protoreflect.BytesKind})
	pinFields(t, &lv1.UploadGrant{}, map[string]int32{"grantee": 1, "label": 2, "daily_byte_cap": 3, "created_at": 4, "used_today": 5})
	pinKinds(t, &lv1.UploadGrant{}, map[string]protoreflect.Kind{"grantee": protoreflect.StringKind, "label": protoreflect.BytesKind,
		"daily_byte_cap": protoreflect.Uint64Kind, "created_at": protoreflect.Int64Kind, "used_today": protoreflect.Uint64Kind})
	pinFields(t, &lv1.ListUploadGrantsResponse{}, map[string]int32{"grants": 1, "more": 2})
}

// LG-01: the log-reader RPCs and their messages are wire contract: the
// relayer, the SDKs and the layout read them by number, and a client calls
// each method by its name.
func TestLogReaderRPCFields(t *testing.T) {
	methods := lv1.File_layout_v1_layout_proto.Services().ByName("LayoutService").Methods()
	for name, io := range map[string][2]string{
		"GrantLogReader":  {"GrantLogReaderRequest", "GrantLogReaderResponse"},
		"RevokeLogReader": {"RevokeLogReaderRequest", "RevokeLogReaderResponse"},
		"ListLogReaders":  {"ListLogReadersRequest", "ListLogReadersResponse"},
	} {
		m := methods.ByName(protoreflect.Name(name))
		if m == nil || string(m.Input().Name()) != io[0] || string(m.Output().Name()) != io[1] {
			t.Errorf("LayoutService.%s: %v; want (%s) returns (%s)", name, m, io[0], io[1])
		}
	}
	for _, m := range []proto.Message{&lv1.GrantLogReaderRequest{}, &lv1.RevokeLogReaderRequest{}} {
		pinFields(t, m, map[string]int32{"user": 1, "reader": 2, "label": 3, "authorization": 4})
		pinKinds(t, m, map[string]protoreflect.Kind{"user": protoreflect.StringKind, "reader": protoreflect.StringKind,
			"label": protoreflect.BytesKind, "authorization": protoreflect.MessageKind})
	}
	pinFields(t, &lv1.GrantLogReaderResponse{}, map[string]int32{"created_at": 1})
	pinKinds(t, &lv1.GrantLogReaderResponse{}, map[string]protoreflect.Kind{"created_at": protoreflect.Int64Kind})
	pinFields(t, &lv1.RevokeLogReaderResponse{}, map[string]int32{"revoked": 1})
	pinKinds(t, &lv1.RevokeLogReaderResponse{}, map[string]protoreflect.Kind{"revoked": protoreflect.BoolKind})
	pinFields(t, &lv1.ListLogReadersRequest{}, map[string]int32{"user": 1, "after_reader": 2, "after_label": 3, "authorization": 4})
	pinKinds(t, &lv1.ListLogReadersRequest{}, map[string]protoreflect.Kind{"user": protoreflect.StringKind,
		"after_reader": protoreflect.StringKind, "after_label": protoreflect.BytesKind, "authorization": protoreflect.MessageKind})
	pinFields(t, &lv1.LogReader{}, map[string]int32{"reader": 1, "label": 2, "created_at": 3})
	pinKinds(t, &lv1.LogReader{}, map[string]protoreflect.Kind{"reader": protoreflect.StringKind, "label": protoreflect.BytesKind,
		"created_at": protoreflect.Int64Kind})
	pinFields(t, &lv1.ListLogReadersResponse{}, map[string]int32{"readers": 1, "more": 2})
	pinRepeated(t, &lv1.ListLogReadersResponse{}, "readers", protoreflect.MessageKind)
	pinKinds(t, &lv1.ListLogReadersResponse{}, map[string]protoreflect.Kind{"more": protoreflect.BoolKind})
}

// LG-01: a settle names its signer, as a listing does, so the layout checks
// the key's account against the upload's owner and its log readers.
func TestSettleUploadUserField(t *testing.T) {
	pinFields(t, &lv1.SettleUploadRequest{}, map[string]int32{"file_id": 1, "user": 2})
	pinKinds(t, &lv1.SettleUploadRequest{}, map[string]protoreflect.Kind{"file_id": protoreflect.Uint64Kind,
		"user": protoreflect.StringKind})
}

// LG-01: a hot ticket ask may name one file by its id, the one way to name a
// labelled file, whose hash is not unique.
func TestAuthorizeHotDownloadFileIDField(t *testing.T) {
	pinFields(t, &lv1.AuthorizeHotDownloadRequest{}, map[string]int32{"data_hash": 1, "authorization": 2, "avoid_provider_ids": 3,
		"grant": 4, "object_list": 5, "owner_account_id": 6, "file_id": 7})
	pinKinds(t, &lv1.AuthorizeHotDownloadRequest{}, map[string]protoreflect.Kind{"file_id": protoreflect.Uint64Kind})
}

// LB-04: a lookup by hash names the label it addresses.
func TestGetFileByHashFields(t *testing.T) {
	pinFields(t, &lv1.GetFileByHashRequest{}, map[string]int32{"data_hash": 1, "label": 2})
	pinKinds(t, &lv1.GetFileByHashRequest{}, map[string]protoreflect.Kind{"label": protoreflect.BytesKind})
}

// LB-04: a file's answer names its owner, label and uploader, so a relayer
// rebuilds the Upload statement a continuation carries.
func TestGetFileResponseOwnerFields(t *testing.T) {
	pinFields(t, &lv1.GetFileResponse{}, map[string]int32{"user": 1, "file_size": 2, "data_hash": 3, "status": 4, "positions": 5,
		"chunk_hashes": 6, "start_pos": 7, "submitted_at": 8, "available_at": 9, "owner": 10, "label": 11, "uploader_account": 12})
	pinKinds(t, &lv1.GetFileResponse{}, map[string]protoreflect.Kind{"owner": protoreflect.StringKind, "label": protoreflect.BytesKind,
		"uploader_account": protoreflect.StringKind})
}

// The listing is wire contract: a browser app pages through it with the
// relayer's own encoding of these fields (relayer-design.md §6.7), and a
// relayer carries the key's List statement (storage-accounts-design.md §6).
func TestListFilesFields(t *testing.T) {
	pinFields(t, &lv1.ListFilesRequest{}, map[string]int32{"user": 1, "limit": 2, "before_file_id": 3, "authorization": 4})
	pinFields(t, &lv1.ListedFile{}, map[string]int32{"file_id": 1, "data_hash": 2, "file_size": 3, "available_at": 4,
		"public": 5, "object": 6, "paid_by": 7})
	pinFields(t, &lv1.ListFilesResponse{}, map[string]int32{"files": 1, "next_before_file_id": 2})
}

// Hot storage's messages are wire contract: the relayer, the hot nodes, the
// clients and the layout each read the others' fields by number
// (hot-storage-design.md §5, §6, §7.4, §8.1). The ticket ask's fields are
// TestAuthorizeHotDownloadFileIDField's.
func TestHotFields(t *testing.T) {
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
// in payer alone, for an owner of an account paying for itself (§13). While
// the account is unpaid, unpaid_since and reclaim_at say since when and from
// when its data may be erased (§11); email_bound, whether anyone is warned.
func TestStandingFields(t *testing.T) {
	pinFields(t, &lv1.GetStandingRequest{}, map[string]int32{"user": 1, "authorization": 2})
	pinFields(t, &lv1.GetStandingResponse{}, map[string]int32{"account_id": 8, "principal_id": 9, "key_id": 10,
		"verdict": 11, "reason": 12, "resets_at": 13, "allowance_micros": 14, "payer": 15,
		"unpaid_since": 16, "reclaim_at": 17, "email_bound": 18})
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

// The read ticket a hot node presents is wire contract: the layout, the hot
// nodes and the SDKs read it by number (private-reads-design.md §10.2,
// §13.1).
func TestReadTicketFields(t *testing.T) {
	pinFields(t, &lv1.ReadTicket{}, map[string]int32{"start_pos": 1, "count": 2, "token": 3, "expires_at": 4})
}

// A lookup's copy carries the read tickets a hot node reads it with: the
// layout, the hot nodes and transfer read them by number
// (private-reads-design.md §10.3, §13.1).
func TestFileCopyFields(t *testing.T) {
	pinFields(t, &lv1.FileCopy{}, map[string]int32{"file_id": 1, "positions": 2, "tickets": 3})
}

// GetReadTickets' messages are wire contract: the hot nodes and the layout
// read them by number (private-reads-design.md §10.3, §13.1).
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
		"user": 1, "data_hash": 2, "public": 3, "object": 4, "authorization": 5, "paid_by": 6,
		"payer_signed_at": 7, "payer_signature": 8,
	})
	pinFields(t, &lv1.SetFileVisibilityResponse{}, map[string]int32{"file_id": 1, "public": 2, "object": 3, "account_id": 4, "paid_by": 5})
}

// StopPaying's messages are wire contract: the relayer, the SDKs and the
// layout read them by number (paid-by-design.md §4).
func TestStopPayingFields(t *testing.T) {
	pinFields(t, &lv1.StopPayingRequest{}, map[string]int32{"user": 1, "owner": 2, "data_hash": 3, "authorization": 4})
	pinFields(t, &lv1.StopPayingResponse{}, map[string]int32{"stopped": 1})
}

// EndReadGrants' messages are wire contract: the relayer, the SDKs and the
// layout read them by number (private-reads-design.md §6.4, §13.1).
func TestEndReadGrantsFields(t *testing.T) {
	pinFields(t, &lv1.EndReadGrantsRequest{}, map[string]int32{"user": 1, "data_hash": 2, "authorization": 3})
	pinFields(t, &lv1.EndReadGrantsResponse{}, map[string]int32{"file_id": 1, "grants_cutoff": 2})
}

// LU-01: the listing a log reader walks is wire contract: the KV node, the
// relayer, the SDKs and the layout read its fields by number, and a reader
// branches on the owner's state by its enum value.
func TestListUploadsFields(t *testing.T) {
	m := lv1.File_layout_v1_layout_proto.Services().ByName("LayoutService").Methods().ByName("ListUploads")
	if m == nil || m.Input().Name() != "ListUploadsRequest" || m.Output().Name() != "ListUploadsResponse" {
		t.Errorf("LayoutService.ListUploads: %v; want (ListUploadsRequest) returns (ListUploadsResponse)", m)
	}
	want := map[string]int32{"OWNER_STATE_UNSPECIFIED": 0, "OWNER_STATE_ACTIVE": 1, "OWNER_STATE_CLOSING": 2, "OWNER_STATE_ERASING": 3}
	for name, num := range want {
		if got, ok := lv1.OwnerState_value[name]; !ok || got != num {
			t.Errorf("OwnerState_%s = %d (present %v), want %d", name, got, ok, num)
		}
	}
	if len(lv1.OwnerState_value) != len(want) {
		t.Errorf("OwnerState has %d values, this test knows %d", len(lv1.OwnerState_value), len(want))
	}
	pinFields(t, &lv1.ListUploadsRequest{}, map[string]int32{"user": 1, "owner": 2, "label": 3, "from_position": 4, "limit": 5,
		"authorization": 6})
	pinKinds(t, &lv1.ListUploadsRequest{}, map[string]protoreflect.Kind{"user": protoreflect.StringKind, "owner": protoreflect.StringKind,
		"label": protoreflect.BytesKind, "from_position": protoreflect.Uint64Kind, "limit": protoreflect.Uint32Kind,
		"authorization": protoreflect.MessageKind})
	pinFields(t, &lv1.ListedUpload{}, map[string]int32{"file_id": 1, "start_pos": 2, "status": 3, "uploader_account": 4,
		"uploader_key": 5, "file_size": 6, "data_hash": 7, "chunk_hashes": 8, "submitted_at": 9})
	pinKinds(t, &lv1.ListedUpload{}, map[string]protoreflect.Kind{"file_id": protoreflect.Uint64Kind, "start_pos": protoreflect.Uint64Kind,
		"status": protoreflect.EnumKind, "uploader_account": protoreflect.StringKind, "uploader_key": protoreflect.StringKind,
		"file_size": protoreflect.Int64Kind, "data_hash": protoreflect.BytesKind, "chunk_hashes": protoreflect.BytesKind,
		"submitted_at": protoreflect.Int64Kind})
	// RX-05: a listed upload carries no positions: a reader downloads it
	// through a hot node by its file id (kv-replay-design.md S6). Field 10
	// is reserved by number and name.
	listed := (&lv1.ListedUpload{}).ProtoReflect().Descriptor()
	if !listed.ReservedRanges().Has(10) || listed.Fields().ByNumber(10) != nil || !listed.ReservedNames().Has("positions") {
		t.Errorf("ListedUpload field 10 positions is not reserved")
	}
	pinFields(t, &lv1.ListUploadsResponse{}, map[string]int32{"uploads": 1, "complete_through": 2, "state": 3, "erased_through": 4,
		"registry_id": 5})
	pinKinds(t, &lv1.ListUploadsResponse{}, map[string]protoreflect.Kind{"complete_through": protoreflect.Uint64Kind,
		"state": protoreflect.EnumKind, "erased_through": protoreflect.Uint64Kind, "registry_id": protoreflect.BytesKind})
	pinRepeated(t, &lv1.ListUploadsResponse{}, "uploads", protoreflect.MessageKind)
	fields := (&lv1.ListedUpload{}).ProtoReflect().Descriptor().Fields()
	if e := fields.ByName("status").Enum(); e == nil || e.Name() != "FileStatus" {
		t.Errorf("ListedUpload.status is %v, want a FileStatus", e)
	}
	if e := (&lv1.ListUploadsResponse{}).ProtoReflect().Descriptor().Fields().ByName("state").Enum(); e == nil || e.Name() != "OwnerState" {
		t.Errorf("ListUploadsResponse.state is %v, want an OwnerState", e)
	}
}

// ST-09: settling an upload and dropping a restore's hole uploads are wire
// contract: a KV node branches on the settle result by its enum value and
// waits wait_ms, and layoutctl pages DropHoleUploads by its cursor. The
// settle request's fields are TestSettleUploadUserField's.
func TestSettleAndDropHoleFields(t *testing.T) {
	methods := lv1.File_layout_v1_layout_proto.Services().ByName("LayoutService").Methods()
	for name, io := range map[string][2]string{
		"SettleUpload":    {"SettleUploadRequest", "SettleUploadResponse"},
		"DropHoleUploads": {"DropHoleUploadsRequest", "DropHoleUploadsResponse"},
	} {
		m := methods.ByName(protoreflect.Name(name))
		if m == nil || string(m.Input().Name()) != io[0] || string(m.Output().Name()) != io[1] {
			t.Errorf("LayoutService.%s: %v; want (%s) returns (%s)", name, m, io[0], io[1])
		}
	}
	want := map[string]int32{"SETTLE_RESULT_UNSPECIFIED": 0, "SETTLE_RESULT_AVAILABLE": 1, "SETTLE_RESULT_RELEASED": 2,
		"SETTLE_RESULT_TOO_YOUNG": 3, "SETTLE_RESULT_GONE": 4}
	for name, num := range want {
		if got, ok := lv1.SettleResult_value[name]; !ok || got != num {
			t.Errorf("SettleResult_%s = %d (present %v), want %d", name, got, ok, num)
		}
	}
	if len(lv1.SettleResult_value) != len(want) {
		t.Errorf("SettleResult has %d values, this test knows %d", len(lv1.SettleResult_value), len(want))
	}
	pinFields(t, &lv1.SettleUploadResponse{}, map[string]int32{"result": 1, "wait_ms": 2})
	pinKinds(t, &lv1.SettleUploadResponse{}, map[string]protoreflect.Kind{"result": protoreflect.EnumKind,
		"wait_ms": protoreflect.Uint64Kind})
	if e := (&lv1.SettleUploadResponse{}).ProtoReflect().Descriptor().Fields().ByName("result").Enum(); e == nil || e.Name() != "SettleResult" {
		t.Errorf("SettleUploadResponse.result is %v, want a SettleResult", e)
	}
	pinFields(t, &lv1.DropHoleUploadsRequest{}, map[string]int32{"after_file_id": 1, "limit": 2})
	pinKinds(t, &lv1.DropHoleUploadsRequest{}, map[string]protoreflect.Kind{"after_file_id": protoreflect.Uint64Kind,
		"limit": protoreflect.Uint32Kind})
	pinFields(t, &lv1.DropHoleUploadsResponse{}, map[string]int32{"dropped": 1, "unprobed": 2, "next_after_file_id": 3, "done": 4})
	pinRepeated(t, &lv1.DropHoleUploadsResponse{}, "dropped", protoreflect.Uint64Kind)
	pinRepeated(t, &lv1.DropHoleUploadsResponse{}, "unprobed", protoreflect.Uint64Kind)
	pinKinds(t, &lv1.DropHoleUploadsResponse{}, map[string]protoreflect.Kind{"next_after_file_id": protoreflect.Uint64Kind,
		"done": protoreflect.BoolKind})
}
