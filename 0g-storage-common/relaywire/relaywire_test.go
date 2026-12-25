package relaywire

import (
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
)

// A file id or a position is a decimal string both ways: a JavaScript client
// would round a number past 2^53. Only decimal digits are taken.
func TestDecimalIsAString(t *testing.T) {
	b, _ := json.Marshal(struct {
		ID Decimal `json:"id"`
	}{1<<63 + 1})
	if string(b) != `{"id":"9223372036854775809"}` {
		t.Errorf("marshal = %s, want the id as a decimal string", b)
	}
	var got Decimal
	if err := json.Unmarshal([]byte(`"42"`), &got); err != nil || got != 42 {
		t.Errorf("unmarshal \"42\" = %d, %v", got, err)
	}
	for _, bad := range []string{`42`, `"0x2a"`, `"-1"`, `"+1"`, `""`, `"1e3"`, `" 1"`, `null`, `"18446744073709551616"`} {
		if err := json.Unmarshal([]byte(bad), &got); err == nil {
			t.Errorf("unmarshal %s accepted", bad)
		}
	}
}

// ParseDecimal reads an id as a path, a query or a header spells it.
func TestParseDecimal(t *testing.T) {
	if n, err := ParseDecimal("18446744073709551615"); err != nil || n != 1<<64-1 {
		t.Errorf("ParseDecimal(max) = %d, %v", n, err)
	}
	for _, bad := range []string{"", "-1", "+1", "0x2a", "1.0", "1 ", "18446744073709551616"} {
		if _, err := ParseDecimal(bad); err == nil {
			t.Errorf("ParseDecimal(%q) accepted", bad)
		}
	}
}

// A data hash is written as 64 lower-case hex digits and read with or
// without 0x, in either case; anything but 32 bytes is refused.
func TestHash(t *testing.T) {
	const h = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
	for _, s := range []string{h, "0x" + h, strings.ToUpper(h)} {
		got, err := ParseHash(s)
		if err != nil || Hash(got).String() != h {
			t.Errorf("ParseHash(%q) = %x, %v", s, got, err)
		}
	}
	for _, bad := range []string{h[2:], h + "00", "zz" + h[2:], ""} {
		if _, err := ParseHash(bad); err == nil {
			t.Errorf("ParseHash(%q) accepted", bad)
		}
	}
	b, _ := json.Marshal(Hash(common.HexToHash(h)))
	if string(b) != `"`+h+`"` {
		t.Errorf("marshal = %s, want the 64 hex digits", b)
	}
	var got Hash
	if err := json.Unmarshal([]byte(`"0x`+strings.ToUpper(h)+`"`), &got); err != nil || got.String() != h {
		t.Errorf("unmarshal = %s, %v", got, err)
	}
	for _, bad := range []string{`"` + h[2:] + `"`, `7`, `null`} {
		if err := json.Unmarshal([]byte(bad), &got); err == nil {
			t.Errorf("unmarshal %s accepted", bad)
		}
	}
}

// A chunk range is [from, to] and a list of them [[from, to], …], none []. A
// range is exactly two numbers: decoded into a Go array, a third would be
// dropped and a missing second read as 0.
func TestChunkRanges(t *testing.T) {
	b, _ := json.Marshal(ChunkRanges{{From: 0, To: 3}, {From: 5, To: 6}})
	if string(b) != `[[0,3],[5,6]]` {
		t.Errorf("marshal = %s, want [[0,3],[5,6]]", b)
	}
	if b, _ := json.Marshal(ChunkRanges(nil)); string(b) != `[]` {
		t.Errorf("marshal of none = %s, want []", b)
	}
	var got ChunkRanges
	if err := json.Unmarshal([]byte(`[[0,3],[5,6]]`), &got); err != nil || len(got) != 2 || got[1] != (ChunkRange{From: 5, To: 6}) {
		t.Errorf("unmarshal = %v, %v", got, err)
	}
	for _, bad := range []string{`[[0,3,9]]`, `[[1]]`, `[[null,3]]`, `[["0",3]]`, `[[0.5,3]]`, `{"0":3}`} {
		if err := json.Unmarshal([]byte(bad), &got); err == nil {
			t.Errorf("unmarshal %s accepted as %v", bad, got)
		}
	}
}

