package kvrecord

import (
	"bytes"
	"errors"
	"fmt"
	"testing"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvlimits"
)

func keys(n int) [][]byte {
	out := make([][]byte, n)
	for i := range out {
		out[i] = fmt.Appendf(nil, "k%d", i)
	}
	return out
}

var (
	put    = Write{Key: []byte("k"), Value: []byte("v")}
	create = Op{Code: kvlimits.OpCreate, Name: []byte("s")}
	grant  = Op{Code: kvlimits.OpGrant, Rights: kvlimits.RightRead}
)

// refusal is an invalid record and the index of its fault.
type refusal struct {
	r     Record
	index uint32
}

// refusals are invalid records of every class: whole-record faults first,
// then entries in order (reads, writes, ops), each at its own index
// (designer's calls 6, 7).
func refusals() map[string]refusal {
	long := bytes.Repeat([]byte{7}, kvlimits.MaxKeySize+1)
	name257 := bytes.Repeat([]byte{7}, kvlimits.MaxNameSize+1)
	whole := kvlimits.WholeRecord
	return map[string]refusal{
		"no entries":       {Record{}, whole},
		"reads only":       {Record{Reads: keys(1)}, whole},
		"65,537 entries":   {Record{Reads: keys(kvlimits.MaxEntries), Writes: []Write{put}}, whole},
		"64 MiB + 1":       {Record{Writes: []Write{{Key: []byte("k"), Value: make([]byte, kvlimits.MaxRecord-76-8+1)}}}, whole},
		"empty read key":   {Record{Reads: [][]byte{[]byte("a"), {}}, Writes: []Write{put}}, 1},
		"1,025-byte read":  {Record{Reads: [][]byte{long}, Writes: []Write{put}}, 0},
		"repeated read":    {Record{Reads: [][]byte{[]byte("a"), []byte("b"), []byte("a")}, Writes: []Write{put}}, 2},
		"empty write key":  {Record{Reads: keys(2), Writes: []Write{put, {Value: []byte("v")}}}, 3},
		"1,025-byte write": {Record{Writes: []Write{{Key: long}}}, 0},
		"repeated write":   {Record{Reads: keys(1), Writes: []Write{put, {Delete: true, Key: []byte("k")}}}, 2},
		"delete w/ value":  {Record{Writes: []Write{{Delete: true, Key: []byte("k"), Value: []byte("v")}}}, 0},
		"op 6":             {Record{Writes: []Write{put}, Ops: []Op{grant, {Code: 6}}}, 2},
		"op 0":             {Record{Ops: []Op{{Code: 0}}}, 0},
		"name 0 bytes":     {Record{Ops: []Op{{Code: kvlimits.OpCreate}}}, 0},
		"name 257 bytes":   {Record{Ops: []Op{{Code: kvlimits.OpCreate, Name: name257}}}, 0},
		"rights 0":         {Record{Reads: keys(1), Ops: []Op{grant, {Code: kvlimits.OpGrant}}}, 2},
		"rights 8":         {Record{Ops: []Op{{Code: kvlimits.OpRevoke, Rights: 8}}}, 0},
		"create by a read": {Record{Reads: keys(1), Ops: []Op{create}}, 1},
		"drop by a write":  {Record{Writes: []Write{put}, Ops: []Op{{Code: kvlimits.OpDrop}}}, 1},
		"two creates":      {Record{Ops: []Op{create, create}}, 0},
		"earliest wins":    {Record{Reads: [][]byte{{}}, Ops: []Op{create}}, 0},
	}
}

// FM-06 – FM-10 (Encode side): Encode refuses what Parse refuses, with the
// index Parse gives.
func TestEncodeRefusesWhatParseRefuses(t *testing.T) {
	for name, c := range refusals() {
		b, err := Encode(c.r)
		var inv *InvalidError
		if !errors.As(err, &inv) {
			t.Errorf("%s: Encode = %d bytes, %v; want an *InvalidError", name, len(b), err)
			continue
		}
		if inv.Index != c.index {
			t.Errorf("%s: index %d, want %d", name, inv.Index, c.index)
		}
	}
}

// FM-07 – FM-09, FM-12 (Encode side): each bound's last allowed value
// encodes, and a key may be once in the reads and once in the writes.
func TestEncodeTakesEachBound(t *testing.T) {
	for name, r := range map[string]Record{
		"64 MiB":            {Writes: []Write{{Key: []byte("k"), Value: make([]byte, kvlimits.MaxRecord-76-8)}}},
		"65,536 entries":    {Reads: keys(kvlimits.MaxEntries - 1), Writes: []Write{put}},
		"1,024-byte key":    {Reads: [][]byte{bytes.Repeat([]byte{7}, kvlimits.MaxKeySize)}, Writes: []Write{put}},
		"read and write k":  {Reads: [][]byte{[]byte("k")}, Writes: []Write{put}},
		"an empty put":      {Writes: []Write{{Key: []byte("k")}}},
		"name 256 bytes":    {Ops: []Op{{Code: kvlimits.OpCreate, Name: bytes.Repeat([]byte{7}, kvlimits.MaxNameSize)}}},
		"rights 7":          {Ops: []Op{{Code: kvlimits.OpGrant, Rights: 7}, {Code: kvlimits.OpRevoke, Rights: 7}}},
		"grant, set public": {Ops: []Op{grant, {Code: kvlimits.OpSetPublic, Public: true}}},
	} {
		if _, err := Encode(r); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
