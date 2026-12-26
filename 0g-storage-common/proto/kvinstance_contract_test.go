package proto_test

import (
	"slices"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	kv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
)

// FM-24: every field number of kvinstance.v1 is pinned, each message
// exhaustively, so a renumbered or added field is a deliberate step across the
// node and both SDKs.
func TestKvNodeFields(t *testing.T) {
	for _, tc := range []struct {
		m    proto.Message
		want map[string]int32
	}{
		{&kv1.Auth{}, map[string]int32{"issued_at": 1, "signature": 2}},
		{&kv1.WriteHeader{}, map[string]int32{"owner": 1, "data_hash": 2, "size": 3, "signed_at": 4, "signature": 5}},
		{&kv1.WritePart{}, map[string]int32{"header": 1, "data": 2}},
		{&kv1.WriteReply{}, map[string]int32{"verdict": 1, "position": 2, "reason": 3, "entry_index": 4}},
		{&kv1.GetRequest{}, map[string]int32{"stream": 1, "key": 2, "at": 3, "auth": 4}},
		{&kv1.GetPart{}, map[string]int32{"found": 1, "version": 2, "applied": 3, "size": 4, "data": 5}},
		{&kv1.ScanRequest{}, map[string]int32{
			"stream": 1, "from": 2, "to": 3, "prefix": 4, "limit": 5, "reverse": 6, "at": 7, "cursor": 8, "auth": 9,
		}},
		{&kv1.ScanEntry{}, map[string]int32{"key": 1, "version": 2, "size": 3, "value": 4, "value_omitted": 5}},
		{&kv1.ScanReply{}, map[string]int32{"entries": 1, "applied": 2, "cursor": 3}},
		{&kv1.OutcomeRequest{}, map[string]int32{"owner": 1, "stream": 2, "position": 3, "auth": 4}},
		{&kv1.OutcomeReply{}, map[string]int32{"kind": 1, "reason": 2, "entry_index": 3, "applied": 4}},
		{&kv1.Right{}, map[string]int32{"account": 1, "bits": 2}},
		{&kv1.StreamRequest{}, map[string]int32{"owner": 1, "stream": 2, "auth": 3}},
		{&kv1.StreamReply{}, map[string]int32{
			"exists": 1, "created_at": 2, "public": 3, "rights": 4, "applied": 5, "halted": 6,
		}},
		{&kv1.StatusRequest{}, map[string]int32{"owner": 1, "auth": 2}},
		{&kv1.HaltedStream{}, map[string]int32{"stream": 1, "position": 2}},
		{&kv1.StatusReply{}, map[string]int32{
			"applied": 1, "complete_through": 2, "waiting_on": 3, "halted": 4, "owner_halt": 5, "wait": 6, // KG-01
		}},
		{&kv1.DeletableRequest{}, map[string]int32{"owner": 1, "from_position": 2, "limit": 3, "auth": 4}},
		{&kv1.DeletableEntry{}, map[string]int32{"position": 1, "data_hash": 2}},
		{&kv1.DeletableReply{}, map[string]int32{"entries": 1, "more": 2}},
		{&kv1.ForgetRequest{}, map[string]int32{"owner": 1, "positions": 2, "auth": 3}},
		{&kv1.ForgetReply{}, map[string]int32{}},
		{&kv1.ParamsRequest{}, map[string]int32{}},
		{&kv1.ParamsReply{}, map[string]int32{"chunk_size": 1, "account_id": 2}}, // KG-01
		{&kv1.FollowRequest{}, map[string]int32{"owner": 1, "streams": 2}},
		{&kv1.FollowReply{}, map[string]int32{}},
		{&kv1.UnfollowRequest{}, map[string]int32{"owner": 1}},
		{&kv1.UnfollowReply{}, map[string]int32{}},
	} {
		pinFields(t, tc.m, tc.want)
	}
	// Every message of the file is listed above: a new message is a new pin.
	if n := kv1.File_kvinstance_v1_instance_proto.Messages().Len(); n != 28 {
		t.Errorf("kvinstance.v1 has %d messages, this test knows 28: pin the new one", n)
	}
	// waiting_on tells "none" from position 0, so it carries presence.
	if f := (&kv1.StatusReply{}).ProtoReflect().Descriptor().Fields().ByName("waiting_on"); !f.HasPresence() {
		t.Error("StatusReply.waiting_on must be optional")
	}
	// KG-01: the node's account and its wait are plain strings ("" = none).
	for _, f := range []protoreflect.FieldDescriptor{
		(&kv1.ParamsReply{}).ProtoReflect().Descriptor().Fields().ByName("account_id"),
		(&kv1.StatusReply{}).ProtoReflect().Descriptor().Fields().ByName("wait"),
	} {
		if f == nil {
			t.Error("ParamsReply.account_id or StatusReply.wait is missing")
		} else if f.Kind() != protoreflect.StringKind || f.HasPresence() || f.IsList() {
			t.Errorf("%s must be a plain string", f.FullName())
		}
	}
}

