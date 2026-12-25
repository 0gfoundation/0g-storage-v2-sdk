package kvlimits_test

import (
	"math"
	"testing"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvlimits"
)

// FM-03: every K1 constant has the design's value, and the smallest record
// is a bare header.
func TestLimits(t *testing.T) {
	if kvlimits.Magic != "ZGKV" {
		t.Errorf("Magic = %q, want ZGKV", kvlimits.Magic)
	}
	if kvlimits.Version != uint16(1) {
		t.Errorf("Version = %d, want 1", kvlimits.Version)
	}
	if kvlimits.Blind != uint64(math.MaxUint64) {
		t.Errorf("Blind = %d, want MaxUint64", kvlimits.Blind)
	}
	if kvlimits.WholeRecord != uint32(0xFFFFFFFF) {
		t.Errorf("WholeRecord = %#x, want 0xFFFFFFFF", kvlimits.WholeRecord)
	}
	for name, c := range map[string]struct{ got, want int }{
		"HeaderSize":   {kvlimits.HeaderSize, 76},
		"StablePrefix": {kvlimits.StablePrefix, 56},
		"MinRecord":    {kvlimits.MinRecord, 76},
		"MaxRecord":    {kvlimits.MaxRecord, 67_108_864},
		"MaxEntries":   {kvlimits.MaxEntries, 65_536},
		"MaxKeySize":   {kvlimits.MaxKeySize, 1_024},
		"MaxNameSize":  {kvlimits.MaxNameSize, 256},
		"MaxPartSize":  {kvlimits.MaxPartSize, 1 << 20},
		"MaxScanLimit": {kvlimits.MaxScanLimit, 1_000},
	} {
		if c.got != c.want {
			t.Errorf("%s = %d, want %d", name, c.got, c.want)
		}
	}
	for name, c := range map[string]struct{ got, want uint8 }{
		"WritePut":    {kvlimits.WritePut, 1},
		"WriteDelete": {kvlimits.WriteDelete, 2},
		"OpCreate":    {kvlimits.OpCreate, 1},
		"OpGrant":     {kvlimits.OpGrant, 2},
		"OpRevoke":    {kvlimits.OpRevoke, 3},
		"OpSetPublic": {kvlimits.OpSetPublic, 4},
		"OpDrop":      {kvlimits.OpDrop, 5},
		"RightRead":   {kvlimits.RightRead, 1},
		"RightWrite":  {kvlimits.RightWrite, 2},
		"RightAdmin":  {kvlimits.RightAdmin, 4},
	} {
		if c.got != c.want {
			t.Errorf("%s = %d, want %d", name, c.got, c.want)
		}
	}
	if kvlimits.MinRecord != kvlimits.HeaderSize {
		t.Errorf("MinRecord %d != HeaderSize %d", kvlimits.MinRecord, kvlimits.HeaderSize)
	}
}
