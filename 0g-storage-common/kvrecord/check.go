package kvrecord

import "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvlimits"

// check is K1's validity rules over a Record, in Parse's order: the size and
// the counts (whole-record faults), then reads, writes and ops in order, each
// fault at its entry's index (designer's calls 6, 7).
func check(r Record) error {
	whole := &InvalidError{Index: kvlimits.WholeRecord}
	if size(r) > kvlimits.MaxRecord {
		return whole
	}
	n := len(r.Reads) + len(r.Writes) + len(r.Ops)
	if n > kvlimits.MaxEntries || len(r.Writes)+len(r.Ops) == 0 {
		return whole
	}
	at := func(i int) error { return &InvalidError{Index: uint32(i)} }

	reads := make(map[string]struct{}, len(r.Reads))
	for i, k := range r.Reads {
		if _, dup := reads[string(k)]; dup || !keyOK(k) {
			return at(i)
		}
		reads[string(k)] = struct{}{}
	}
	base := len(r.Reads)
	writes := make(map[string]struct{}, len(r.Writes))
	for j, w := range r.Writes {
		if _, dup := writes[string(w.Key)]; dup || !keyOK(w.Key) || (w.Delete && len(w.Value) != 0) {
			return at(base + j)
		}
		writes[string(w.Key)] = struct{}{}
	}
	base += len(r.Writes)
	for k, o := range r.Ops {
		if !opOK(o, n) {
			return at(base + k)
		}
	}
	return nil
}

// keyOK reports whether k is 1–MaxKeySize bytes.
func keyOK(k []byte) bool { return len(k) >= 1 && len(k) <= kvlimits.MaxKeySize }

// opOK reports whether o is a valid op of a record of n entries: a known
// code, CREATE and DROP alone, a CREATE's name 1–MaxNameSize bytes, and
// GRANT/REVOKE rights non-zero with no unknown bit.
func opOK(o Op, n int) bool {
	switch o.Code {
	case kvlimits.OpCreate:
		return n == 1 && len(o.Name) >= 1 && len(o.Name) <= kvlimits.MaxNameSize
	case kvlimits.OpDrop:
		return n == 1
	case kvlimits.OpGrant, kvlimits.OpRevoke:
		const all = kvlimits.RightRead | kvlimits.RightWrite | kvlimits.RightAdmin
		return o.Rights != 0 && o.Rights&^all == 0
	case kvlimits.OpSetPublic:
		return true
	}
	return false
}
