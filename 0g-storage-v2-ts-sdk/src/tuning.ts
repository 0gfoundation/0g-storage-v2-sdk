// Tuning is every timing and count the data path runs by, as the Go client's
// transfer.Options sets them (client/transfer/units.go). Three are connect
// options (rpcTimeoutMs, minTransferRate, unreachableCooldownMs); the rest
// are internal, and tests shrink them.
export interface Tuning {
  // The deadline of one node RPC: rpcTimeoutMs plus its payload at
  // minTransferRate bytes per second.
  rpcTimeoutMs: number;
  minTransferRate: number;
  // How long a node a chunk gave up on, unanswered after its retries and
  // retry window, is in the write cooldown: a chunk whose position's chain
  // holds it re-tokens at once, once, unless the node answers a write first.
  // 0 turns it off.
  unreachableCooldownMs: number;
  // Extra tries of one replica on a transient failure, and the window a
  // chunk keeps retrying a replica in; backoff doubles from the first pause
  // to the cap.
  retriesPerReplica: number;
  retryWindowMs: number;
  retryBackoffMs: number;
  retryMaxBackoffMs: number;
  // Positions a chunk may try in all before the upload fails.
  reTokenAttempts: number;
  // CompleteUpload calls before NotAvailableError, and the first pause
  // between them, doubling.
  completeAttempts: number;
  completeRetryBackoffMs: number;
  // How long a layout call rides out a transient failure, with backoff.
  controlPlaneWaitMs: number;
  controlPlaneBackoffMs: number;
  controlPlaneMaxBackoffMs: number;
  // How long, and how often, the client polls the layout for a newer epoch
  // after a WRONG_EPOCH or a RECONFIG_PENDING.
  epochWaitTimeoutMs: number;
  epochWaitPollMs: number;
  // Chunks a direct upload writes at once (the Go client's
  // UploadConcurrency), each down its own chain.
  uploadConcurrency: number;
  // A node connection unused this long is closed.
  idleConnTimeoutMs: number;
  // How long a relayer request waits for its answer's headers, and between
  // its body's bytes: past the relayer's part deadline (600 s by default),
  // since a part answers only once written.
  relayerTimeoutMs: number;
  // How long a relayed download's stream may stay silent before it is
  // given up on and resumed where it stopped.
  relayerBodyIdleMs: number;
  // A relayed upload's parts: their bytes, whole chunks up to the relayer's
  // largest part, and how many are sent at once.
  relayerPartBytes: number;
  relayerPartsInFlight: number;
  // How long a relayed upload runs before it begins again, which keeps its
  // pending file alive at the layout and renews its permission
  // (relayer-design.md §5.6); and how many begins in a row may have their
  // permission refused before a part stores anything, before it fails.
  relayerRebeginMs: number;
  relayerBeginAttempts: number;
  // How long a hot node's GET waits for its answer's headers
  // (hot-storage-design.md §11.2): a node answers a range once it has its
  // first chunk, so one silent this long is left for the next in rank; and
  // how many hot nodes a hot download tries, each on its own ticket, before
  // it fails.
  hotHeaderTimeoutMs: number;
  hotProviders: number;
  // How long a hot download waits for a live hot node: a ticket ask that
  // avoids no provider answered NO_HOT_NODE is asked again (a restarted
  // layout has no live hot node until one reports), a node the relayer
  // names again while it gives no answer is waited out uncounted, and a
  // node's 429 is waited out on the same ticket, each until it ends
  // (private-reads-design.md §12.1).
  hotWaitMs: number;
}

export const DEFAULT_TUNING: Readonly<Tuning> = Object.freeze({
  rpcTimeoutMs: 5_000,
  minTransferRate: 64 * 1024,
  unreachableCooldownMs: 30_000,
  retriesPerReplica: 2,
  retryWindowMs: 30_000,
  retryBackoffMs: 100,
  retryMaxBackoffMs: 1_000,
  reTokenAttempts: 4,
  completeAttempts: 3,
  completeRetryBackoffMs: 1_000,
  controlPlaneWaitMs: 60_000,
  controlPlaneBackoffMs: 200,
  controlPlaneMaxBackoffMs: 2_000,
  epochWaitTimeoutMs: 10_000,
  epochWaitPollMs: 250,
  uploadConcurrency: 4,
  idleConnTimeoutMs: 5 * 60_000,
  relayerTimeoutMs: 15 * 60_000,
  relayerBodyIdleMs: 60_000,
  relayerPartBytes: 64 * 1024 * 1024,
  relayerPartsInFlight: 3,
  relayerRebeginMs: 12 * 3_600_000,
  relayerBeginAttempts: 3,
  hotHeaderTimeoutMs: 30_000,
  hotProviders: 3,
  hotWaitMs: 180_000,
});

// rpcDeadlineMs is the time a node RPC carrying n payload bytes is given.
export function rpcDeadlineMs(t: Tuning, n: number): number {
  return t.rpcTimeoutMs + Math.ceil((n * 1000) / t.minTransferRate);
}

// KV_TUNING is the KV client's timings and counts, as the Go KV SDK sets
// them (kv-remote-access-design.md §10.1): while a call runs and nothing
// was heard for pingIntervalMs, the instance is pinged, and the connection
// dropped unless it answers within pingTimeoutMs; an idle connection is not
// pinged. runTxnAttempts is how many times runTxn runs a transaction unless
// told otherwise.
export const KV_TUNING = Object.freeze({
  pingIntervalMs: 30_000,
  pingTimeoutMs: 10_000,
  runTxnAttempts: 8,
});
