package register

import (
	"crypto/ecdsa"
	"encoding/hex"
	"errors"
	"fmt"
	"os"

	"github.com/ethereum/go-ethereum/crypto"
)

// WriteKeyFile saves key at path for its owner alone: O_WRONLY|O_CREATE|O_EXCL, mode 0600, "0x", 64 lowercase hex
// and "\n", synced before it returns. An existing path is an error wrapping fs.ErrExist, and nothing is written.
// A file it created but could not fill is removed.
func WriteKeyFile(path string, key *ecdsa.PrivateKey) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("register: save the key: %w", err)
	}
	_, werr := f.WriteString("0x" + hex.EncodeToString(crypto.FromECDSA(key)) + "\n")
	if werr == nil {
		werr = f.Sync()
	}
	if err := errors.Join(werr, f.Close()); err != nil {
		os.Remove(path)
		return fmt.Errorf("register: save the key at %s: %w", path, err)
	}
	return nil
}
