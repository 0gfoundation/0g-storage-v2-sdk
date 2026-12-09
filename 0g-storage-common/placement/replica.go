package placement

// FirstReplica is the replica of a chain of r that a verified read of pos
// asks first. It spreads by a hash of pos, not pos mod r: a stripe holds
// every S-th position, and pos mod r would leave replicas idle whenever S and
// r share a factor. The product wraps at 64 bits. Every client reads by it,
// so cmd/vectors writes cases of it for the clients in other languages
// (testdata/conformance/reads.json).
func FirstReplica(pos uint64, r int) int {
	return int((pos * 0x9E3779B97F4A7C15 >> 32) % uint64(r))
}
