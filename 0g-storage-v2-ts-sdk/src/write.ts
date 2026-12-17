import { equal } from "./datahash.js";
import {
  IntegrityError, RefusedError, StorageError, codeOf, isOverwrite, isTransient, isUnanswered, isWrongEpoch, permanentCapabilityRefusal,
} from "./errors.js";
import type { Env } from "./env.js";
import { EntryState, RefusalReason as NodeReason } from "./gen/storage/v1/storage_pb.js";
import type { NodeRef } from "./layout.js";
import { awaitEpochChange, sleep } from "./retry.js";
import { rpcDeadlineMs } from "./tuning.js";

// Grants are the write capabilities an upload was issued, newest last. A
// write carries the newest that covers its position; an insecure layout
// grants none.
export class Grants {
  private readonly grants: { start: bigint; count: bigint; token: Uint8Array }[] = [];

  add(start: bigint, count: bigint, token: Uint8Array): void {
    if (token.length > 0) this.grants.push({ start, count, token });
  }

  for(pos: bigint): Uint8Array {
    for (let i = this.grants.length - 1; i >= 0; i--) {
      const g = this.grants[i]!;
      if (pos >= g.start && pos - g.start < g.count) return g.token;
    }
    return new Uint8Array();
  }
}

// NotCommitted is a chunk a replica did not take at pos: it could not be
// reached within the retry budget, it refused without retry (a full node, an
// expired capability), or the position turned out fenced. The upload leaves
// the position to the layout and re-tokens.
export class NotCommitted extends StorageError {
  constructor(readonly position: bigint, readonly replica: string, cause: unknown) {
    super(`chunk at position ${position} not committed: replica ${replica} did not ack${cause instanceof Error ? `: ${cause.message}` : ""}`, { cause, code: codeOf(cause) });
  }
}

// WrongEpoch is a node sealed to a newer epoch than the chain resolved at.
const wrongEpoch = Symbol("wrong epoch");

// chainWrite writes payload at pos to its replicas in chain order, head to
// tail, one after another; it is committed once the tail acknowledges. A
// WRONG_EPOCH from any replica waits for the layout's next epoch and starts
// again from the head; each epoch change earns a restart. until is when the
// chunk's retry window closes.
export async function chainWrite(env: Env, grants: Grants, pos: bigint, payload: Uint8Array, until: number, signal?: AbortSignal): Promise<void> {
  for (;;) {
    const { epoch, replicas } = await env.placement.resolve(pos, signal);
    try {
      for (const node of replicas) await writeReplica(env, grants, epoch, node, pos, payload, until, signal);
      return;
    } catch (e) {
      if (e !== wrongEpoch) throw e;
    }
    await awaitEpochChange(env.placement, pos, epoch, env.tuning, signal);
  }
}

// writeReplica writes payload to one replica. A transient failure is retried
// after a backoff (retryBackoffMs doubling to retryMaxBackoffMs) for
// retriesPerReplica retries and until the chunk's window closes. Each write
// the replica answers, whatever the answer, takes it out of the write
// cooldown. It resolves once the replica holds the bytes, and throws:
//   - wrongEpoch, for chainWrite;
//   - NotCommitted, for the upload to re-token: no ack within the budget
//     (unanswered, the replica then joins the write cooldown), a refusal
//     without retry (a full node; an expired capability), or a position
//     found fenced;
//   - anything else to fail the upload: other bytes at the position, a
//     capability refused for good, the signal's reason.
async function writeReplica(env: Env, grants: Grants, epoch: bigint, node: NodeRef, pos: bigint, payload: Uint8Array, until: number, signal?: AbortSignal): Promise<void> {
  const t = env.tuning;
  let lastErr: unknown;
  let backoff = t.retryBackoffMs;
  for (let attempt = 0; attempt <= t.retriesPerReplica || Date.now() < until; attempt++) {
    signal?.throwIfAborted();
    if (attempt > 0) {
      await sleep(Math.min(backoff, t.retryMaxBackoffMs), signal);
      backoff = Math.min(2 * backoff, t.retryMaxBackoffMs);
    }
    try {
      await env.transport.write(node, { epoch, position: pos, payload, capability: grants.for(pos) }, Date.now() + rpcDeadlineMs(t, payload.length), signal);
      if (!signal?.aborted) env.writeCooldown.note(node, undefined);
      return;
    } catch (err) {
      signal?.throwIfAborted();
      env.writeCooldown.note(node, err);
      if (isWrongEpoch(err)) throw wrongEpoch;
      if (isOverwrite(err)) {
        // The position holds an entry: what kind decides everything.
        let held;
        try {
          held = await env.transport.read(node, { epoch, position: pos, ticket: grants.for(pos) }, Date.now() + rpcDeadlineMs(t, payload.length), signal);
        } catch (re) {
          signal?.throwIfAborted();
          lastErr = re;
          continue; // could not tell; retry as a transient failure
        }
        if (held.state === EntryState.DATA && equal(held.payload, payload)) return; // ours, from an earlier attempt
        if (held.state !== EntryState.DATA) throw new NotCommitted(pos, node.endpoint, err); // fenced: spent, not broken
        // Other bytes: the layout issued this position to this upload alone,
        // so it was issued twice. A re-token would hide that.
        throw new IntegrityError(`chunk at position ${pos} on ${node.endpoint}: the position holds other bytes (corruption, not retryable)`, { cause: err });
      }
      const refused = permanentCapabilityRefusal(err);
      if (refused !== undefined) {
        throw new RefusedError(`chunk at position ${pos} on ${node.endpoint}: write capability refused (${NodeReason[refused]})`, { cause: err, code: codeOf(err)!, reason: NodeReason[refused], retry: false });
      }
      if (!isTransient(err)) throw new NotCommitted(pos, node.endpoint, err);
      lastErr = err;
    }
  }
  // Given up on, after its retries and the chunk's window: unanswered, the
  // replica joins the write cooldown, and the chunks after this one whose
  // chains hold it re-token at once instead of waiting it out each.
  if (isUnanswered(lastErr)) env.writeCooldown.gaveUp(node);
  throw new NotCommitted(pos, node.endpoint, lastErr);
}