// Check holds every range within a file of n chunks: 0 <= from < to <= n.
// A client indexes its leaves by them.
func TestChunkRangesCheck(t *testing.T) {
	if err := (ChunkRanges{{From: 0, To: 1}, {From: 3, To: 5}}).Check(5); err != nil {
		t.Errorf("ranges within 5 chunks refused: %v", err)
	}
	for _, bad := range []ChunkRanges{{{From: 0, To: 6}}, {{From: -1, To: 2}}, {{From: 2, To: 2}}, {{From: 3, To: 1}}, {{From: 0, To: 1}, {From: 5, To: 7}}} {
		if err := bad.Check(5); err == nil {
			t.Errorf("Check(%v) of 5 chunks passed", bad)
		}
	}
	if err := ChunkRanges(nil).Check(0); err != nil {
		t.Errorf("no range of an empty file refused: %v", err)
	}
}

// Moved chunks are [[chunk, "position"], …] in chunk order, none []; a chunk
// named twice is refused, as is anything but a chunk index and a decimal.
func TestMoved(t *testing.T) {
	b, _ := json.Marshal(Moved{7: 1 << 40, 2: 99})
	if string(b) != `[[2,"99"],[7,"1099511627776"]]` {
		t.Errorf("marshal = %s, want chunk order, positions as strings", b)
	}
	if b, _ := json.Marshal(Moved(nil)); string(b) != `[]` {
		t.Errorf("marshal of none = %s, want []", b)
	}
	var got Moved
	if err := json.Unmarshal([]byte(`[[2,"99"],[7,"5"]]`), &got); err != nil || len(got) != 2 || got[2] != 99 || got[7] != 5 {
		t.Errorf("unmarshal = %v, %v", got, err)
	}
	for _, bad := range []string{`[[2,99]]`, `[[-1,"5"]]`, `[[2,"5"],[2,"6"]]`, `[["2","5"]]`, `[[2]]`, `[[2,"5",3]]`, `[[null,"5"]]`, `{"2":"5"}`} {
		if err := json.Unmarshal([]byte(bad), &got); err == nil {
			t.Errorf("unmarshal %s accepted", bad)
		}
	}
}

// LB-03: a label is lowercase hex on the wire, without 0x; "" is none. Only
// that spelling of at most layout.MaxLabelSize bytes is read.
func TestLabelJSONIsLowercaseHex(t *testing.T) {
	b, _ := json.Marshal(Label("zg-kv"))
	if string(b) != `"7a672d6b76"` {
		t.Fatalf("marshal = %s, want \"7a672d6b76\"", b)
	}
	if b, _ := json.Marshal(Label(nil)); string(b) != `""` {
		t.Errorf("marshal of no label = %s, want \"\"", b)
	}
	for _, ok := range []string{"", "7a672d6b76", strings.Repeat("ab", 32)} {
		mustParseLabel(t, ok)
	}
	for _, bad := range []string{"7A672D6B76", "0x7a672d6b76", "7a6", strings.Repeat("ab", 33)} {
		mustRefuseLabel(t, bad)
	}
	var got Label
	if err := json.Unmarshal([]byte(`"7a672d6b76"`), &got); err != nil || string(got) != "zg-kv" {
		t.Errorf("unmarshal = %q, %v", got, err)
	}
	for _, bad := range []string{`"0x7a672d6b76"`, `"7A"`, `7`} {
		if err := json.Unmarshal([]byte(bad), &got); err == nil {
			t.Errorf("unmarshal %s accepted", bad)
		}
	}
}

func mustParseLabel(t *testing.T, s string) {
	t.Helper()
	got, err := ParseLabel(s)
	if err != nil {
		t.Errorf("ParseLabel(%q): %v", s, err)
	} else if hex.EncodeToString(got) != s {
		t.Errorf("ParseLabel(%q) = %x", s, got)
	}
}

func mustRefuseLabel(t *testing.T, s string) {
	t.Helper()
	if _, err := ParseLabel(s); err == nil {
		t.Errorf("ParseLabel(%q) accepted", s)
	}
}
