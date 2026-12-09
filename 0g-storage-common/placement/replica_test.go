package placement

import "testing"

// A stripe holds every S-th position; with S a multiple of r, pos mod r would
// start every read of the stripe at one replica. FirstReplica starts them at
// each replica of the chain.
func TestFirstReplicaSpreadsAStripeOverItsChain(t *testing.T) {
	const r, stripes = 3, 6
	seen := map[int]int{}
	for pos := uint64(0); pos < 600; pos += stripes {
		seen[FirstReplica(pos, r)]++
	}
	for k := range r {
		if seen[k] == 0 {
			t.Fatalf("replica %d is never asked first: %v", k, seen)
		}
	}
}

// The product wraps at 64 bits, as Rust's wrapping_mul and the TS SDK's
// BigInt.asUintN(64) do.
func TestFirstReplicaWrapsAt64Bits(t *testing.T) {
	if got, want := FirstReplica(^uint64(0), 5), int((uint64(0x61C8864680B583EB)>>32)%5); got != want {
		t.Fatalf("FirstReplica(max, 5) = %d, want %d", got, want)
	}
}
