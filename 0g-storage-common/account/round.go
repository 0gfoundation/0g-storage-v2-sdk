package account

import (
	"errors"
	"math"
	"math/bits"
)

// ErrOverflow is an amount that does not fit in an int64.
var ErrOverflow = errors.New("account: amount overflows int64")

// ErrNegative is a negative quantity or rate.
var ErrNegative = errors.New("account: negative quantity or rate")

// microsPerUnit is the scale of quantities and rates: 10^6 micros per unit.
const microsPerUnit = 1_000_000

// Round is Pay's item amount, as the account service computes it
// (money.Round at 49551b2f): quantity × rate / 10^6, rounded half away from
// zero and computed exactly in 128 bits. quantityMicros is in micros of the
// unit, rateMicros in micro-USD per unit, and the amount in micro-USD.
// Storage rounds every amount with it, never with arithmetic of its own.
func Round(quantityMicros, rateMicros int64) (int64, error) {
	if quantityMicros < 0 || rateMicros < 0 {
		return 0, ErrNegative
	}
	hi, lo := bits.Mul64(uint64(quantityMicros), uint64(rateMicros))
	// A product of 2^63 × 10^6 or more cannot round to an int64; refusing it
	// here also keeps q below 2^63, so the round-up cannot wrap.
	if hi >= microsPerUnit/2 {
		return 0, ErrOverflow
	}
	q, r := bits.Div64(hi, lo, microsPerUnit)
	if r*2 >= microsPerUnit {
		q++
	}
	if q > math.MaxInt64 {
		return 0, ErrOverflow
	}
	return int64(q), nil
}
