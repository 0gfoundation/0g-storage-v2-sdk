package layoutaddr_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/layoutaddr"
)

// Every address of the table, which the KV instance's kv.layout_address
// meets too: an accepted one names its host:port, the port 443 when absent;
// a refused one is an error naming the forms.
func TestParseReadsTheTable(t *testing.T) {
	b, err := os.ReadFile("testdata/addresses.json")
	if err != nil {
		t.Fatal(err)
	}
	var table struct {
		Accepted [][2]string `json:"accepted"`
		Refused  []string    `json:"refused"`
	}
	if err := json.Unmarshal(b, &table); err != nil {
		t.Fatal(err)
	}
	for _, c := range table.Accepted {
		if got, err := layoutaddr.Parse(c[0]); err != nil || got != c[1] {
			t.Errorf("Parse(%q) = %q, %v; want %q", c[0], got, err, c[1])
		}
	}
	for _, addr := range table.Refused {
		got, err := layoutaddr.Parse(addr)
		if err == nil {
			t.Errorf("Parse(%q) = %q, want an error", addr, got)
		} else if !strings.Contains(err.Error(), "host, host:port, https://host or https://host:port") {
			t.Errorf("Parse(%q): %v, want the forms named", addr, err)
		}
	}
}
