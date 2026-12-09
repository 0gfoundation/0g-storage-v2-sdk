# 0g-storage-kv

The Go SDK of the transactional key-value store on 0G Storage.
Transactions are serializable across any number of instances: each instance
replays the layout's commit log into a local store, reads at any applied
commit, and commits a transaction by uploading its writes as a record and
asking the layout to commit it.

The instance itself, `zg_kv`, is Rust and ships as a binary in the release
archives; this module holds no Rust. The instance's
[README](../0g-storage-kv/instance/README.md) is its reference: every
configuration key, sizing and metrics.

- `sdk`: the client — reads at a commit, transactions, `RunTxn`, which
  re-runs a transaction on a conflict, bulk loads, the stream calls.
- `sdk/sdktest`: the SDK's contract suite, what any instance must do for
  the SDK, and the proxy its tests fault the transport through.
- `internal/kvexample`: starts the instance the SDK is tested against and
  drives its fakes.
- `cmd/kvload`: smoke and load tests of running instances, through the SDK
  alone.

## Run your own instance on the testnet

Your app talks to an instance of its own, `zg_kv`, on the same host: the
instance keeps a copy of the store, writes your transactions to the testnet's
storage nodes and commits them through its layout service. It runs on Linux
x86-64, Ubuntu 22.04 or later. Run the `zg_kv` of the release the layout
runs, and upgrade it with each minor release: under 0.x a minor release may
change what the instance and the layout say to each other.

