package authtls

// Tests for the chain-backed operator source against the REAL contracts on
// go-ethereum's simulated backend: no mocks, no re-implemented contract
// logic. The registry helpers follow the contracts' beacon-proxy pattern
// (UpgradeableBeacon, then BeaconProxy with the initializer's calldata).

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"math/big"
	"sync"
	"testing"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient/simulated"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/bindings"
)

// simChainID is the go-ethereum simulated backend's chain id.
var simChainID = big.NewInt(1337)

// errInjected is what the flaky backend returns when failing is on.
var errInjected = errors.New("injected chain failure")

// ── sim harness ────────────────────────────────────────────────────────────

func genKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := crypto.GenerateKey()
	if err != nil {
		t.Fatalf("gen key: %v", err)
	}
	return k
}

func addrOf(k *ecdsa.PrivateKey) common.Address { return crypto.PubkeyToAddress(k.PublicKey) }

// newSim spins up a simulated backend funding the given keys.
func newSim(t *testing.T, keys ...*ecdsa.PrivateKey) *simulated.Backend {
	t.Helper()
	alloc := types.GenesisAlloc{}
	for _, k := range keys {
		alloc[addrOf(k)] = types.Account{Balance: big.NewInt(1e18)}
	}
	sim := simulated.NewBackend(alloc)
	t.Cleanup(func() { _ = sim.Close() })
	return sim
}

func txOpts(t *testing.T, k *ecdsa.PrivateKey) *bind.TransactOpts {
	t.Helper()
	o, err := bind.NewKeyedTransactorWithChainID(k, simChainID)
	if err != nil {
		t.Fatalf("txopts: %v", err)
	}
	return o
}

// deployBeaconProxy deploys impl -> UpgradeableBeacon -> BeaconProxy(initData)
// and returns the proxy address. The OZ-upgradeable contracts disable their
// initializers in the constructor, so the bare impl cannot be used directly.
func deployBeaconProxy(t *testing.T, sim *simulated.Backend, admin *ecdsa.PrivateKey, implAddr common.Address, initData []byte) common.Address {
	t.Helper()
	beaconAddr, _, _, err := bindings.DeployUpgradeableBeacon(txOpts(t, admin), sim.Client(), implAddr, addrOf(admin))
	if err != nil {
		t.Fatalf("deploy beacon: %v", err)
	}
	sim.Commit()

	proxyAddr, _, _, err := bindings.DeployBeaconProxy(txOpts(t, admin), sim.Client(), beaconAddr, initData)
	if err != nil {
		t.Fatalf("deploy proxy: %v", err)
	}
	sim.Commit()
	return proxyAddr
}

// deployRegistry deploys a ProviderRegistry behind a beacon proxy.
func deployRegistry(t *testing.T, sim *simulated.Backend, admin *ecdsa.PrivateKey) common.Address {
	t.Helper()
	implAddr, _, _, err := bindings.DeployProviderRegistry(txOpts(t, admin), sim.Client())
	if err != nil {
		t.Fatalf("deploy registry impl: %v", err)
	}
	sim.Commit()

	abiObj, err := bindings.ProviderRegistryMetaData.GetAbi()
	if err != nil {
		t.Fatalf("registry abi: %v", err)
	}
	initData, err := abiObj.Pack("initialize", addrOf(admin))
	if err != nil {
		t.Fatalf("pack registry initialize: %v", err)
	}
	return deployBeaconProxy(t, sim, admin, implAddr, initData)
}

// registerProvider grants REGISTRAR_ROLE to op and self-registers it
// (register is keyed off msg.sender); provider ids are sequential from 1.
func registerProvider(t *testing.T, sim *simulated.Backend, admin, op *ecdsa.PrivateKey, reg *bindings.ProviderRegistry) {
	t.Helper()
	registrarRole, err := reg.REGISTRARROLE(&bind.CallOpts{})
	if err != nil {
		t.Fatalf("REGISTRAR_ROLE: %v", err)
	}
	if _, err := reg.GrantRole(txOpts(t, admin), registrarRole, addrOf(op)); err != nil {
		t.Fatalf("grant REGISTRAR_ROLE: %v", err)
	}
	sim.Commit()
	if _, err := reg.Register(txOpts(t, op), common.Address{0xee} /* payout, unused here */); err != nil {
		t.Fatalf("register: %v", err)
	}
	sim.Commit()
}

