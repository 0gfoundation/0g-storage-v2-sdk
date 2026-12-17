package proto_test

import (
	"slices"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"

	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
)

// The instance API (kvinstance.v1) is the wire contract between an app's SDK
// and its KV instance, each built from its own stubs. A renumbered field would
// make the SDK read a value's size as its version, or a commit's snapshot as a
// record id, without breaking a build; these tests pin every field's number,
// and list each message's fields exhaustively so that an addition is a
// decision too.

// pinFields checks m's fields are exactly want, by name and number.
func pinFields(t *testing.T, m proto.Message, want map[string]int32) {
	t.Helper()
	d := m.ProtoReflect().Descriptor()
	fields := d.Fields()
	for name, num := range want {
		f := fields.ByTextName(name)
		if f == nil {
			t.Errorf("%s.%s is missing", d.Name(), name)
			continue
		}
		if int32(f.Number()) != num {
			t.Errorf("%s.%s = field %d, want %d", d.Name(), name, f.Number(), num)
		}
	}
	if fields.Len() != len(want) {
		t.Errorf("%s has %d fields, this test knows %d: decide what every reader does with the new one, then list it",
			d.Name(), fields.Len(), len(want))
	}
}

func TestInstanceStatusAndBeginFields(t *testing.T) {
	pinFields(t, &kvinstancev1.StatusRequest{}, map[string]int32{})
	pinFields(t, &kvinstancev1.StatusResponse{}, map[string]int32{"applied": 1, "halted": 2, "halt_reason": 3, "operator": 4})
	pinFields(t, &kvinstancev1.BeginRequest{}, map[string]int32{"min_commit": 1, "fresh": 2})
	pinFields(t, &kvinstancev1.BeginResponse{}, map[string]int32{"snapshot": 1})
}

func TestInstanceReadFields(t *testing.T) {
	pinFields(t, &kvinstancev1.GetRequest{}, map[string]int32{"stream": 1, "key": 2, "at": 3, "fresh": 4})
	pinFields(t, &kvinstancev1.GetPart{}, map[string]int32{"found": 1, "version": 2, "at": 3, "size": 4, "data": 5})
	pinFields(t, &kvinstancev1.ScanRequest{}, map[string]int32{
		"stream": 1, "from": 2, "to": 3, "prefix": 4, "limit": 5, "reverse": 6, "at": 7, "cursor": 8,
	})
	pinFields(t, &kvinstancev1.ScanEntry{}, map[string]int32{"key": 1, "version": 2, "size": 3, "value": 4, "inline": 5})
	pinFields(t, &kvinstancev1.ScanResponse{}, map[string]int32{"entries": 1, "at": 2, "cursor": 3})
}

func TestInstanceCommitFields(t *testing.T) {
	pinFields(t, &kvinstancev1.ReadSet{}, map[string]int32{"stream": 1, "keys": 2, "whole_stream": 3})
	pinFields(t, &kvinstancev1.CommitHeader{}, map[string]int32{"snapshot": 1, "reads": 2, "record": 3, "declaration": 4, "salt": 5})
	pinFields(t, &kvinstancev1.CommitWrite{}, map[string]int32{"stream": 1, "key": 2, "delete": 3, "size": 4})
	pinFields(t, &kvinstancev1.CommitPart{}, map[string]int32{"header": 1, "write": 2, "data": 3, "end": 4, "ack": 5})
	pinFields(t, &kvinstancev1.CommitEnd{}, map[string]int32{})
	pinFields(t, &kvinstancev1.CommitAck{}, map[string]int32{"record": 1})
	pinFields(t, &kvinstancev1.CommitReply{}, map[string]int32{
		"outcome": 1, "commit": 2, "conflict_commit": 3, "conflict_stream": 4, "conflict_key": 5,
		"detail": 6, "unknown": 7, "record": 8, "refusal": 9,
	})
}

