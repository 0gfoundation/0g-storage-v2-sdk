package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	accountsvc "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
)

// createStream creates a stream named -name, the instance's operator its
// owner, and prints its id.
func createStream(ctx context.Context, fs *flag.FlagSet, args []string, stdout io.Writer) int {
	o := newTarget(fs, false, false)
	name := fs.String("name", "", "the stream's name")
	done, code := o.parse(args, func() error { return required("name", *name) })
	if code != exitOK {
		return code
	}
	defer done()
	ctx, cancel := context.WithTimeout(ctx, *o.timeout)
	defer cancel()
	info, err := o.clients[0].CreateStream(ctx, *name)
	if err != nil {
		return failed(fs, err)
	}
	fmt.Fprintf(stdout, "%x\n", info.GetStream())
	return exitOK
}

// grant makes the principal -writer names a writer of the stream: the call
// of an admin's instance, as the stream's creator's is.
func grant(ctx context.Context, fs *flag.FlagSet, args []string, stdout io.Writer) int {
	o := newTarget(fs, false, true)
	writer := fs.String("writer", "", "the id of the principal made a writer of the stream (a UUID)")
	done, code := o.parse(args, func() error { return principalID(*writer) })
	if code != exitOK {
		return code
	}
	defer done()
	ctx, cancel := context.WithTimeout(ctx, *o.timeout)
	defer cancel()
	if _, err := o.clients[0].GrantWriter(ctx, o.s, *writer); err != nil {
		return failed(fs, err)
	}
	fmt.Fprintf(stdout, "%s writes %x\n", *writer, o.s)
	return exitOK
}

// drop drops the stream: the owner's call. Once the drop is applied the
// stream reads absent, and its records' bytes leave its owner's bill.
func drop(ctx context.Context, fs *flag.FlagSet, args []string, stdout io.Writer) int {
	o := newTarget(fs, false, true)
	done, code := o.parse(args, func() error { return nil })
	if code != exitOK {
		return code
	}
	defer done()
	ctx, cancel := context.WithTimeout(ctx, *o.timeout)
	defer cancel()
	if _, err := o.clients[0].DropStream(ctx, o.s); err != nil {
		return failed(fs, err)
	}
	fmt.Fprintf(stdout, "dropped %x\n", o.s)
	return exitOK
}

// writeCap caps the record bytes the writer -writer names may have admitted
// to the stream in a UTC day at -bytes-per-day (0 admits none), or with
// -clear lifts its cap: an admin's call. A record counts on the UTC day it
// was submitted, from its upload until it is released, so uncommitted
// records count, and the refusal comes at upload.
func writeCap(ctx context.Context, fs *flag.FlagSet, args []string, stdout io.Writer) int {
	o := newTarget(fs, false, true)
	writer := fs.String("writer", "", "the id of the writer's principal (a UUID)")
	perDay := fs.Uint64("bytes-per-day", 0, "the record bytes the writer may have admitted to the stream in a UTC day; 0 admits none, -clear lifts the cap")
	lift := fs.Bool("clear", false, "lift the writer's cap")
	done, code := o.parse(args, func() error {
		set := false
		fs.Visit(func(f *flag.Flag) { set = set || f.Name == "bytes-per-day" })
		if set == *lift {
			return errors.New("exactly one of -bytes-per-day and -clear is required")
		}
		return principalID(*writer)
	})
	if code != exitOK {
		return code
	}
	defer done()
	ctx, cancel := context.WithTimeout(ctx, *o.timeout)
	defer cancel()
	if *lift {
		if _, err := o.clients[0].ClearWriterCap(ctx, o.s, *writer); err != nil {
			return failed(fs, err)
		}
		fmt.Fprintf(stdout, "%s writes %x uncapped\n", *writer, o.s)
		return exitOK
	}
	if _, err := o.clients[0].SetWriterCap(ctx, o.s, *writer, *perDay); err != nil {
		return failed(fs, err)
	}
	fmt.Fprintf(stdout, "%s may write %d bytes a day to %x\n", *writer, *perDay, o.s)
	return exitOK
}

// principalID checks that -writer names a principal by its id.
func principalID(writer string) error {
	if _, ok := accountsvc.CanonicalID(writer); !ok {
		return fmt.Errorf("-writer %q is not a principal's id (a UUID)", writer)
	}
	return nil
}