// ── flaky backend ──────────────────────────────────────────────────────────

// flakyBackend wraps the sim client, counting every eth_call and optionally
// failing them — the call-counting trick that proves whether an answer came
// from the cache or the chain, and a down chain simulated without killing the
// backend the setup transactions still need.
type flakyBackend struct {
	bind.ContractBackend

	mu    sync.Mutex
	calls int
	fail  bool
}

func newFlaky(sim *simulated.Backend) *flakyBackend {
	return &flakyBackend{ContractBackend: sim.Client()}
}

func (b *flakyBackend) CallContract(ctx context.Context, call ethereum.CallMsg, blockNumber *big.Int) ([]byte, error) {
	b.mu.Lock()
	b.calls++
	fail := b.fail
	b.mu.Unlock()
	if fail {
		return nil, errInjected
	}
	return b.ContractBackend.CallContract(ctx, call, blockNumber)
}

func (b *flakyBackend) setFail(fail bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.fail = fail
}

func (b *flakyBackend) callCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls
}

// ── ChainOperatorSource ────────────────────────────────────────────────────

type operatorFixture struct {
	sim   *simulated.Backend
	admin *ecdsa.PrivateKey
	chain *flakyBackend
	regTx *bindings.ProviderRegistry // setup txs, direct client
	src   *ChainOperatorSource
	ops   []*ecdsa.PrivateKey // ops[i] operates provider i+1
}

// setupOperator deploys the registry, registers providers 1..nRegistered
// (funding nKeys operator keys so tests can register more later), and
// returns a ChainOperatorSource bound through the flaky backend.
func setupOperator(t *testing.T, nRegistered, nKeys int) *operatorFixture {
	t.Helper()
	admin := genKey(t)
	ops := make([]*ecdsa.PrivateKey, nKeys)
	for i := range ops {
		ops[i] = genKey(t)
	}
	sim := newSim(t, append([]*ecdsa.PrivateKey{admin}, ops...)...)
	regAddr := deployRegistry(t, sim, admin)

	regTx, err := bindings.NewProviderRegistry(regAddr, sim.Client())
	if err != nil {
		t.Fatalf("bind registry (tx): %v", err)
	}
	for _, op := range ops[:nRegistered] {
		registerProvider(t, sim, admin, op, regTx)
	}
	chain := newFlaky(sim)
	reg, err := bindings.NewProviderRegistry(regAddr, chain)
	if err != nil {
		t.Fatalf("bind registry (flaky): %v", err)
	}
	return &operatorFixture{sim: sim, admin: admin, chain: chain, regTx: regTx, src: NewChainOperatorSource(reg), ops: ops}
}

func (f *operatorFixture) mustOperator(t *testing.T, providerID uint64, want common.Address, desc string) {
	t.Helper()
	got, err := f.src.Operator(context.Background(), providerID)
	if err != nil {
		t.Fatalf("%s: Operator(%d): %v", desc, providerID, err)
	}
	if got != want {
		t.Fatalf("%s: Operator(%d) = %s, want %s", desc, providerID, got, want)
	}
}

// TestChainOperatorSourceCachesForever: a registered provider resolves to
// its operator, and the second lookup is answered by the cache alone — the
// chain can be down (flaky backend failing) and the answer still arrives,
// which is the strongest possible forever-cache proof.
func TestChainOperatorSourceCachesForever(t *testing.T) {
	f := setupOperator(t, 1, 1)

	f.mustOperator(t, 1, addrOf(f.ops[0]), "first lookup")
	afterFirst := f.chain.callCount()

	f.chain.setFail(true)
	f.mustOperator(t, 1, addrOf(f.ops[0]), "cached lookup with chain down")
	if got := f.chain.callCount(); got != afterFirst {
		t.Fatalf("cached lookup hit the chain: %d calls, want %d", got, afterFirst)
	}
}