// A-11, A-14: a REFUSED reply names its whole Refusal, the layout's, so an
// app learns why, and for an account refusal when it lifts and where to act.
func TestCommitReplyNamesItsRefusal(t *testing.T) {
	pinRefusal(t, &kvinstancev1.CommitReply{})
}

// A-11: a CommitPart is exactly one of header, write, data, end or ack: an
// SDK that sent two in one message would have one silently dropped.
func TestCommitPartIsOneOf(t *testing.T) {
	pinOneof(t, &kvinstancev1.CommitPart{}, "part", "header", "write", "data", "end", "ack")
}

func TestInstanceStreamCallFields(t *testing.T) {
	pinFields(t, &kvinstancev1.CreateStreamRequest{}, map[string]int32{"name": 1})
	pinFields(t, &kvinstancev1.StreamRequest{}, map[string]int32{"stream": 1})
	// A member is a principal, named by its id (storage-accounts-design.md §12).
	pinFields(t, &kvinstancev1.MemberRequest{}, map[string]int32{"stream": 1, "principal_id": 2})
	// capped false clears the cap; capped true sets it, 0 included.
	pinFields(t, &kvinstancev1.WriterCapRequest{}, map[string]int32{
		"stream": 1, "principal_id": 2, "capped": 3, "max_record_bytes_per_day": 4,
	})
}

// A-11: Commit streams its reply: an uploaded event naming the record, which
// the caller acknowledges before any Commit attempt, then the reply.
func TestCommitStreamsItsEvents(t *testing.T) {
	var commit *grpc.StreamDesc
	for i, s := range kvinstancev1.Instance_ServiceDesc.Streams {
		if s.StreamName == "Commit" {
			commit = &kvinstancev1.Instance_ServiceDesc.Streams[i]
		}
	}
	if commit == nil || !commit.ClientStreams || !commit.ServerStreams {
		t.Fatalf("Commit is %+v, want a stream both ways", commit)
	}
	pinFields(t, &kvinstancev1.CommitEvent{}, map[string]int32{"uploaded": 1, "reply": 2})
	pinFields(t, &kvinstancev1.CommitUploaded{}, map[string]int32{"record": 1, "declaration": 2})
	pinOneof(t, &kvinstancev1.CommitEvent{}, "event", "uploaded", "reply")
}

// pinOneof checks m has one oneof, name, holding exactly fields.
func pinOneof(t *testing.T, m proto.Message, name string, fields ...string) {
	t.Helper()
	d := m.ProtoReflect().Descriptor()
	if d.Oneofs().Len() != 1 {
		t.Fatalf("%s has %d oneofs, want 1", d.Name(), d.Oneofs().Len())
	}
	o := d.Oneofs().Get(0)
	if string(o.Name()) != name || o.Fields().Len() != len(fields) {
		t.Fatalf("%s's oneof is %s of %d fields, want %s of %d", d.Name(), o.Name(), o.Fields().Len(), name, len(fields))
	}
	for _, f := range fields {
		if fd := d.Fields().ByTextName(f); fd == nil || fd.ContainingOneof() != o {
			t.Errorf("%s.%s is not in the oneof", d.Name(), f)
		}
	}
}

// A-11: the instance forwards the owner's calls.
func TestInstanceForwardsTheOwnershipCalls(t *testing.T) {
	var methods []string
	for _, m := range kvinstancev1.Instance_ServiceDesc.Methods {
		methods = append(methods, m.MethodName)
	}
	for _, want := range []string{"RevokeAdmin", "OfferOwnership", "WithdrawOffer", "AcceptOwnership", "DropStream"} {
		if !slices.Contains(methods, want) {
			t.Errorf("the instance does not serve %s", want)
		}
	}
	// A stream is offered to an account, named by its id (storage-accounts-design.md §12).
	pinFields(t, &kvinstancev1.OfferRequest{}, map[string]int32{"stream": 1, "to_account": 2})
}
