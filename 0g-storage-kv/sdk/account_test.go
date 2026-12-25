package sdk_test

import (
	"testing"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvkeys"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

// GO-03
func TestAccountIDs(t *testing.T) {
	a, err := sdk.ParseAccountID("01938A8E-0000-7000-8000-00000000000A")
	if err != nil || a.String() != "01938a8e-0000-7000-8000-00000000000a" {
		t.Fatalf("%v %v", a, err)
	}
	for _, bad := range []string{"", "01938a8e00007000800000000000000a", "01938a8e-0000-7000-8000-00000000000", "01938a8e-0000-7000-8000-00000000000g"} {
		if _, err := sdk.ParseAccountID(bad); err == nil {
			t.Errorf("ParseAccountID(%q) accepted", bad)
		}
	}
	if sdk.StreamID(a, "s") != kvkeys.StreamID(a, []byte("s")) {
		t.Fatal("StreamID is not kvkeys.StreamID")
	}
}
