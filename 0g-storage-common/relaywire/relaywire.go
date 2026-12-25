// Package relaywire is the relayer's HTTP API on the wire
// (relayer-design.md §6): the JSON bodies its requests and answers carry,
// and how they spell their values. File ids and positions are decimal
// strings, since JavaScript numbers stop at 2^53; sizes, chunk indexes and
// counts are numbers, bounded by the limits; data hashes are 64 lower-case
// hex digits, as the clients print them, and labels lower-case hex; chunk
// hashes and write permissions are base64, padded (a []byte's JSON). The
// relayer writes these bodies and the Go client reads them, each through
// this package, so the two cannot drift apart; the TS SDK mirrors them in
// src/relayer.ts.
package relaywire

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/ethereum/go-ethereum/common"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/layout"
)

// Decimal is a file id, a position or a grant's byte count: a decimal
// string on the wire.
type Decimal uint64

func (d Decimal) MarshalJSON() ([]byte, error) {
	return []byte(`"` + strconv.FormatUint(uint64(d), 10) + `"`), nil
}

func (d *Decimal) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("%s is not a decimal string", b)
	}
	n, err := ParseDecimal(s)
	if err != nil {
		return err
	}
	*d = Decimal(n)
	return nil
}

// ParseDecimal reads a file id or a position as a path, a query or a header
// spells it: decimal digits alone, without the sign or space strconv would
// take.
func ParseDecimal(s string) (uint64, error) {
	if s == "" || strings.TrimLeft(s, "0123456789") != "" {
		return 0, fmt.Errorf("%q is not a decimal number", s)
	}
	return strconv.ParseUint(s, 10, 64)
}

// Hash is a data hash: 64 lower-case hex digits on the wire, as the clients
// print it, and read with or without 0x, in either case.
type Hash common.Hash

// ParseHash reads a data hash: 64 hex digits, 0x or not.
func ParseHash(s string) (common.Hash, error) {
	b, err := hex.DecodeString(strings.TrimPrefix(s, "0x"))
	if err != nil || len(b) != common.HashLength {
		return common.Hash{}, fmt.Errorf("%q is not a data hash: want 64 hex digits", s)
	}
	return common.BytesToHash(b), nil
}

// String is h as the API spells it, without 0x.
func (h Hash) String() string { return hex.EncodeToString(h[:]) }

func (h Hash) MarshalJSON() ([]byte, error) { return json.Marshal(h.String()) }

func (h *Hash) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("%s is not a data hash: want 64 hex digits", b)
	}
	got, err := ParseHash(s)
	if err != nil {
		return err
	}
	*h = Hash(got)
	return nil
}

// Label is an upload's label: lower-case hex digits on the wire, without 0x,
// in bodies and query strings alike; "" is no label.
type Label []byte

// ParseLabel reads a label as the API spells it: lower-case hex digits
// alone, of at most layout.MaxLabelSize bytes. Only that spelling is read,
// so a label has one spelling a statement and a request can both carry.
func ParseLabel(s string) ([]byte, error) {
	b, err := hex.DecodeString(s)
	if err != nil || strings.ToLower(s) != s || len(b) > layout.MaxLabelSize {
		return nil, fmt.Errorf("%q is not a label: want at most %d bytes as lower-case hex digits, without 0x", s, layout.MaxLabelSize)
	}
	return b, nil
}

// String is l as the API spells it.
func (l Label) String() string { return hex.EncodeToString(l) }

func (l Label) MarshalJSON() ([]byte, error) { return json.Marshal(l.String()) }

func (l *Label) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("%s is not a label: want a string of lower-case hex digits", b)
	}
	got, err := ParseLabel(s)
	if err != nil {
		return err
	}
	*l = got
	return nil
}

// ChunkRange is the chunks [From, To) of a file, by index: [from, to] on the
// wire.
type ChunkRange struct{ From, To int }

func (r ChunkRange) MarshalJSON() ([]byte, error) { return json.Marshal([2]int{r.From, r.To}) }

// UnmarshalJSON takes exactly two numbers: decoded into a Go array, a third
// would be dropped and a missing second read as 0.
func (r *ChunkRange) UnmarshalJSON(b []byte) error {
	var pair []*int
	if err := json.Unmarshal(b, &pair); err != nil || len(pair) != 2 || pair[0] == nil || pair[1] == nil {
		return fmt.Errorf("%s is not a chunk range [from, to]", b)
	}
	r.From, r.To = *pair[0], *pair[1]
	return nil
}

// ChunkRanges is a list of chunk ranges, [[from, to], …]; none is [].
type ChunkRanges []ChunkRange

func (rs ChunkRanges) MarshalJSON() ([]byte, error) {
	if rs == nil {
		return []byte("[]"), nil
	}
	return json.Marshal([]ChunkRange(rs))
}

// Check refuses a range not within a file of chunks chunks: each must have
// 0 <= from < to <= chunks. A client indexes its leaves by them, so a
// relayer's answer is checked before it is used.
func (rs ChunkRanges) Check(chunks int) error {
	for _, r := range rs {
		if r.From < 0 || r.From >= r.To || r.To > chunks {
			return fmt.Errorf("chunks [%d, %d) are not a range of a file of %d", r.From, r.To, chunks)
		}
	}
	return nil
}

// Moved is where chunks that could not take their reservation position
// landed, by chunk index: [[chunk, "position"], …] on the wire, in chunk
// order; none is [].
type Moved map[int]uint64

func (m Moved) MarshalJSON() ([]byte, error) {
	out := make([][2]any, 0, len(m))
	for _, i := range slices.Sorted(maps.Keys(m)) {
		out = append(out, [2]any{i, Decimal(m[i])})
	}
	return json.Marshal(out)
}

// UnmarshalJSON refuses a chunk named twice, which would leave the position
// that holds it to the order of the pairs.
func (m *Moved) UnmarshalJSON(b []byte) error {
	var pairs [][]json.RawMessage
	if err := json.Unmarshal(b, &pairs); err != nil {
		return errors.New(`moved: want [[chunk, "position"], …]`)
	}
	out := make(Moved, len(pairs))
	for _, p := range pairs {
		var chunk *int
		var pos Decimal
		if len(p) != 2 || json.Unmarshal(p[0], &chunk) != nil || chunk == nil || *chunk < 0 || json.Unmarshal(p[1], &pos) != nil {
			return errors.New(`moved: want [[chunk, "position"], …], a chunk index and a decimal position`)
		}
		if _, dup := out[*chunk]; dup {
			return fmt.Errorf("moved: chunk %d is named twice", *chunk)
		}
		out[*chunk] = uint64(pos)
	}
	*m = out
	return nil
}