// TestChainOperatorSourceErrorsNeverCached covers every error class the
// brief forbids caching. On the real contract getProvider(unknown) returns
// the zero struct rather than reverting, so "unknown provider" and "zero
// operator address" are one and the same on-chain shape — both surface as
// an error here. RPC failures error too, and a later registration (or chain
// recovery) is picked up because nothing negative was retained.
func TestChainOperatorSourceErrorsNeverCached(t *testing.T) {
	f := setupOperator(t, 1, 2)
	ctx := context.Background()

	// Unknown id → zero operator → error; retried on every call (no
	// negative cache), still an error.
	if _, err := f.src.Operator(ctx, 2); err == nil {
		t.Fatal("Operator(2): want error for unregistered provider")
	}
	before := f.chain.callCount()
	if _, err := f.src.Operator(ctx, 2); err == nil {
		t.Fatal("Operator(2) again: want error for unregistered provider")
	}
	if got := f.chain.callCount(); got <= before {
		t.Fatalf("unknown-provider error was cached: %d calls, want > %d", got, before)
	}

	// RPC failure on a REGISTERED but not-yet-cached id → error, not cached.
	f.chain.setFail(true)
	if _, err := f.src.Operator(ctx, 1); !errors.Is(err, errInjected) {
		t.Fatalf("Operator(1) with chain down = %v, want wrapped %v", err, errInjected)
	}
	f.chain.setFail(false)
	f.mustOperator(t, 1, addrOf(f.ops[0]), "after chain recovery")

	// Provider 2 registers later: the earlier misses left no trace, so the
	// new registration resolves immediately.
	registerProvider(t, f.sim, f.admin, f.ops[1], f.regTx)
	f.mustOperator(t, 2, addrOf(f.ops[1]), "after late registration")

	// Provider id 0 is never valid (ids start at 1).
	if _, err := f.src.Operator(ctx, 0); err == nil {
		t.Fatal("Operator(0): want error")
	}
}

// TestChainOperatorSourceCallerCancelDetached: operator reads are detached
// from the caller's context, so an already-cancelled
// caller still resolves a registered provider instead of surfacing a
// manufactured "chain failure".
func TestChainOperatorSourceCallerCancelDetached(t *testing.T) {
	f := setupOperator(t, 1, 1)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	got, err := f.src.Operator(cancelled, 1)
	if err != nil {
		t.Fatalf("Operator with cancelled caller: %v, want success from the detached read", err)
	}
	if want := addrOf(f.ops[0]); got != want {
		t.Fatalf("Operator = %s, want %s", got, want)
	}
}

// TestChainOperatorSourceConcurrent: concurrent readers over a mix of
// cached, uncached, and unknown ids. Run under -race; hits must return the
// right operator and misses must keep erroring.
func TestChainOperatorSourceConcurrent(t *testing.T) {
	f := setupOperator(t, 2, 2)
	want := []common.Address{addrOf(f.ops[0]), addrOf(f.ops[1])}

	const goroutines, iters = 8, 40
	var wg sync.WaitGroup
	errs := make(chan error, goroutines)
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			ctx := context.Background()
			for i := 0; i < iters; i++ {
				id := uint64(1 + (g+i)%2)
				got, err := f.src.Operator(ctx, id)
				if err != nil {
					errs <- err
					return
				}
				if got != want[id-1] {
					errs <- errors.New("wrong operator for provider " + got.Hex())
					return
				}
				if i%5 == 0 {
					if _, err := f.src.Operator(ctx, 99); err == nil {
						errs <- errors.New("Operator(99): want error")
						return
					}
				}
			}
		}(g)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent reader: %v", err)
	}
}
