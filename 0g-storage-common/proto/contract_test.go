// Package proto_test pins the generated stubs' WIRE CONTRACT — the enum numbers
// that travel between processes and that no compiler checks.
//
// See layout_contract_test.go for why nothing a compiler enforces is tested
// here.
package proto_test

import (
	"testing"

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
