package proto_test

import (
	"slices"
	"testing"

	"google.golang.org/protobuf/proto"

	kvv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvv1"
)

// The KV enums are wire contract in the same way (layout_contract_test.go):
// kv_streams.state stores the stream states, an instance that read CONFLICT as
// SNAPSHOT_TOO_OLD would re-run at the wrong snapshot, and one that read a DROP
// entry as a COMMIT would apply a stream's deletion as a record.

func TestStreamStateEnumValues(t *testing.T) {
	for _, tc := range []struct {
		name string
		got  kvv1.StreamState
		want int32
	}{
		{"STREAM_STATE_UNSPECIFIED", kvv1.StreamState_STREAM_STATE_UNSPECIFIED, 0},
		{"STREAM_STATE_ACTIVE", kvv1.StreamState_STREAM_STATE_ACTIVE, 1},
		{"STREAM_STATE_DROPPED", kvv1.StreamState_STREAM_STATE_DROPPED, 3},
		{"STREAM_STATE_DROPPING", kvv1.StreamState_STREAM_STATE_DROPPING, 4},
	} {
		if int32(tc.got) != tc.want {
			t.Errorf("StreamState_%s = %d, want %d", tc.name, int32(tc.got), tc.want)
		}
	}
}

func TestRoleEnumValues(t *testing.T) {
	for _, tc := range []struct {
		name string
		got  kvv1.Role
		want int32
	}{
		{"ROLE_UNSPECIFIED", kvv1.Role_ROLE_UNSPECIFIED, 0},
		{"ROLE_ADMIN", kvv1.Role_ROLE_ADMIN, 1},
		{"ROLE_WRITER", kvv1.Role_ROLE_WRITER, 2},
	} {
		if int32(tc.got) != tc.want {
			t.Errorf("Role_%s = %d, want %d", tc.name, int32(tc.got), tc.want)
		}
	}
}

func TestOutcomeEnumValues(t *testing.T) {
	for _, tc := range []struct {
		name string
		got  kvv1.Outcome
		want int32
	}{
		{"OUTCOME_UNSPECIFIED", kvv1.Outcome_OUTCOME_UNSPECIFIED, 0},
		{"OUTCOME_COMMITTED", kvv1.Outcome_OUTCOME_COMMITTED, 1},
		{"OUTCOME_CONFLICT", kvv1.Outcome_OUTCOME_CONFLICT, 2},
		{"OUTCOME_SNAPSHOT_TOO_OLD", kvv1.Outcome_OUTCOME_SNAPSHOT_TOO_OLD, 3},
		{"OUTCOME_NEW_SEQUENCER", kvv1.Outcome_OUTCOME_NEW_SEQUENCER, 4},
		{"OUTCOME_REFUSED", kvv1.Outcome_OUTCOME_REFUSED, 5},
	} {
		if int32(tc.got) != tc.want {
			t.Errorf("Outcome_%s = %d, want %d", tc.name, int32(tc.got), tc.want)
		}
	}
}

func TestEntryKindEnumValues(t *testing.T) {
	for _, tc := range []struct {
		name string
		got  kvv1.EntryKind
		want int32
	}{
		{"ENTRY_KIND_UNSPECIFIED", kvv1.EntryKind_ENTRY_KIND_UNSPECIFIED, 0},
		{"ENTRY_KIND_COMMIT", kvv1.EntryKind_ENTRY_KIND_COMMIT, 1},
		{"ENTRY_KIND_DROP", kvv1.EntryKind_ENTRY_KIND_DROP, 2},
	} {
		if int32(tc.got) != tc.want {
			t.Errorf("EntryKind_%s = %d, want %d", tc.name, int32(tc.got), tc.want)
		}
	}
}

// G-03: ownership moves by offer and accept, and the owner's calls are
// served.
func TestKVServiceOwnershipCalls(t *testing.T) {
	var methods []string
	for _, m := range kvv1.KVService_ServiceDesc.Methods {
		methods = append(methods, m.MethodName)
	}
	for _, want := range []string{"OfferOwnership", "WithdrawOffer", "AcceptOwnership", "RevokeAdmin", "DropStream"} {
		if !slices.Contains(methods, want) {
			t.Errorf("KVService does not serve %s", want)
		}
	}
}

// V-18: every log entry carries the tag the layout drew at its decide, a
// KVSync page the tag of the entry it is asked from, and a Commit reply its
// snapshot's, which an instance checks against the entry it applied last,
// and the read tickets of its record (private-reads-design.md §11.2).
func TestLogEntryTagFields(t *testing.T) {
	pinFields(t, &kvv1.LogEntry{}, map[string]int32{
		"commit": 1, "kind": 2, "record": 3, "data_hash": 4, "size": 5, "positions": 6, "chunk_hashes": 7,
		"committer_principal": 8, "format_version": 9, "counts": 10, "write_keys_hash": 11, "drop_stream": 12,
		"reclaimed": 13, "tag": 14, "tickets": 15,
	})
	pinFields(t, &kvv1.KVSyncResponse{}, map[string]int32{"entries": 1, "last": 2, "from_tag": 3})
}

