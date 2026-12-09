package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

// put commits key = value and prints the commit's number; an unknown
// outcome is resolved, never re-run.
func put(ctx context.Context, fs *flag.FlagSet, args []string, stdout io.Writer) int {
	o := newTarget(fs, false, true)
	key := fs.String("key", "", "the key")
	value := fs.String("value", "", "the value")
	done, code := o.parse(args, func() error { return required("key", *key) })
	if code != exitOK {
		return code
	}
	defer done()
	cctx, cancel := context.WithTimeout(ctx, *o.timeout)
	defer cancel()
	n, err := o.clients[0].RunTxn(cctx, func(tx *sdk.Txn) error { return tx.Put(o.s, []byte(*key), []byte(*value)) })
	var unknown *sdk.UnknownOutcomeError
	if errors.As(err, &unknown) {
		n, err = settle(unknown, *o.timeout, *o.window)
	}
	if err != nil {
		return failed(fs, err)
	}
	fmt.Fprintln(stdout, n)
	return exitOK
}

// get prints key's value, at the instance's applied commit or, with
// -fresh, at the layout's last.
func get(ctx context.Context, fs *flag.FlagSet, args []string, stdout io.Writer) int {
	o := newTarget(fs, false, true)
	key := fs.String("key", "", "the key")
	fresh := fs.Bool("fresh", false, "sync the instance to the layout's last commit first")
	done, code := o.parse(args, func() error { return required("key", *key) })
	if code != exitOK {
		return code
	}
	defer done()
	ctx, cancel := context.WithTimeout(ctx, *o.timeout)
	defer cancel()
	var opts []sdk.ReadOption
	if *fresh {
		opts = append(opts, sdk.Fresh())
	}
	v, err := o.clients[0].Get(ctx, o.s, []byte(*key), opts...)
	if err != nil {
		return failed(fs, err)
	}
	if !v.Found {
		return failed(fs, fmt.Errorf("%q not found at commit %d", *key, v.At))
	}
	fmt.Fprintf(stdout, "%s\n", v.Value)
	return exitOK
}
