package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

// acctPrefix is the accounts' keys' prefix: acct/00000000 onwards.
const acctPrefix = "acct/"

func account(i uint64) []byte { return fmt.Appendf(nil, "%s%08d", acctPrefix, i) }

// transfer moves amount between two balances: the bank's one write, which
// a test breaks to see the checks catch it.
var transfer = func(from, to, amount uint64) (uint64, uint64) { return from - amount, to + amount }

// errPresent: the seed found accounts on the stream and wrote nothing.
var errPresent = errors.New("kvload: the stream holds accounts")

// bankLoad is a bank run: -accounts accounts holding -initial each when
// seeded, so their sum is always accounts × initial.
type bankLoad struct {
	*load
	n, v uint64
}

// bankFinal is the bank's final check: every instance, synced to Commit,
// holds the same Accounts balances summing to Total.
type bankFinal struct {
	Seeded   bool   `json:"seeded"`
	Commit   uint64 `json:"commit"`
	Accounts uint64 `json:"accounts"`
	Total    uint64 `json:"total"`
}

// bank seeds the accounts, or reuses them, then runs transfers between
// two random accounts of a random amount within the source's balance,
// checking the sum on every instance every report interval, and at the
// end every instance's balances at one commit.
func bank(ctx context.Context, fs *flag.FlagSet, args []string, stdout io.Writer) int {
	b := &bankLoad{load: newLoad(fs)}
	fs.Uint64Var(&b.n, "accounts", 100, "the accounts, seeded in one transaction: at most the instance's max_commit_keys")
	fs.Uint64Var(&b.v, "initial", 1000, "each account's balance when seeded")
	done, code := b.parse(args, func() error {
		if b.n < 2 || b.v == 0 || b.n > math.MaxUint64/b.v {
			return errors.New("-accounts is at least 2, -initial at least 1, and their product fits 64 bits")
		}
		return b.valid()
	})
	if code != exitOK {
		return code
	}
	defer done()
	seeded, err := b.seed(ctx)
	if err != nil {
		return failed(fs, err)
	}
	b.drive(ctx, b.job, b.check)
	final, err := b.final(seeded)
	return b.finish(stdout, "bank", final, err)
}

// seed writes the accounts in one transaction unless the stream holds
// some: those it reuses, which must be the run's, summing to its total.
func (b *bankLoad) seed(ctx context.Context) (bool, error) {
	c := b.clients[0]
	call, cancel := context.WithTimeout(ctx, *b.timeout)
	defer cancel()
	_, err := c.RunTxn(call, func(tx *sdk.Txn) error {
		it := tx.Scan(call, b.s, sdk.ScanOptions{Prefix: []byte(acctPrefix), Limit: 1})
		if it.Next() {
			return errPresent
		} else if err := it.Err(); err != nil {
			return err
		}
		for i := range b.n {
			if err := tx.Put(b.s, account(i), strconv.AppendUint(nil, b.v, 10)); err != nil {
				return err
			}
		}
		return nil
	})
	var unknown *sdk.UnknownOutcomeError
	if errors.As(err, &unknown) {
		_, err = settle(unknown, *b.timeout, *b.window)
	}
	seeded := err == nil
	if err != nil && !errors.Is(err, errPresent) {
		return false, fmt.Errorf("seeding the accounts: %w", err)
	}
	// Every instance reads the accounts fresh before any worker starts: one
	// that has not yet applied the seed begins its transactions at a snapshot
	// without them, which is correct of it and no transfer can use.
	read, cancel := context.WithTimeout(ctx, *b.timeout)
	defer cancel()
	for i, c := range b.clients {
		lg, err := b.read(read, c, sdk.ScanOptions{Fresh: true})
		if err == nil {
			err = b.holds(lg, b.addrs[i])
		}
		if err != nil {
			return seeded, err
		}
		fmt.Fprintf(b.log, "%s: %d accounts of %d at commit %d (seeded: %v)\n", b.addrs[i], b.n, b.v, lg.at, seeded)
	}
	return seeded, nil
}