// A stream names its accounts and principals by the account service's ids
// (storage-accounts-design.md §7, §12): caller is the signing key's address,
// and admins and writers hold principal ids.
func TestKVStreamAndMemberFields(t *testing.T) {
	pinFields(t, &kvv1.StreamInfo{}, map[string]int32{
		"stream": 1, "name": 2, "creator_principal": 3, "state": 5, "admins": 6, "writers": 7, "tail": 8,
		"drop_mark": 9, "owner_account": 11, "pending_account": 12, "dropped_at": 15,
		"writer_caps": 16,
	})
	pinFields(t, &kvv1.MemberRequest{}, map[string]int32{"caller": 1, "stream": 2, "principal_id": 3})
	pinFields(t, &kvv1.OfferOwnershipRequest{}, map[string]int32{"caller": 1, "stream": 2, "to_account": 3})
}

// A writer's cap travels in SetWriterCap's request and comes back in
// StreamInfo.writer_caps (field 16, pinned with StreamInfo's other fields in
// TestKVStreamAndMemberFields).
func TestWriterCapFields(t *testing.T) {
	pinFields(t, &kvv1.WriterCapRequest{}, map[string]int32{
		"caller": 1, "stream": 2, "principal_id": 3, "capped": 4, "max_record_bytes_per_day": 5,
	})
	pinFields(t, &kvv1.WriterCap{}, map[string]int32{"principal_id": 1, "max_record_bytes_per_day": 2})
}

// V-17, V-18: a Commit reply carries its snapshot's tag beside the entries
// after it, and a REFUSED one its whole Refusal, the layout's: the reason
// and an account refusal's grounds (D9).
func TestCommitResponseFields(t *testing.T) {
	pinFields(t, &kvv1.CommitResponse{}, map[string]int32{
		"outcome": 1, "commit": 2, "conflict_commit": 3, "conflict_stream": 4, "conflict_key": 5,
		"detail": 6, "entries": 7, "snapshot_tag": 8, "refusal": 9,
	})
	pinRefusal(t, &kvv1.CommitResponse{})
}

// pinRefusal checks that msg's refusal is a layout.v1.Refusal: the reason
// and an account refusal's account_reason, resets_at and console_url.
func pinRefusal(t *testing.T, msg proto.Message) {
	t.Helper()
	d := msg.ProtoReflect().Descriptor()
	f := d.Fields().ByName("refusal")
	if f == nil || f.Message() == nil || f.Message().FullName() != "layout.v1.Refusal" {
		t.Errorf("%s.refusal is %v, want a layout.v1.Refusal", d.Name(), f)
	}
}

// V-17: a release names the Refusal its uploader gives the record up for,
// the layout's, which the record's tombstone keeps.
func TestReleaseRecordRequestFields(t *testing.T) {
	pinFields(t, &kvv1.ReleaseRecordRequest{}, map[string]int32{"record": 1, "refusal": 2})
	pinRefusal(t, &kvv1.ReleaseRecordRequest{})
}

// kv-remote-access-design.md §6.1: a guarded KV instance asks the layout who
// a key is. The levels are wire contract: an instance that read MANAGE as
// OWN would let a key drop streams, so each value is pinned.
func TestKVServiceLooksUpKeys(t *testing.T) {
	var methods []string
	for _, m := range kvv1.KVService_ServiceDesc.Methods {
		methods = append(methods, m.MethodName)
	}
	if !slices.Contains(methods, "LookupKey") {
		t.Error("KVService does not serve LookupKey")
	}
	pinFields(t, &kvv1.LookupKeyRequest{}, map[string]int32{"caller": 1, "key": 2})
	pinFields(t, &kvv1.LookupKeyResponse{}, map[string]int32{
		"level": 1, "principal_id": 2, "expires_at": 3, "chain_id": 4, "storage_payouts": 5,
	})
	for _, tc := range []struct {
		name string
		got  kvv1.KeyLevel
		want int32
	}{
		{"KEY_LEVEL_UNSPECIFIED", kvv1.KeyLevel_KEY_LEVEL_UNSPECIFIED, 0},
		{"KEY_LEVEL_UNKNOWN", kvv1.KeyLevel_KEY_LEVEL_UNKNOWN, 1},
		{"KEY_LEVEL_NONE", kvv1.KeyLevel_KEY_LEVEL_NONE, 2},
		{"KEY_LEVEL_READ", kvv1.KeyLevel_KEY_LEVEL_READ, 3},
		{"KEY_LEVEL_WRITE", kvv1.KeyLevel_KEY_LEVEL_WRITE, 4},
		{"KEY_LEVEL_MANAGE", kvv1.KeyLevel_KEY_LEVEL_MANAGE, 5},
		{"KEY_LEVEL_OWN", kvv1.KeyLevel_KEY_LEVEL_OWN, 6},
	} {
		if int32(tc.got) != tc.want {
			t.Errorf("KeyLevel_%s = %d, want %d", tc.name, int32(tc.got), tc.want)
		}
	}
	if n := len(kvv1.KeyLevel_name); n != 7 {
		t.Errorf("KeyLevel has %d values, this test knows 7", n)
	}
}
