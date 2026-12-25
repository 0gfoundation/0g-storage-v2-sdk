package kvauth

import (
	"encoding/binary"
	"fmt"
	"math"

	"github.com/ethereum/go-ethereum/crypto"
)

// Each method's argsHash: keccak256 of the call's big-endian arguments not
// already in its statement, where a byte string is its u16 length and its
// bytes. A byte string longer than 65,535 bytes (every key and cursor is at
// most kvlimits.MaxKeySize) or more than 2^32-1 positions have no encoding:
// they panic, a caller's bug, since a truncated length would sign other
// arguments.

// GetArgs is Get's: len ‖ key.
func GetArgs(key []byte) [32]byte {
	return crypto.Keccak256Hash(appendBytes(nil, key))
}

// ScanArgs is Scan's: len ‖ from ‖ len ‖ to ‖ len ‖ prefix ‖ limit u32 ‖
// reverse u8 ‖ len ‖ cursor.
func ScanArgs(from, to, prefix []byte, limit uint32, reverse bool, cursor []byte) [32]byte {
	b := appendBytes(nil, from)
	b = appendBytes(b, to)
	b = appendBytes(b, prefix)
	b = binary.BigEndian.AppendUint32(b, limit)
	if reverse {
		b = append(b, 1)
	} else {
		b = append(b, 0)
	}
	b = appendBytes(b, cursor)
	return crypto.Keccak256Hash(b)
}

// OutcomeArgs is Outcome's: owner[16] ‖ position u64.
func OutcomeArgs(owner [16]byte, position uint64) [32]byte {
	return crypto.Keccak256Hash(binary.BigEndian.AppendUint64(owner[:], position))
}

// StreamArgs is Stream's: owner[16].
func StreamArgs(owner [16]byte) [32]byte { return crypto.Keccak256Hash(owner[:]) }

// StatusArgs is Status's: no arguments, keccak256 of nothing.
func StatusArgs() [32]byte { return crypto.Keccak256Hash() }

// DeletableArgs is Deletable's: from u64 ‖ limit u32.
func DeletableArgs(from uint64, limit uint32) [32]byte {
	return crypto.Keccak256Hash(binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint64(nil, from), limit))
}

// ForgetArgs is Forget's: n u32 ‖ positions u64….
func ForgetArgs(positions []uint64) [32]byte {
	if uint64(len(positions)) > math.MaxUint32 {
		panic(fmt.Sprintf("kvauth: %d positions, more than a u32 counts", len(positions)))
	}
	b := binary.BigEndian.AppendUint32(make([]byte, 0, 4+8*len(positions)), uint32(len(positions)))
	for _, p := range positions {
		b = binary.BigEndian.AppendUint64(b, p)
	}
	return crypto.Keccak256Hash(b)
}

// appendBytes appends len u16 ‖ v.
func appendBytes(b, v []byte) []byte {
	if len(v) > math.MaxUint16 {
		panic(fmt.Sprintf("kvauth: a %d-byte argument, longer than a u16 length", len(v)))
	}
	return append(binary.BigEndian.AppendUint16(b, uint16(len(v))), v...)
}
