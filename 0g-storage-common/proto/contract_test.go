// Package proto_test pins the generated stubs' WIRE CONTRACT — the enum numbers
// that travel between processes and that no compiler checks.
//
// See layout_contract_test.go for why nothing a compiler enforces is tested
// here.
package proto_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	sv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/storagev1"
)

// TestEntryStateEnumValues pins the EntryState wire numbers. These decide whether
// a position reads as DATA, EMPTY or HOLE — the difference between a file being
// available, missing, or permanently fenced — so a renumbering would corrupt
// availability probes without breaking a single build.
func TestEntryStateEnumValues(t *testing.T) {
	for _, tc := range []struct {
		name string
		got  sv1.EntryState
		want int32
	}{
		{"ENTRY_STATE_UNSPECIFIED", sv1.EntryState_ENTRY_STATE_UNSPECIFIED, 0},
		{"ENTRY_STATE_EMPTY", sv1.EntryState_ENTRY_STATE_EMPTY, 1},
		{"ENTRY_STATE_DATA", sv1.EntryState_ENTRY_STATE_DATA, 2},
		{"ENTRY_STATE_HOLE", sv1.EntryState_ENTRY_STATE_HOLE, 3},
	} {
		if int32(tc.got) != tc.want {
			t.Errorf("EntryState_%s = %d, want %d", tc.name, int32(tc.got), tc.want)
		}
	}
}

// TestRefusalReasonEnumValues pins the RefusalReason wire numbers (NR-01): the
// reason a node's Refusal names is what every reader acts on — wait for the
// epoch, re-token, give up, read another copy (storage-unit-design.md §5).
//
// The list is exhaustive on purpose: a reason added to the proto without a
// line here fails this test, which is the reminder to decide what readers do
// with it.
func TestRefusalReasonEnumValues(t *testing.T) {
	want := map[string]int32{
		"REFUSAL_REASON_UNSPECIFIED":                    0,
		"REFUSAL_REASON_OVERWRITE":                      1,
		"REFUSAL_REASON_WRONG_EPOCH":                    2,
		"REFUSAL_REASON_OUT_OF_SPACE":                   3,
		"REFUSAL_REASON_CAPACITY_EXHAUSTED":             4,
		"REFUSAL_REASON_WRITE_CAPABILITY_MISSING":       5,
		"REFUSAL_REASON_WRITE_CAPABILITY_INVALID":       6,
		"REFUSAL_REASON_WRITE_CAPABILITY_EXPIRED":       7,
		"REFUSAL_REASON_WRITE_CAPABILITY_USER_MISMATCH": 8,
		"REFUSAL_REASON_WRITE_CAPABILITY_OUT_OF_RANGE":  9,
		"REFUSAL_REASON_NODE_BUSY":                      10,
		"REFUSAL_REASON_READ_TICKET_MISSING":            11,
		"REFUSAL_REASON_READ_TICKET_INVALID":            12,
		"REFUSAL_REASON_READ_TICKET_EXPIRED":            13,
		"REFUSAL_REASON_READ_TICKET_USER_MISMATCH":      14,
		"REFUSAL_REASON_READ_TICKET_OUT_OF_RANGE":       15,
	}
	for name, num := range want {
		got, ok := sv1.RefusalReason_value[name]
		if !ok {
			t.Errorf("RefusalReason_%s is missing from the generated enum", name)
			continue
		}
		if got != num {
			t.Errorf("RefusalReason_%s = %d, want %d", name, got, num)
		}
	}
	if len(sv1.RefusalReason_value) != len(want) {
		t.Errorf("the generated enum has %d reasons, this test knows %d — a reason was added; "+
			"decide how readers must treat it, then list it here: generated = %v",
			len(sv1.RefusalReason_value), len(want), sv1.RefusalReason_value)
	}
}

// TestRefusalFields pins the Refusal a node's refusal carries (NR-01).
func TestRefusalFields(t *testing.T) {
	pinFields(t, &sv1.Refusal{}, map[string]int32{"reason": 1, "retry": 2, "current_epoch": 3})
}

// A Read carries its ticket by number: the hot nodes and the clients set it,
// and the node reads it (private-reads-design.md §10.4).
func TestReadRequestFields(t *testing.T) {
	pinFields(t, &sv1.ReadRequest{}, map[string]int32{"epoch": 1, "position": 2, "ticket": 3})
}

// A node's metadata reports by number whether it requires a read ticket and
// its clock: the layout pools no node below read_protocol 1 and alerts on the
// clock's skew (private-reads-design.md §10.5).
func TestGetMetadataFields(t *testing.T) {
	pinFields(t, &sv1.GetMetadataResponse{}, map[string]int32{
		"epoch": 1, "tail": 2, "used_bytes": 3, "quota_bytes": 4, "read_protocol": 5, "now": 6,
	})
}

// RM-05: buf generate never deletes, so a removed proto's stubs would stay
// and still build: every package under gen/ is one proto directory's.
func TestGenHoldsOneDirPerProto(t *testing.T) {
	entries, err := os.ReadDir("gen")
	if err != nil {
		t.Fatal(err)
	}
	var stubs []string
	for _, e := range entries {
		stubs = append(stubs, e.Name())
	}
	protos, err := filepath.Glob("*/v*/*.proto")
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, p := range protos {
		want = append(want, strings.ReplaceAll(filepath.Dir(p), "/", ""))
	}
	slices.Sort(want)
	want = slices.Compact(want)
	if !slices.Equal(stubs, want) {
		t.Errorf("gen/ holds %v, the protos are %v: delete a removed proto's stubs by hand", stubs, want)
	}
}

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

// pinKinds checks each of want's fields of m has its kind, singular.
func pinKinds(t *testing.T, m proto.Message, want map[string]protoreflect.Kind) {
	t.Helper()
	d := m.ProtoReflect().Descriptor()
	for name, kind := range want {
		f := d.Fields().ByTextName(name)
		if f == nil || f.Kind() != kind || f.Cardinality() == protoreflect.Repeated {
			t.Errorf("%s.%s is %v, want a singular %v", d.Name(), name, f, kind)
		}
	}
}

// pinRepeated checks m's field name is a repeated field of kind.
func pinRepeated(t *testing.T, m proto.Message, name string, kind protoreflect.Kind) {
	t.Helper()
	d := m.ProtoReflect().Descriptor()
	if f := d.Fields().ByTextName(name); f == nil || f.Kind() != kind || f.Cardinality() != protoreflect.Repeated {
		t.Errorf("%s.%s is %v, want a repeated %v", d.Name(), name, f, kind)
	}
}
