# 0g-storage-kv

A key-value store on 0G Storage. Every write is a record: a file the owner's
account uploads under the label `zg-kv`. KV nodes replay the records of each
owner that admits them, in storage's order, and answer reads. Storage alone decides a record's
fate (available or released); a node only reports what replay made of it.
`sdk` is the Go client of one node; `cmd/kvload` drives a node from the shell.

## Install

```bash
go get github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk@v0.7.0
```

`kvload` comes in every platform's release archive beside `client` (the client
README's [Install](../0g-storage-client/README.md#install)), or builds from
source ([kvload](#kvload)). Anyone can run a KV node: each release ships
`zg_kv` for Linux x86-64 in its `kv-node` archive, with an example config and
the runner's guide.

## Dial

```go
key, _ := crypto.HexToECDSA(os.Getenv("KV_KEY")) // a key of an accountd account
c, err := sdk.Dial(ctx, "kv.example:7600", key, sdk.Options{})
defer c.Close()
s := c.Stream(owner, "orders") // owner: sdk.ParseAccountID("<owner account id>")
```

`sdk.Options{}` verifies the node's TLS against the system roots and signs
under `kvauth.Testnet()`. Set `TLS` for other roots, `Domain` for another
chain. `Insecure: true` dials plaintext, to a loopback host alone (a local
node on `127.0.0.1`). Dial asks the node's `Params` once, so a wrong address
or an unverified node fails here. Every read and `Outcome`/`Info` call is
signed as `ZgKvRead`; `Status`, `Deletable` and Cleanup's forget as `ZgKvOwner`,
answered for keys of the owner account alone.

## Being replayed

A node is an ordinary storage client: it lists an owner's records and
downloads them through hot nodes, billed to the owner, as the owner's log
reader of `zg-kv`. It replays an owner only when both hold, so the owner
takes two steps:

1. Make the node's account its log reader, with a key of an owner or admin
   of the owner account. `c.Account()` is that account, as the node's
   `Params` answered at Dial (`""` until the node has looked its key up:
   Dial again):

   ```sh
   client grant-log-reader -reader <node account id> -label zg-kv -user-key owner.key
   ```

   The nodes one operator runs share the account, so one grant admits them
   all.
2. Ask the node's operator to follow the owner.

Until both, the node serves the owner as one it does not follow: a write
through it is refused, a read denied, and a wait ends `sdk.ErrUnfollowed`.
`c.Status(ctx, owner)` tells the owner why a node it follows waits on it
(`Status.Wait`, `kvload status`'s `wait` line): `not_a_log_reader`, the
grant is missing, or `owner_cannot_pay`, the owner cannot pay for the
node's downloads; `""` when it does not wait.
Every record a node downloads is billed to the owner, and a node replaying
from position 0 (a new node, a re-follow) pays again. A revoke
(`client revoke-log-reader`) stops the node at its next listing; once the
revoke has stood an hour, by default, the node drops the owner's state,
and a later grant replays the owner from 0.

## Owner and writers

The owner creates a stream (`c.Create(ctx, s)`), grants rights
(`c.Grant(ctx, s, account, sdk.Read|sdk.Write)`; only the owner grants
`sdk.Admin`), sets it public (`c.SetPublic`) and drops it (`c.Drop`). A writer
other than the owner needs two things: the owner's storage upload grant for
the label (`client grant -grantee <writer account id> -label zg-kv -user-key
owner.key`, which lets it spend the owner's money) and the stream's write
right. A reader needs the read right, a public stream, or to be the owner.

An upload-only key (its accountd `storage.read` flag off) holds none of its
account's rights at a node. It writes blind records only (`Put`, `Delete`, and
`Run`s that read nothing) and learns no outcome: its writes end in `none`,
never re-sent, and its `Drop` ends in `none` as well.

## Reads and transactions

`c.Get(ctx, s, key, sdk.ReadOptions{})` and `c.Scan(ctx, s, sdk.ScanOptions{...})`
answer at the stream's applied position, or at `At`. `Put` and `Delete` are
blind: they read nothing and never conflict. `Run` reads and writes in one
record:

```go
r, err := c.Run(ctx, s, func(tx *sdk.Txn) error {
	v, err := tx.Get([]byte("count"))
	if err != nil {
		return err
	}
	tx.Put([]byte("count"), next(v.Value))
	return nil
})
```

A key read changed after the snapshot is a conflict: `Run` calls the function
again on a new transaction, from new reads at a new snapshot. Keep it free of
other side effects. A `Run` that writes nothing sends nothing.

## Outcomes and re-sends

A write waits for its record's outcome: `r.Position` is the record's position
(its file id − 1), `r.Outcome.Kind` is `committed`, or the error is a
`*sdk.Refused` naming `conflict`, `denied`, `invalid`, `none` or `refused`
(the node's pre-check).
The SDK sends at most `1 + MaxResends` records per write (`MaxResends` is 3 by
default), counting conflict re-runs and hole re-sends together. It re-sends a
`none` only when the node's `Stream` answer, at an applied position above the
record, shows the stream existing and created below it: the upload was
released or deleted. Every other `none`, `denied` and `invalid` is final.

Only the node's answer or your context ends a wait; there is no timeout. A
halted owner, an unreachable node or a node too busy to read keeps it asking
every `OutcomePoll`. A
wait that ends without an outcome returns `r.Position` with `KindPending`:
the record may still commit. Keep the position and ask later with
`c.Outcome(ctx, s, position)`; nothing is re-sent or deleted. `kvload put`
prints `pending <position>` for it. A node that answers `unfollowed` does not
follow the owner, or the owner has not made its account a log reader, and
knows no fate: the wait ends the same way, with
`sdk.ErrUnfollowed`, and the record may still commit, so never send it again.
Any other error from a write (a `Write` that broke, a direct upload that
failed, the context ending during the upload) leaves the record's fate
unknown: the record may exist, so it is never re-sent; ask `Outcome` with the
position if you have one, and `Cleanup` removes it if a node lists it as
deletable.

## Direct writes

With `Uploader:` set, records go through your own storage client instead of
the node; `*relayclient.Client` implements it:

```go
rc, err := relayclient.New("https://relayer.example", key, relayauth.Testnet(), relayclient.Options{})
c, err := sdk.Dial(ctx, "kv.example:7600", key, sdk.Options{Uploader: rc})
```

The file id storage answers gives the position; the wait is the same.

## Cleanup

`c.Cleanup(ctx, owner)` deletes, through the `Uploader`, only the records the
node lists as deletable: non-records, records stored `conflict`, `denied` or
`invalid`, and records of a dropped or missing stream. It deletes each by its
data hash under `zg-kv`, expecting file id position + 1, so it never deletes a
later upload of the same bytes; then it has the node forget them. A failed
delete stops it; the rest stay listed. A DROP record is never listed: a
committed drop keeps its file.

## Halts

`c.Status(ctx, owner)` shows the node's replay of the owner. An owner halt
(`Status.OwnerHalt`) is the node's: storage's repair or the operator's runbook
clears it, and the SDK only waits. A stream halted by a record of an unknown
format version (`Status.Halted`) ends when the nodes are upgraded. Only if no
node release applies that version does the owner delete the record, with the
storage client; the SDK never deletes it:

```sh
client uploads -label zg-kv -from <position> -limit 1 -user-key owner.key
client delete -label zg-kv -expect-file-id <position + 1> -hash <data hash> -user-key owner.key
```

`uploads` gives the data hash of file id `<position + 1>`.

## kvload

```sh
go build -o kvload ./cmd/kvload
export KVLOAD_KEY=<hex key>          # or -key /etc/0g/<kv-key>, a 0600 file
kvload create  -node kv.example:7600 -owner <owner account id> -name orders
kvload put     -node kv.example:7600 -owner <owner account id> -name orders -k a -value 1
kvload get     -node kv.example:7600 -owner <owner account id> -name orders -k a
kvload outcome -node kv.example:7600 -owner <owner account id> -name orders -position <position>
kvload status  -node kv.example:7600 -owner <owner account id>
kvload cleanup -node kv.example:7600 -owner <owner account id> -relayer https://relayer.example
kvload version
```

`create` and `put` print `committed <position>`, or `pending <position>` when
`-timeout` (30 s) ends the wait first. `-ca` names PEM roots for the node's
TLS; `-insecure` dials plaintext to a loopback node (the default `-node` is
`127.0.0.1:7600`). `-chain-id` and `-payouts` pick the signing domain, the
testnet's by default. `cleanup`'s `-relayer` is the relayer's root URL, https
(or http to a loopback host); before its first delete it checks that the
relayer's `/v1/info` names the signing domain, it follows no redirect, and it
counts a delete only as the relayer's answer for that file id, so a wrong URL
deletes and forgets nothing. Exit status: 0 done, 1 failed, 2 a usage error.
