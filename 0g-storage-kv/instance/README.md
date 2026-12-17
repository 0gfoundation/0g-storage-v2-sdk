# zg_kv — the KV instance

`zg_kv` replays the layout's commit log into a local RocksDB store and serves
the transactional KV API (`kvinstance.v1`) to an app beside it: reads at a
snapshot, and Commits uploaded as records to the storage nodes and decided
by the layout. The Go SDK talks to it.

```
zg_kv -config /etc/0g/kv.toml
```

To run one against the testnet, from the release's binary, see
[the guide](../../0g-storage-kv/README.md#run-your-own-instance-on-the-testnet).

## Configuration

One `[kv]` table; `kv.example.toml` holds every key at its default. Every key
has a `ZG_KV_<KEY>` environment override, which wins; unknown keys are
refused and named. A duration is an integer in the unit its key names
(`retry_backoff_ms`, `commit_retry_window_secs`), and a boolean is `true` or
`false`. The keys an operator must set: `data_dir`,
`layout_address`, `layout_service_address` (the layout's on-chain identity,
unless `insecure_transport`), and the instance's key — `storage_key_file`,
readable by its owner alone, or `ZG_KV_STORAGE_KEY` — required in insecure
mode too.

## The instance's key

The instance signs with one storage key of the account that owns its streams
and pays for them: usually a key of a service principal of an org, so that
the app's backend holds the key and the org pays, registered with the
principal's management key, as the
[client's README](../../0g-storage-client/README.md#1-register-a-key) shows.
The layout refuses a key it cannot resolve to a storage key (`key_unknown`,
`key_not_storage`); once the key is revoked, every commit is refused
`key_revoked`, until the instance restarts with a new key.

The instance reads records off storage nodes with read tickets naming its
key: each log entry brings its record's tickets, and the instance asks the
layout for fresh ones (`GetReadTickets`) for a record whose tickets it no
longer holds. It holds at most `read_ticket_records` records' tickets in
memory, never on disk, and drops a record's a minute before they expire
(a quarter of their life when that is shorter; tickets last 15 minutes by
default). One key re-tickets at most the layout's
`kv_calls_per_sec` records a second (50), so after a restart, or with a
working set above about 45,000 records per 15 minutes, Gets read at that
pace. The instance's own syncs and commits draw on the same 50: a Commit
reply carrying tickets spends one call, and past the rate its entries come
unticketed and are ticketed through `GetReadTickets`. A revoked key, or `storage.kv` turned off, stops replay and every Get
whose record's tickets are not held: each answers the layout's refusal, and
the instance never halts. Each later call asks the layout again (a refusal
marked retry, such as `account_unavailable` or `KV_READ_RATE`, is asked
again every `retry_backoff_ms`), and the instance goes on with no restart
once `storage.kv` is back on or the account service answers again. Held tickets serve until they are dropped. A revoked key
needs a restart with a new key. `kv_sync_refused_total{reason}` counts the
refused syncs.

A key belongs to one instance: a starting instance releases the key's
uncommitted records.

The instance's principal creates its streams, and the creator is each one's
first stream admin: it grants writers, itself included, and sets writer
caps with no owner's step. The owner powers — dropping a stream, offering it, accepting
one, revoking a stream admin — stay with the owning account's `owner` and
`admin` principals, who also do everything a stream admin does.

## Reaching the API

An instance is open or guarded, by `tls`:

- **open** (`tls = "none"`, the default): plaintext on loopback, no
  authentication; whoever reaches the port commits as the operator. The app
  shares the instance's network namespace:

  ```yaml
  services:
    kv:
      image: 0g-storage-kv
      volumes: ["kv-data:/var/lib/0g-storage-kv", "./kv.toml:/etc/0g/kv.toml:ro"]
    app:
      image: my-app
      network_mode: "service:kv"   # the app dials 127.0.0.1:7600
  ```

  In Kubernetes, run both containers in one pod. An open instance whose
  `listen` is beyond loopback refuses to start.
- **guarded, `files`**: the instance serves TLS from `tls_cert_file` and
  `tls_key_file` (a key its owner alone can read), on any address. A SIGHUP
  re-reads both files; a certificate that fails a check is refused and the
  running one kept. One peer (an IP, an IPv6 /64 as one) holds at most
  `max_connections_per_peer` (64) of the `max_connections` (512), and a
  connection that sends no request within `first_request_timeout_secs` (10)
  of its handshake is closed, so idle sockets from one host cannot lock
  other callers out.
- **guarded, `proxy`**: plaintext on loopback behind a proxy on the same
  host that ends TLS. The proxy passes `:path` and the `x-0g-*` entries of a
  request unchanged, and `date`, `x-0g-instance`, `x-0g-domain` and
  `grpc-status-details-bin` of an answer; it never logs `x-0g-signature` or
  a body. With `client_ip_header` set, the proxy sets or appends that header
  with the client's address, so the per-peer ask limit
  (`caller_ask_rate_per_ip`) counts clients, not the proxy. The proxy bounds
  its own clients, as `files` mode does: each client's connections, the time
  a TLS handshake may take, and a connection that sends no request; the
  instance bounds only the proxy's total. A proxy on another host dials an
  instance in `files` mode; every connection then comes from the proxy's
  address, which counts as one peer, so set `max_connections_per_peer` to
  `max_connections` there.

A guarded instance needs a verified layout channel (`layout_service_address`
set, `insecure_transport = false`); it asks the layout about its own key
before it binds `listen`, and logs its principal, level and chain id.

Every call to a guarded instance is signed by the caller's own storage key
(kv-remote-access-design.md §4), and the caller's account sets the key's
level in the console: `read` and `write` need `storage.read` and
`storage.kv` on, `manage` an admin or owner principal, `own` an owner.
Guarding admits every live key of the account at its level, at every guarded
instance of the account; a key that must not use the instance has
`storage.kv` or `storage.read` turned off, or belongs to another account. A
change in the console reaches the instance within about 30 s while the
layout's account feed works (`caller_cache_secs`), about 335 s while it is
down, and about 630 s while the layout cannot reach the account service;
running Gets and unacknowledged Commits of the key end then too.

Asks about keys the instance does not know are limited per peer
(`caller_ask_rate_per_ip`) and in all (`caller_ask_rate`): a flood of fresh
keys can delay the first call of a key the instance has never seen, never a
call by a key it knows. Without `client_ip_header` in proxy mode, every
caller shares one peer's budget.

What a key's level leaves behind, after a revocation: a `write` key's
commits stay, billed to each stream's owner; a `manage` key's grants
persist; an `own` key's drops and transfers cannot be undone. The instance's
principal is the ceiling: a caller's level only narrows what that principal
may do, so an instance that serves apps alone runs on a service principal's
key, and an `own` call through it fails at the layout whatever the caller's
level. An app's key is a member's or a service principal's (`read` or
`write`); owners and admins keep their keys on their own machines; a stream
admin caps the instance's principal before it is guarded on a wide address;
and every `manage` or `own` call is logged (`kv: stream call`) with the key
and what it touched.

## Writer caps

A stream admin may cap a writer's `max_record_bytes_per_day` on a stream,
through the SDK's `SetWriterCap` (`ClearWriterCap` lifts it) or
`kvload cap -insecure -stream ID -writer PRINCIPAL_ID -bytes-per-day N` against
an open instance on loopback (a guarded one takes `-user-key`, `-operator` and
`-ca` instead, as the KV guide shows). A cap counts the
record bytes the writer had admitted to the stream in a UTC day, its
uncommitted records included; a record past it is refused at its upload with
the account reason `writer_cap` until the next UTC midnight, the Refusal's
`resets_at`. A writer without a cap has none, a cap of 0 admits nothing, and
revoking a writer drops its cap.

## Sizing

The store's memory is about its block cache plus two memtables:
`store_block_cache_bytes` + 2 × `store_write_buffer_bytes`, 64 MiB by
default. Values in flight wait in the spool (`spool_dir`, by default
`<data_dir>/spool`), which leaves `spool_reserve_bytes` (256 MiB) free for
the store; a value that would eat into it is refused. Admission bounds the
rest: `max_inflight_commits` and `max_inflight_reads`. A guarded instance
holds each call's first message until its signature's hash matches, at most
`max_inflight_first_message_bytes` (64 MiB) across all calls; a call whose
first message does not fit is refused `RESOURCE_EXHAUSTED` at once. Loading
refuses a budget below 4 MiB, the largest Commit header, so every first
message a method allows fits when nothing else is held.

## Metrics

Prometheus on `metrics_listen` (`127.0.0.1:9103`; `""` turns it off):
`kv_applied_commit`, `kv_replay_halted` (1 while replay is halted: see
[When replay halts](#when-replay-halts)), `kv_replay_stalled_commit` (the entry
a sync is retrying because no copy of its record reads; 0 while none is),
`kv_records_invalid_total` (0 on a healthy deployment),
`kv_commits_total{outcome}`, `kv_commit_unknown_total`,
`kv_precheck_conflicts_total`, `kv_commit_retries_total`,
`kv_sync_refused_total{reason}` (the KVSync calls the layout refused or
failed: the refusal's reason, such as `KV_READ_RATE`, the account's, such as
`limit_kv` or `key_revoked`, or the gRPC code, such as `Unavailable`),
`build_info{service="kv",version}` and the process metrics. The API's calls:
`kv_api_calls_total{principal,method,code}`,
`kv_api_refusals_total{principal,reason}`, `kv_api_inflight{principal,method}`,
`kv_caller_lookups_total{outcome}`, `kv_caller_known_keys`,
`kv_caller_cache_entries`, and in `files` mode `kv_reloads_total{outcome}` and
`kv_tls_cert_expiry_timestamp_seconds`.

## When replay halts

Replay halts for good when the layout's log no longer holds the entries the
store applied: the layout's database was restored from a backup taken before
the store's applied entry, or wiped and redeployed, or the instance reached
another deployment with the same key. An instance at or behind a restore's
backup point carries on; one ahead of it halts, and halts again at every
start, until its store is removed and replayed.

`kv_replay_halted` reads 1, and `Status` answers `halted` with one of these
as its `halt_reason` (N and A are the store's applied number,
`kv_applied_commit`, and L the layout's last commit):

- `the layout's entry N is not the one this store applied: its database was restored from a backup, or rewritten`
- `the layout's last commit is L, below the applied A`
- `a Commit reply shows no entry N: the layout's log ends below the applied number`

Each start logs it: `kv: replay halted; the first sync stops`, with
`error=replay halted: …`. Between starts the instance reads the layout's log
only when it syncs, for a fresh read, a read past the applied number or a
Commit, so one ahead of a restore halts at the first of these. Until then it
shows no halt, and its reads at the applied number answer with the commits
the log lost. So once the layout's operator gives the backup's last commit,
B, compare `kv_applied_commit` with it: an instance above B needs the steps
below now, halted yet or not.

While it is halted:

- a Commit answers `FAILED_PRECONDITION` with `replay halted: …`; one the
  layout decided on the other log answers an unknown outcome naming its
  record, to resolve once the store is replayed;
- a fresh read, or a read at a commit past the applied number, answers the
  same;
- a read at the applied number answers from the store, the commits the
  layout's log no longer holds included, though a value of one may no
  longer read.

A new store cures none of the other reasons. `the store's disk is full: …`
clears itself once space returns; `entry N is of kind K, which this binary
does not know` needs the `zg_kv` of the layout's release; any other is a
layout fault, the same on every instance, which a new store replays into
again.

If the instance reached another deployment by mistake, set `layout_address`
and `layout_service_address` back and restart it: its store is untouched.
Otherwise:

1. Stop the instance.
2. Remove its store, `<data_dir>/store`: `rm -rf /var/lib/0g-storage-kv/store`
   with the example's `data_dir`. Leave the rest of `data_dir`, the spool
   included: each start removes the spool's `txn-*` files.
3. Start it. A store at 0 takes the first log it reads: the instance
   replays the layout's log from entry 1, and `kv_replay_halted` reads 0.

A restored log ends at B and numbers its next commits from B + 1. Every
commit decided past B is gone, though an instance answered it `COMMITTED`,
and its number now names another commit, or none yet: a read at it answers
`OUT_OF_RANGE` until the log reaches it. The stream ids stay the same, so
nothing tells an app its writes are gone: tell the apps that write through
the instance that the commits above B are lost, so that they commit again
what they still need. The stream calls made since the backup are undone
too: a stream created since is gone, one dropped since is back, and the
grants, revocations, caps and transfers since are reverted, so a writer
revoked since may write again. Repeat them, revocations and drops first.

A stream dropped since may be back without its records: if the layout
reclaimed them before the restore, the storage nodes have erased them. A
replay stalls at the first of them, on a new store and on every instance
still behind it, with `kv_replay_stalled_commit` naming the entry, until the
stream's owner drops it again and the layout reclaims the records again,
when billing has metered past the new drop.

The replay applies every entry of the deployment's log, every account's, so
its time grows with the log. It reads each record's header and index from a
storage node, `replay_prefetch` (8) records at a time within
`replay_prefetch_bytes` (64 MiB), and applies each entry in one synced write
to the store: at most 8 entries in the time a storage read takes (about 160
a second at 50 ms a read), and no more a second than the disk takes synced
writes. Each `KVSync` page spends one of the key's `kv_calls_per_sec` (50)
at the layout and holds at most 1,000 entries and 128 read tickets, one for
most records: about 6,400 records a second at most, and the instance's Gets
and Commits spend the same 50 meanwhile. A page past the rate is asked
again after `retry_backoff_ms`, counted in
`kv_sync_refused_total{reason="KV_READ_RATE"}`.

`kv_applied_commit` climbs as entries apply; a stop loses nothing, and the
next start resumes at the next entry. The replay is done when the log says
`kv: the first sync reached the layout's last`, with `applied`. Until then a
read at the applied number answers from the entries replayed so far, and a
fresh read or a Commit waits for the replay, at most until its deadline. A
replay that stops climbing with `kv_replay_stalled_commit` set waits for a
record no copy serves, read again every `retry_backoff_ms`; after a
restore, most likely a record of a stream dropped since the backup. One
with `kv_sync_refused_total` rising waits on the layout, which refuses or
fails its pages for the reason the label names.

A layout database wiped and redeployed, as in a full testnet redeploy, loses
the whole log: every instance that applied an entry halts, and each needs
the steps above. The streams went with the database; one created again by
the same key under the same name gets its old id.
