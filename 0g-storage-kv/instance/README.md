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
`key_revoked` while reads go on, until the instance restarts with a new key.
A key belongs to one instance: a starting instance releases the key's
uncommitted records.

The instance's principal creates its streams, and the creator is each one's
first stream admin: it grants writers, itself included, and sets writer
caps with no owner's step. The owner powers — dropping a stream, offering it, accepting
one, revoking a stream admin — stay with the owning account's `owner` and
`admin` principals, who also do everything a stream admin does.

## The API stays on loopback

The API is unauthenticated: whoever reaches it commits as the operator. It
listens on `127.0.0.1:7600`, and the app shares the instance's network
namespace rather than reaching it over a network:

```yaml
services:
  kv:
    image: 0g-storage-kv
    volumes: ["kv-data:/var/lib/0g-storage-kv", "./kv.toml:/etc/0g/kv.toml:ro"]
  app:
    image: my-app
    network_mode: "service:kv"   # the app dials 127.0.0.1:7600
```

In Kubernetes, run both containers in one pod. Widening the listener takes an
explicit `ZG_KV_LISTEN`, and the instance logs a WARN line saying so.

## Writer caps

A stream admin may cap a writer's `max_record_bytes_per_day` on a stream,
through the SDK's `SetWriterCap` (`ClearWriterCap` lifts it) or
`kvload cap -stream ID -writer PRINCIPAL_ID -bytes-per-day N`. A cap counts the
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
rest: `max_inflight_commits` and `max_inflight_reads`.

## Metrics

Prometheus on `metrics_listen` (`127.0.0.1:9103`; `""` turns it off):
`kv_applied_commit`, `kv_replay_halted`, `kv_replay_stalled_commit` (the entry
a sync is retrying because no copy of its record reads; 0 while none is),
`kv_records_invalid_total` (0 on a healthy deployment),
`kv_commits_total{outcome}`, `kv_commit_unknown_total`,
`kv_precheck_conflicts_total`, `kv_commit_retries_total`,
`build_info{service="kv",version}` and the process metrics.