// FM-24: the enums by name and number, exhaustively.
func TestKvNodeEnums(t *testing.T) {
	for _, tc := range []struct {
		got  map[string]int32
		want map[string]int32
	}{
		{kv1.OutcomeKind_value, map[string]int32{
			"OUTCOME_KIND_UNSPECIFIED": 0, "OUTCOME_KIND_UNFOLLOWED": 1, "OUTCOME_KIND_PENDING": 2,
			"OUTCOME_KIND_NONE": 3, "OUTCOME_KIND_COMMITTED": 4, "OUTCOME_KIND_CONFLICT": 5,
			"OUTCOME_KIND_DENIED": 6, "OUTCOME_KIND_INVALID": 7,
		}},
		{kv1.Reason_value, map[string]int32{
			"REASON_UNSPECIFIED": 0, "REASON_FORMAT": 1, "REASON_STREAM_ID": 2, "REASON_STREAM_EXISTS": 3,
			"REASON_OWNER_TARGET": 4, "REASON_NOT_OWNER": 5, "REASON_NO_WRITE": 6, "REASON_NO_READ": 7,
			"REASON_NO_ADMIN": 8,
		}},
		{kv1.WriteVerdict_value, map[string]int32{
			"WRITE_VERDICT_UNSPECIFIED": 0, "WRITE_VERDICT_UPLOADED": 1, "WRITE_VERDICT_CONFLICT": 2,
			"WRITE_VERDICT_INVALID": 3, "WRITE_VERDICT_REFUSED": 4,
		}},
	} {
		for name, num := range tc.want {
			if got, ok := tc.got[name]; !ok || got != num {
				t.Errorf("%s = %d (present %v), want %d", name, got, ok, num)
			}
		}
		if len(tc.got) != len(tc.want) {
			t.Errorf("the generated enum has %d values, this test knows %d: %v", len(tc.got), len(tc.want), tc.got)
		}
	}
}

// FM-24: KvNode's and KvAdmin's methods and their streaming shapes, and no
// other method in either service.
func TestKvNodeMethods(t *testing.T) {
	type shape struct{ client, server bool }
	for _, tc := range []struct {
		service string
		want    map[string]shape
	}{
		{"KvNode", map[string]shape{
			"Write": {client: true}, "Get": {server: true}, "Scan": {}, "Outcome": {}, "Stream": {},
			"Status": {}, "Deletable": {}, "Forget": {}, "Params": {},
		}},
		{"KvAdmin", map[string]shape{"Follow": {}, "Unfollow": {}}},
	} {
		sd := kv1.File_kvinstance_v1_instance_proto.Services().ByName(protoreflect.Name(tc.service))
		if sd == nil {
			t.Errorf("service %s is missing", tc.service)
			continue
		}
		var got []string
		for i := range sd.Methods().Len() {
			m := sd.Methods().Get(i)
			got = append(got, string(m.Name()))
			w, ok := tc.want[string(m.Name())]
			if !ok {
				continue
			}
			if m.IsStreamingClient() != w.client || m.IsStreamingServer() != w.server {
				t.Errorf("%s.%s streams client %v server %v, want %v %v",
					tc.service, m.Name(), m.IsStreamingClient(), m.IsStreamingServer(), w.client, w.server)
			}
		}
		var want []string
		for name := range tc.want {
			want = append(want, name)
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s has methods %v, want %v", tc.service, got, want)
		}
	}
	if n := kv1.File_kvinstance_v1_instance_proto.Services().Len(); n != 2 {
		t.Errorf("kvinstance.v1 has %d services, want 2", n)
	}
}
