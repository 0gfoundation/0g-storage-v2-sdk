package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"strconv"
	"strings"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

// counterFinal is the counter's final check: the value every instance
// reads at one commit, and what it should be — the value before the run
// plus the commits counted.
type counterFinal struct {
	Commit  uint64 `json:"commit"`
	Initial uint64 `json:"initial"`
	Value   uint64 `json:"value"`
	Want    uint64 `json:"want"`
}

// counter runs -workers concurrent increments of -key. At the end every
// instance, synced to one commit, reads the value before the run plus the
// commits counted; an unknown outcome left unresolved widens that by one.
func counter(ctx context.Context, fs *flag.FlagSet, args []string, stdout io.Writer) int {
	l := newLoad(fs)
	key := fs.String("key", "counter", "the counter's key")
	done, code := l.parse(args, l.valid)
	if code != exitOK {
		return code
	}
	defer done()
	k := []byte(*key)
	call, cancel := context.WithTimeout(ctx, *l.timeout)
	v, err := l.clients[0].Get(call, l.s, k, sdk.Fresh())
	cancel()
	if err != nil {
		return failed(fs, err)
	}
	initial, err := count(k, v)
	if err != nil {
		return failed(fs, err)
	}
	l.drive(ctx, func(call context.Context, _ *rand.Rand) func(*sdk.Txn) error {
		return func(tx *sdk.Txn) error {
			v, err := tx.Get(call, l.s, k)
			if err != nil {
				return err
			}
			n, err := count(k, v)
			if err != nil {
				return err
			}
			return tx.Put(l.s, k, []byte(strconv.FormatUint(n+1, 10)))
		}
	}, func(ctx context.Context) (string, error) {
		var at []string
		for _, c := range l.clients {
			v, err := c.Get(ctx, l.s, k)
			if err != nil {
				return "", err
			}
			at = append(at, fmt.Sprintf("%s at %d", v.Value, v.At))
		}
		return "value " + strings.Join(at, ", "), nil
	})
	final, err := l.counterFinal(k, initial)
	return l.finish(stdout, "counter", final, err)
}

// count is the counter's value: 0 while absent, else a decimal count.
func count(key []byte, v sdk.Value) (uint64, error) {
	if !v.Found {
		return 0, nil
	}
	n, err := strconv.ParseUint(string(v.Value), 10, 64)
	if err != nil {
		return 0, violated("%q holds %q at commit %d, not a count", key, v.Value, v.At)
	}
	return n, nil
}

func (l *load) counterFinal(k []byte, initial uint64) (counterFinal, error) {
	f := counterFinal{Initial: initial}
	n, err := l.syncPoint(k)
	if err != nil {
		return f, err
	}
	f.Commit = n
	for i, c := range l.clients {
		ctx, cancel := context.WithTimeout(context.Background(), *l.timeout)
		v, err := c.Get(ctx, l.s, k, sdk.At(n))
		cancel()
		if err != nil {
			return f, fmt.Errorf("instance %s at commit %d: %w", l.addrs[i], n, err)
		}
		got, err := count(k, v)
		if err != nil {
			return f, err
		}
		if i > 0 && got != f.Value {
			return f, violated("at commit %d, instance %s reads %d and %s %d", n, l.addrs[0], f.Value, l.addrs[i], got)
		}
		f.Value = got
	}
	l.t.mu.Lock()
	commits, unresolved := l.t.commits, l.t.unknown.Unresolved
	l.t.mu.Unlock()
	f.Want = initial + commits
	if f.Value < f.Want || f.Value > f.Want+unresolved {
		return f, violated("the counter is %d at commit %d, want %d: %d before the run and %d commits (%d unresolved)",
			f.Value, n, f.Want, initial, commits, unresolved)
	}
	return f, nil
}
