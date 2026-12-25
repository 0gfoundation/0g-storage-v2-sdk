package sdk

import "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/kvkeys"

// AccountID is an accountd account id: 16 bytes, written as UUID text.
type AccountID [16]byte

// ParseAccountID parses the canonical 8-4-4-4-12 UUID text, hex digits in
// either case.
func ParseAccountID(s string) (AccountID, error) { return kvkeys.ParseAccount(s) }

// String is the account id's lowercase UUID text.
func (a AccountID) String() string { return kvkeys.FormatAccount(a) }

// StreamID is the id of the owner's stream with this name (K1); any byte
// string is a name.
func StreamID(owner AccountID, name string) [32]byte { return kvkeys.StreamID(owner, []byte(name)) }

// Stream names one stream: its owner, its name and their id.
type Stream struct {
	Owner AccountID
	Name  string
	ID    [32]byte
}

// Stream names the owner's stream with this name.
func (c *Client) Stream(owner AccountID, name string) Stream {
	return Stream{Owner: owner, Name: name, ID: StreamID(owner, name)}
}
