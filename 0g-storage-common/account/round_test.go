package account

import (
	"errors"
	"math"
	"testing"
)

// Round is Pay's item amount: quantity × rate / 10^6, half away from zero,
// exact in 128 bits; a negative input or an amount past int64 is refused,
// and zero is neither.
func TestRoundIsPays(t *testing.T) {
	cases := []struct {
		quantity, rate, want int64
		err                  error
	}{
		{0, 400, 0, nil}, // a zero quantity or rate is an amount of 0, not refused
		{5, 0, 0, nil},
		{1, 1, 0, nil},
		{499_999, 1, 0, nil}, // just under half rounds down
		{500_000, 1, 1, nil}, // half rounds up
		{1_500_000, 1, 2, nil},
		{2_500_000, 1, 3, nil}, // away from zero, not to even
		{1_000_000, 1_000_000, 1_000_000, nil},
		{3_960_000_000_000, 25_000, 99_000_000_000, nil},
		{math.MaxInt64, math.MaxInt64, 0, ErrOverflow},
		{-1, 1, 0, ErrNegative},
		{1, -1, 0, ErrNegative},
		{math.MaxInt64, 1_000_000, math.MaxInt64, nil}, // the largest amount
		// 2^63 × 10^6 − 500 000: its high word, 499 999, passes; the round-up
		// reaches 2^63.
		{127_500_000, 72_340_172_838_076_673, 0, ErrOverflow},
		// High word 999 999: under a bound of 10^6 its quotient, 2^64 − 1,
		// would round up and wrap to 0; the bound of 500 000 refuses it.
		{2_000_005, 9_223_348_978_482_329_602, 0, ErrOverflow},
	}
	for _, c := range cases {
		got, err := Round(c.quantity, c.rate)
		if !errors.Is(err, c.err) || got != c.want {
			t.Errorf("Round(%d, %d) = %d, %v; want %d, %v", c.quantity, c.rate, got, err, c.want, c.err)
		}
	}
}