**1. Download.** The `linux-amd64` archive on the
[Releases page](https://github.com/0gfoundation/0g-storage-v2-sdk/releases)
holds `zg_kv`, `kvload` and `client`: the client README's
[Install](../0g-storage-client/README.md#install) downloads it and checks it.

**2. The instance's key.** An instance acts with one storage key of the
account that owns its streams and pays for them. Register one with
`client register` (the client README's
[Register a key](../0g-storage-client/README.md#1-register-a-key)) into
`kv.key`, one key per instance:

```bash
./client register -email ada@example.com -user-key kv.key
# client: register: key 0x… registered as 0193a8f0-… in account 0193a8f0-… (principal 0193a8f0-…); saved to kv.key
```

For an org's instance, register a key of a service principal of the org,
with that principal's management key:

```bash
./client register -mgmt-key mgmt.key -account 0193a8f0-… -principal 0193a8f0-… -user-key kv.key
```

Keep the principal id `client register` prints: step 5 grants it.

The key belongs to one instance: a starting instance releases its key's
uncommitted records, so two instances never share a key. To rotate it,
register a new key for the same principal into a new file, point
`storage_key_file` at it, restart the instance, then revoke the old key at the
account service. Roles follow the principal, so the instance keeps every
grant; but a stream's id comes from the key that created it, so keep the ids
`create-stream` printed (step 5).

**3. The account pays.** A stream's owner pays its rent as a user pays for
files: the account pays in USD. On the testnet, 0G funds the account: send
your 0G contact the account id `client register` printed.
It needs an email bound before it holds data, and must cover 7 days' runway
of what it holds plus each stream's reserve; otherwise its new streams and
commits are refused (`no_funds`, `runway` or `email_required`). `./client balance -user-key kv.key` shows the key's standing.
Each commit is a record billed like a file of its exact size (its keys,
values and a small header and index) until its stream is dropped, so 1,000
commits of 1 KiB each cost about what 1 MiB of files does.

Each live stream also adds a reserve of 1 GiB to what the runway must cover:
about $0.0112 of balance on the testnet. The reserve is not billed, and
dropping the stream releases it.

While the account takes nothing new (out of funds, a budget spent, short of
the runway, …), the instance keeps serving reads, and refuses commits and
stream creation with the account's reason. Granting, revoking and
`DropStream` still work, so a stopped owner can drop streams to cut its cost.
A revoked key is the same: reads go on, and every commit is refused
`key_revoked` until the instance restarts with a new key. When the account
closes, the layout hides its streams within seconds and drops them when its
data is erased. `sdk.RefusalOf` gives the layout's Refusal: its reason,
`ACCOUNT` for these, with the account reason, when it lifts and the
console.

**4. Configure and start it.** `kv.toml`:

```toml
[kv]
# The API is unauthenticated: whoever reaches it commits with kv.key.
# Keep it on loopback, beside your app.
listen = "127.0.0.1:7600"
data_dir = "kv-data"
# The testnet's layout service; without a port it is 443.
layout_address = "galileo-storage-v2-layout.0g.ai"
# The testnet layout's on-chain identity, which the TLS dial verifies: the
# client README's testnet table, Layout service identity.
layout_service_address = "0x829827341a449f9B23356fC5627747C756C20616"
storage_key_file = "kv.key"
```

Every other key has a default, and every key a `ZG_KV_<KEY>` environment
override:
[kv.example.toml](../0g-storage-kv/instance/kv.example.toml) holds them all, and
the instance's README says how to
[configure](../0g-storage-kv/instance/README.md#configuration) and
[size](../0g-storage-kv/instance/README.md#sizing) it and which
[metrics](../0g-storage-kv/instance/README.md#metrics) it serves.

```bash
./zg_kv -config kv.toml
```

Relative paths are from the directory it starts in. It logs `kv: serving`
with its key's address (`operator`), then replays the layout's commit log into
`data_dir`.

The instance dials the layout service and every storage node itself, at the
endpoints the layout names; no relayer is involved. Its host needs outbound
access to the layout (port 443 on the testnet) and to each storage node's
gRPC endpoint, since a commit writes its record to every copy.

In Docker: no image is published, so put the release's `zg_kv` in an image
of your own, on Ubuntu 22.04 or later. Run it as a user of its own, as
`zg_kv -config /etc/0g/kv.toml`, keep its data in a volume such as
`/var/lib/0g-storage-kv` (set `data_dir` to it), and check its health on the
metrics address, `127.0.0.1:9103`. The key must be readable by its owner
alone, or the instance refuses to start: mount `kv.key` at
`/etc/0g/kv.key`, owned by the instance's user with mode `0600`, and name
that path in `kv.toml` (`storage_key_file = "/etc/0g/kv.key"`: a relative
path is from the working directory, `/` unless the image sets one), or pass
the key itself in `ZG_KV_STORAGE_KEY`. Run your app
in the instance's network namespace (`network_mode: "service:kv"`), so the
API stays on loopback.

**5. Create a stream and write to it.** The instance's principal, as the
creator of the streams it creates, is each one's first stream admin, but
writes to one only once it is a writer:

```bash
id=$(./kvload create-stream -name notes)        # prints the stream's id
./kvload grant -stream "$id" -writer <principal id>   # the one client register printed
./kvload cap -stream "$id" -writer <principal id> -bytes-per-day 104857600   # optional
./kvload put -stream "$id" -key hello -value world
./kvload get -stream "$id" -key hello           # world
```

`kvload` dials the instance at `127.0.0.1:7600` unless `-instance` names
another. Granting another instance's principal, the one its own
`client register` printed, lets that instance write as well. `kvload cap`,
or the SDK's `SetWriterCap`, caps a writer at so many record bytes a UTC day
(100 MiB here; 0 admits nothing; `-clear`, or `ClearWriterCap`, lifts it): a
record past the cap is refused at its upload, the commit failing
`ResourceExhausted` with the account reason `writer_cap`, until the next UTC
midnight, so one writer cannot exhaust the owning account and lock out the
others.

Keep the id: it comes from the creating key's address and the name, so after
a key rotation `CreateStream` with the same name makes another stream.

Who may do what in a stream:

- The **owning account** pays for the stream. Its `owner` and `admin`
  principals hold the owner's powers: dropping the stream, revoking an admin,
  and offering the stream to another account, whose owner or admin accepts.
- **Stream admins** grant and revoke writers, cap them, grant admins, and
  renounce their own role. The creating principal is the first. A stream
  always keeps an admin.
- **Writers** commit. Owner powers do not make a principal a writer: grant
  it. Revoking a writer takes effect at once.
- A writer may be a principal of another account. Its commits are paid by the
  owning account and held to that account's standing, email, `kv` flag and
  stored-bytes limit; the writer's own account only needs its `kv` flag on.

Grants and offers are checked with the account service. Granting writer to
a principal whose `kv` flag is off is refused `PermissionDenied` with the
account reason `limit_kv`, and to a principal the service does not know
`NotFound`. Offering a stream to an account that does not exist is refused
`InvalidArgument`, and to a closing or closed account `FailedPrecondition`.
While the account service is out of reach, either is refused `Unavailable`
(`account_unavailable`): try again. The layout remembers an unknown
principal or account for a minute (`[account] unknown_key_secs`), so after
creating one, a grant or offer to it may be refused for up to a minute. A cap
goes on a writer only: `kvload cap` or `SetWriterCap` on a principal that is
not a writer of the stream is refused `FailedPrecondition`.

`kvload` creates and drops streams (`kvload drop -stream "$id"`, the
owner's call), grants and caps writers, and puts and gets. The other calls
are the SDK's alone: `GetStream`, `GrantAdmin`, `RevokeAdmin`,
`RenounceAdmin`, `RevokeWriter`, `OfferOwnership`, `WithdrawOffer`,
`AcceptOwnership`, deletes, scans, bulk loads and multi-key transactions.
Nothing lists an account's streams: keep their ids.

**6. Use it from Go.** Add the SDK to your module, with Go 1.25 or newer:

```bash
go get github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk@v0.3.0
```

```go
conn, err := grpc.NewClient("127.0.0.1:7600", grpc.WithTransportCredentials(insecure.NewCredentials()))
if err != nil {
	return err
}
kv := sdk.New(conn)
// The stream's id as create-stream printed it: after a key rotation,
// sdk.StreamID with kv.key's address names another stream.
id, err := hex.DecodeString("<the id create-stream printed>")
if err != nil {
	return err
}
if len(id) != 16 {
	return errors.New("a stream id is 16 bytes, 32 hex digits")
}
notes := [16]byte(id)
commit, err := kv.RunTxn(ctx, func(tx *sdk.Txn) error {
	v, err := tx.Get(ctx, notes, []byte("hello"))
	if err != nil {
		return err
	}
	return tx.Put(notes, []byte("hello"), append(v.Value, '!'))
})
```

The next section covers what a commit may answer. `DropStream` drops a
stream, and with it the rent its records cost.

## The SDK in a few lines

```go
conn, _ := grpc.NewClient("127.0.0.1:7600", grpc.WithTransportCredentials(insecure.NewCredentials()))
kv := sdk.New(conn)
info, _ := kv.CreateStream(ctx, "accounts")
stream := [16]byte(info.Stream)
_, _ = kv.GrantWriter(ctx, stream, info.CreatorPrincipal)
n, err := kv.RunTxn(ctx, func(tx *sdk.Txn) error {
	v, err := tx.Get(ctx, stream, []byte("alice"))
	if err != nil {
		return err
	}
	tx.Put(stream, []byte("bob"), v.Value)
	return nil
})
```

A Commit whose call ends after its record was uploaded returns an
`*sdk.UnknownOutcomeError`: the transaction may have committed. `Resolve`
asks again with the same record and gets the original answer; it is never
re-run. The error resolves itself, so one `RunTxn` returns can be settled
too:

```go
var unknown *sdk.UnknownOutcomeError
if errors.As(err, &unknown) {
	n, err = unknown.Resolve(ctx)
}
```

A `Txn` commits once: after `Commit` returned, whatever it returned, every
call on it but `Resolve` is `sdk.ErrTxnDone`, so a transaction is never
committed twice. A refused one names the layout's reason — a revoked
writer, an account out of funds — which `sdk.RefusalOf(err)` reads, whether the
layout refused the Commit (`*sdk.AbortError`, also when a resolve settles
it) or its upload or a stream call (a status the instance passed on). An
account refusal also says why, when it lifts and where its owner acts: the
Refusal's `account_reason`, `resets_at` and `console_url`.

## kvload

`kvload` drives instances through the SDK: the stream calls and a put and
get for smoke tests, and two checked workloads. Every call has a deadline
(`-timeout`); an unknown outcome is resolved with its record, never re-run.

```sh
id=$(kvload create-stream -instance 127.0.0.1:7600 -name bank)
kvload grant -instance 127.0.0.1:7600 -stream "$id" -writer <each instance's principal id>
kvload bank -instances 127.0.0.1:7600,127.0.0.1:7601 -stream "$id" \
	-accounts 1000 -initial 1000 -workers 32 -duration 10m -report 10s
kvload counter -instances 127.0.0.1:7600,127.0.0.1:7601 -stream "$id" -key hits -workers 16 -duration 5m
```

`bank` seeds `-accounts` accounts of `-initial` each in one transaction
(at most the instance's `max_commit_keys`), or reuses those the stream
holds, then its workers, spread across the instances, move a random amount
between two random accounts with `RunTxn`. Every `-report` interval it prints
a line — commits and rate, re-runs, aborts, unknown outcomes, refusals by
reason, errors, p50/p95/p99 — and checks that each instance's accounts, read
at one snapshot, sum to accounts × initial. `counter` increments one key.
At the end — the duration, or Ctrl-C — the transactions in flight finish,
every instance syncs to one commit, and the balances must be identical
everywhere and sum to the total (the counter: the value before the run plus
the commits counted). A JSON summary goes to stdout and the lines to stderr;
the exit status is 1 on any violation.

## Tests

The SDK is tested against the Rust instance alone: `kvtest`'s example
binary, the real engine and API over in-memory fakes of the layout and the
storage nodes, which its tests drive through control lines on its stdin.
`go test` does not build it; `ZG_KV_INSTANCE_BIN` names it (a relative
path is from this directory), and a test fails without it rather than
skip.

The binary's source is not public: it is the node's Cargo workspace, in
the private 0G Storage source repository, and no release ships the test
binary. So in the public SDK repository `go build ./...` and `go vet ./...`
work, but the tests of `sdk`, `internal/kvexample` and `cmd/kvload` cannot
run: they need `ZG_KV_INSTANCE_BIN`. Each release runs them, against the
binary built from the same source, before it is published. In the source
repository:

```sh
(cd ../0g-storage-node && cargo build -p kvtest --example instance)
ZG_KV_INSTANCE_BIN=../0g-storage-node/target/debug/examples/instance go test ./...
```

Building it needs the Rust toolchain, protoc and libclang; a cold build,
RocksDB's included, takes about 15 minutes.
