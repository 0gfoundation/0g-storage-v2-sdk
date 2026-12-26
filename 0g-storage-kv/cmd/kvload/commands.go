package main

import (
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
)

// create creates the owner's stream -name.
func create(ctx context.Context, fs *flag.FlagSet, args []string, stdout io.Writer) int {
	t := newTarget(fs)
	name := fs.String("name", "", "the stream's name")
	return t.run(ctx, args, func() error { return required("name", *name) }, nil, func(ctx context.Context, c *sdk.Client) int {
		r, err := c.Create(ctx, c.Stream(t.owner, *name))
		return written(fs, stdout, r, err)
	})
}

// put writes -value at -k in the owner's stream -name.
func put(ctx context.Context, fs *flag.FlagSet, args []string, stdout io.Writer) int {
	t := newTarget(fs)
	name := fs.String("name", "", "the stream's name")
	k := fs.String("k", "", "the key")
	v := fs.String("value", "", "the value")
	check := func() error { return cmp.Or(required("name", *name), required("k", *k)) }
	return t.run(ctx, args, check, nil, func(ctx context.Context, c *sdk.Client) int {
		r, err := c.Put(ctx, c.Stream(t.owner, *name), []byte(*k), []byte(*v))
		return written(fs, stdout, r, err)
	})
}

// written prints a create's or a put's result: committed <position>, or,
// when the wait ended before the node answered an outcome, pending
// <position> and the error.
func written(fs *flag.FlagSet, stdout io.Writer, r sdk.Result, err error) int {
	switch {
	case err == nil:
		fmt.Fprintf(stdout, "committed %d\n", r.Position)
		return exitOK
	case r.Outcome.Kind == sdk.KindPending:
		fmt.Fprintf(stdout, "pending %d\n", r.Position)
	}
	return failed(fs, err)
}

// get prints the value at -k in the owner's stream -name, at -at or the
// stream's applied position.
func get(ctx context.Context, fs *flag.FlagSet, args []string, stdout io.Writer) int {
	t := newTarget(fs)
	name := fs.String("name", "", "the stream's name")
	k := fs.String("k", "", "the key")
	at := fs.Uint64("at", 0, "the position to read at; 0: the stream's applied position")
	check := func() error { return cmp.Or(required("name", *name), required("k", *k)) }
	return t.run(ctx, args, check, nil, func(ctx context.Context, c *sdk.Client) int {
		v, err := c.Get(ctx, c.Stream(t.owner, *name), []byte(*k), sdk.ReadOptions{At: *at})
		if err != nil {
			return failed(fs, err)
		}
		if !v.Found {
			return failed(fs, fmt.Errorf("not found at %d", v.Applied))
		}
		fmt.Fprintf(stdout, "%s\n", v.Value)
		return exitOK
	})
}

// outcome prints the outcome of the record at -position naming the owner's
// stream -name, as the node answers it once: its kind, then its reason and
// entry index when it has one.
func outcome(ctx context.Context, fs *flag.FlagSet, args []string, stdout io.Writer) int {
	t := newTarget(fs)
	name := fs.String("name", "", "the stream's name")
	position := fs.Uint64("position", 0, "the record's position, as create or put printed it")
	check := func() error {
		if !isSet(fs, "position") {
			return errors.New("-position is required")
		}
		return required("name", *name)
	}
	return t.run(ctx, args, check, nil, func(ctx context.Context, c *sdk.Client) int {
		o, err := c.Outcome(ctx, c.Stream(t.owner, *name), *position)
		if err != nil {
			return failed(fs, err)
		}
		fmt.Fprintln(stdout, kindLine(o.Kind, o.Reason, o.EntryIndex))
		return exitOK
	})
}

// isSet says whether the flag name was given.
func isSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return set
}

// status prints the node's replay of the owner: applied and
// complete_through, then waiting_on, each halted stream, owner_halt and
// wait (why the node waits on the owner, K8) when set.
func status(ctx context.Context, fs *flag.FlagSet, args []string, stdout io.Writer) int {
	t := newTarget(fs)
	return t.run(ctx, args, nil, nil, func(ctx context.Context, c *sdk.Client) int {
		st, err := c.Status(ctx, t.owner)
		if err != nil {
			return failed(fs, err)
		}
		fmt.Fprintf(stdout, "applied %d\ncomplete_through %d\n", st.Applied, st.CompleteThrough)
		if st.WaitingOn != nil {
			fmt.Fprintf(stdout, "waiting_on %d\n", *st.WaitingOn)
		}
		for _, h := range st.Halted {
			fmt.Fprintf(stdout, "halted %s %d\n", hex.EncodeToString(h.Stream[:]), h.Position)
		}
		if st.OwnerHalt != "" {
			fmt.Fprintf(stdout, "owner_halt %s\n", st.OwnerHalt)
		}
		if st.Wait != "" {
			fmt.Fprintf(stdout, "wait %s\n", st.Wait)
		}
		return exitOK
	})
}

// cleanup deletes the owner's records the node lists as deletable, through
// the relayer at -relayer, and has the node forget them. It prints how many
// it deleted, also when a delete failed and stopped it.
func cleanup(ctx context.Context, fs *flag.FlagSet, args []string, stdout io.Writer) int {
	t := newTarget(fs)
	relayer := fs.String("relayer", "", "the relayer's URL, https://host[:port], or http:// to a loopback host")
	check := func() error { return relayerURL(*relayer) }
	uploader := func() sdk.Uploader {
		return newRelayDeleter(strings.TrimSuffix(*relayer, "/"), t.key, relayauth.Domain(t.domain))
	}
	return t.run(ctx, args, check, uploader, func(ctx context.Context, c *sdk.Client) int {
		n, err := c.Cleanup(ctx, t.owner)
		fmt.Fprintf(stdout, "deleted %d\n", n)
		if err != nil {
			return failed(fs, err)
		}
		return exitOK
	})
}

// relayerURL is -relayer's problem, if any. It must be the relayer's root,
// https://host[:port] with no path, query, fragment or user, since cleanup
// forgets what the relayer says it deleted: a path or query would send the
// deletes elsewhere. Plaintext goes to a loopback host alone, as the SDK's
// dial does, so no one on the path can answer for the relayer.
func relayerURL(relayer string) error {
	u, err := url.Parse(relayer)
	bad := relayer == "" || err != nil || u.Host == "" || (u.Path != "" && u.Path != "/") ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.User != nil
	switch {
	case bad || (u.Scheme != "https" && u.Scheme != "http"):
		return fmt.Errorf("-relayer %q is not the relayer's root URL, https://host[:port]", relayer)
	case u.Scheme == "http" && !loopback(u.Hostname()):
		return fmt.Errorf("-relayer %q: plaintext goes to a loopback host alone; use https", relayer)
	}
	return nil
}

// loopback says whether host is a loopback IP literal or localhost.
func loopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