// job is a transfer between two random accounts, the same two if RunTxn
// re-runs it; an empty source is swapped for the other account, and two
// empty ones skip.
func (b *bankLoad) job(call context.Context, r *rand.Rand) func(*sdk.Txn) error {
	i, j := r.Uint64N(b.n), r.Uint64N(b.n-1)
	if j >= i {
		j++
	}
	return func(tx *sdk.Txn) error {
		from, err := b.balance(call, tx, i)
		if err != nil {
			return err
		}
		to, err := b.balance(call, tx, j)
		if err != nil {
			return err
		}
		src, dst := i, j
		if from == 0 {
			if to == 0 {
				return errSkip
			}
			src, dst, from, to = j, i, to, from
		}
		from, to = transfer(from, to, 1+r.Uint64N(from))
		if err := tx.Put(b.s, account(src), strconv.AppendUint(nil, from, 10)); err != nil {
			return err
		}
		return tx.Put(b.s, account(dst), strconv.AppendUint(nil, to, 10))
	}
}

func (b *bankLoad) balance(ctx context.Context, tx *sdk.Txn, i uint64) (uint64, error) {
	v, err := tx.Get(ctx, b.s, account(i))
	if err != nil {
		return 0, err
	}
	n, err := strconv.ParseUint(string(v.Value), 10, 64)
	if !v.Found || err != nil {
		return 0, violated("%s is %q at commit %d (found: %v), not a balance", account(i), v.Value, v.At, v.Found)
	}
	return n, nil
}

// ledger is the accounts at one commit.
type ledger struct {
	at       uint64
	keys     []string
	balances []uint64
	total    uint64
}

// read is the accounts at the commit o names (none: the instance's
// applied one); a value that is not a balance, or a sum past 64 bits, is
// a *violation.
func (b *bankLoad) read(ctx context.Context, c *sdk.Client, o sdk.ScanOptions) (ledger, error) {
	o.Prefix = []byte(acctPrefix)
	it := c.Scan(ctx, b.s, o)
	var lg ledger
	for it.Next() {
		v, err := it.Value()
		if err != nil {
			return lg, err
		}
		n, err := strconv.ParseUint(string(v), 10, 64)
		if err != nil || lg.total+n < lg.total {
			return lg, violated("%s is %q at commit %d, past a balance or the sum's 64 bits", it.Entry().Key, v, it.At())
		}
		lg.keys, lg.balances, lg.total = append(lg.keys, string(it.Entry().Key)), append(lg.balances, n), lg.total+n
	}
	lg.at = it.At()
	return lg, it.Err()
}

// holds is nil when lg is the run's accounts summing to its total, a
// *violation naming the instance otherwise.
func (b *bankLoad) holds(lg ledger, instance string) error {
	if n := uint64(len(lg.keys)); n != b.n || lg.total != b.n*b.v {
		return violated("instance %s at commit %d: %d accounts summing to %d, want %d summing to %d",
			instance, lg.at, n, lg.total, b.n, b.n*b.v)
	}
	return nil
}

// check is the report line's: every instance's accounts at its applied
// commit sum to the total.
func (b *bankLoad) check(ctx context.Context) (string, error) {
	var at []string
	for i, c := range b.clients {
		lg, err := b.read(ctx, c, sdk.ScanOptions{})
		if err != nil {
			return "", fmt.Errorf("instance %s: %w", b.addrs[i], err)
		}
		if err := b.holds(lg, b.addrs[i]); err != nil {
			return "", err
		}
		at = append(at, strconv.FormatUint(lg.at, 10))
	}
	return fmt.Sprintf("sum %d at %s", b.n*b.v, strings.Join(at, ",")), nil
}

// final syncs every instance to one commit, past every transfer of the
// run, and requires the same balances on each, summing to the total.
func (b *bankLoad) final(seeded bool) (bankFinal, error) {
	f := bankFinal{Seeded: seeded}
	n, err := b.syncPoint(account(0))
	if err != nil {
		return f, err
	}
	f.Commit = n
	var first ledger
	for i, c := range b.clients {
		ctx, cancel := context.WithTimeout(context.Background(), *b.timeout)
		lg, err := b.read(ctx, c, sdk.ScanOptions{At: n})
		cancel()
		if err == nil && lg.at != n {
			err = violated("instance %s read commit %d, asked for %d", b.addrs[i], lg.at, n)
		}
		if err == nil {
			err = b.holds(lg, b.addrs[i])
		}
		if err != nil {
			return f, err
		}
		if i == 0 {
			first, f.Accounts, f.Total = lg, uint64(len(lg.keys)), lg.total
		} else if !slices.Equal(lg.keys, first.keys) || !slices.Equal(lg.balances, first.balances) {
			return f, violated("at commit %d, instance %s and instance %s hold different balances", n, b.addrs[0], b.addrs[i])
		}
	}
	return f, nil
}
