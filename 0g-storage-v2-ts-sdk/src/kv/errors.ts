import { StorageError } from "../errors.js";

// KvKind is a record's outcome (K8), or a write's pre-check refusal
// ("refused": denied, or a missing stream, for a caller who may not see the
// stream).
export type KvKind = "pending" | "committed" | "conflict" | "denied" | "invalid" | "none" | "unfollowed" | "refused";

// KvReason is K5's code of a denied or invalid record.
export type KvReason = "format" | "stream_id" | "stream_exists" | "owner_target" | "not_owner" | "no_write" | "no_read" | "no_admin";

// The node's outcome kinds and reasons by number (kvinstance.v1's
// OutcomeKind 1–7 and Reason 1–8).
export const KINDS: readonly KvKind[] = ["unfollowed", "pending", "none", "committed", "conflict", "denied", "invalid"];
export const REASONS: readonly KvReason[] = ["format", "stream_id", "stream_exists", "owner_target", "not_owner", "no_write", "no_read", "no_admin"];

// KvRefused is a record the node will not apply, or a write its pre-check
// refused, nothing uploaded: kind says how, a denied or invalid one names
// its reason, and entryIndex the entry that decided it. position is the
// record's, 0n for a pre-check refusal.
export class KvRefused extends StorageError {
  readonly kind: KvKind;
  readonly reason?: KvReason;
  readonly entryIndex?: number;
  readonly position: bigint;

  constructor(r: { kind: KvKind; reason?: KvReason; entryIndex?: number }, position: bigint) {
    const why = r.reason === undefined ? "" : `: ${r.reason}${r.entryIndex === undefined ? "" : `, entry ${r.entryIndex}`}`;
    super(`kv: the node refused the record (${r.kind}${why})${position === 0n ? "" : ` at ${position}`}`);
    this.kind = r.kind;
    if (r.reason !== undefined) this.reason = r.reason;
    if (r.entryIndex !== undefined) this.entryIndex = r.entryIndex;
    this.position = position;
  }
}

// KvPendingError is a record sent at position whose outcome the node had
// not given when the wait ended, by the caller's abort or a node error, its
// cause, or by the node answering unfollowed (unfollowed true): it does not
// follow the owner, the owner has not made the node's account its log
// reader, or its filter leaves the stream out, so it knows no fate. Its fate is unknown and it may still commit: the client re-sends
// and deletes nothing.
export class KvPendingError extends StorageError {
  constructor(
    readonly position: bigint,
    cause: unknown,
    readonly unfollowed = false,
  ) {
    super(`kv: the record at ${position} is still pending${unfollowed ? ": the node does not follow the owner, or the owner has not made the node's account its log reader" : ""}`, { cause });
  }
}
