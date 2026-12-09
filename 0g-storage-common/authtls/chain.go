package authtls

import (
	"context"
	"fmt"
	"math/big"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/bindings"
)

// Compile-time: the chain-backed source implements the verifier-facing
// interface in grpc.go.
var _ OperatorSource = (*ChainOperatorSource)(nil)

// chainReadTimeout bounds a single chain read. Reads run detached from the
// caller's context (context.WithoutCancel): their outcome lands in a shared
// cache, so a caller cancelling mid-call must not surface as a chain
// failure. 10s is generous for one eth_call yet still bounds a hung read now
// that no caller deadline applies.
const chainReadTimeout = 10 * time.Second

// ChainOperatorSource serves ProviderRegistry.getProvider(id).operator. An
// operator is written exactly once, at register(), and no contract path
// mutates it afterwards (deregister only flips status) — so a successful
// lookup is cached forever, with no TTL and no invalidation. Errors are
// never cached: an RPC failure is transient, and an unknown provider may
// register later.
//
// Safe for concurrent use; overlapping fetches of the same id are harmless
// duplicates of an immutable value.
type ChainOperatorSource struct {
	reg *bindings.ProviderRegistry

	mu        sync.Mutex
	operators map[uint64]common.Address
}

// NewChainOperatorSource wraps an already-constructed registry binding;
// dialing and contract address resolution are the caller's concern.
func NewChainOperatorSource(reg *bindings.ProviderRegistry) *ChainOperatorSource {
	return &ChainOperatorSource{reg: reg, operators: make(map[uint64]common.Address)}
}

// Operator returns the operator address registered for providerID.
func (s *ChainOperatorSource) Operator(ctx context.Context, providerID uint64) (common.Address, error) {
	s.mu.Lock()
	op, ok := s.operators[providerID]
	s.mu.Unlock()
	if ok {
		return op, nil
	}

	// Detached from the caller (see chainReadTimeout): a caller-cancelled read
	// must not masquerade as a chain failure, and chain reads behind a shared
	// cache never run on caller contexts.
	callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), chainReadTimeout)
	defer cancel()
	p, err := s.reg.GetProvider(&bind.CallOpts{Context: callCtx}, new(big.Int).SetUint64(providerID))
	if err != nil {
		return common.Address{}, fmt.Errorf("authtls: getProvider(%d): %w", providerID, err)
	}
	// getProvider returns the zero struct rather than reverting for ids that
	// were never registered, so a zero operator means "unknown provider" —
	// and a zero address must never be treated as an identity anyway (it
	// would match any garbage binding whose recovery fails to an empty key).
	if p.Operator == (common.Address{}) {
		return common.Address{}, fmt.Errorf("authtls: provider %d has no operator on chain", providerID)
	}

	s.mu.Lock()
	s.operators[providerID] = p.Operator
	s.mu.Unlock()
	return p.Operator, nil
}
