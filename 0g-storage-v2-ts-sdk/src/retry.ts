import { StorageError, isReconfigPending } from "./errors.js";
import type { Placement } from "./layout.js";
import type { Tuning } from "./tuning.js";

// sleep waits ms, or rejects with signal's reason once it is aborted.
export function sleep(ms: number, signal?: AbortSignal): Promise<void> {
  return new Promise((resolve, reject) => {
    if (signal?.aborted) return reject(signal.reason);
    const timer = setTimeout(() => {
      signal?.removeEventListener("abort", onAbort);
      resolve();
    }, Math.max(0, ms));
    const onAbort = () => {
      clearTimeout(timer);
      reject(signal!.reason);
    };
    signal?.addEventListener("abort", onAbort, { once: true });
  });
}

// retryControlPlane calls a layout call until it succeeds, riding out what
// the layout's restart or reconfiguration makes it fail with:
//   - a RECONFIG_PENDING refusal is retried every epochWaitPollMs for up to
//     epochWaitTimeoutMs (rideThroughSealWave);
//   - another error transient says so is retried with backoff, from
//     controlPlaneBackoffMs doubling to controlPlaneMaxBackoffMs (at most a
//     quarter of the wait), for up to controlPlaneWaitMs;
//   - anything else fails at once.
// Once the budget is spent the last error is thrown as it came.
export async function retryControlPlane<T>(t: Tuning, transient: (err: unknown) => boolean, call: () => Promise<T>, signal?: AbortSignal): Promise<T> {
  let err: unknown;
  try {
    return await call();
  } catch (e) {
    err = e;
  }
  const deadline = Date.now() + t.controlPlaneWaitMs;
  const maxBackoff = Math.min(t.controlPlaneMaxBackoffMs, t.controlPlaneWaitMs / 4);
  let backoff = t.controlPlaneBackoffMs;
  for (;;) {
    signal?.throwIfAborted();
    if (isReconfigPending(err)) return rideThroughSealWave(t, call, err, signal);
    if (!transient(err)) throw err;
    const remaining = deadline - Date.now();
    if (remaining <= 0) throw err;
    await sleep(Math.min(backoff, remaining), signal);
    backoff = Math.min(2 * backoff, maxBackoff);
    try {
      return await call();
    } catch (e) {
      err = e;
    }
  }
}

// rideThroughSealWave retries a call the layout refused with RECONFIG_PENDING
// while a reconfiguration seals the nodes forward: every epochWaitPollMs, for
// up to epochWaitTimeoutMs, until it answers with anything else.
async function rideThroughSealWave<T>(t: Tuning, call: () => Promise<T>, pending: unknown, signal?: AbortSignal): Promise<T> {
  const deadline = Date.now() + t.epochWaitTimeoutMs;
  let err = pending;
  for (;;) {
    const remaining = deadline - Date.now();
    if (remaining <= 0) throw err;
    await sleep(Math.min(t.epochWaitPollMs, remaining), signal);
    try {
      return await call();
    } catch (e) {
      if (!isReconfigPending(e)) throw e;
      err = e;
    }
  }
}

// awaitEpochChange waits for the layout to publish an epoch past staleEpoch
// after a node refused a call with WRONG_EPOCH: it refreshes the layout every
// epochWaitPollMs for up to epochWaitTimeoutMs. The caller then resolves the
// position again and starts over at the new epoch.
export async function awaitEpochChange(placement: Placement, pos: bigint, staleEpoch: bigint, t: Tuning, signal?: AbortSignal): Promise<void> {
  const deadline = Date.now() + t.epochWaitTimeoutMs;
  let lastErr: unknown;
  for (;;) {
    signal?.throwIfAborted();
    try {
      await placement.refresh(signal);
      if ((await placement.resolve(pos, signal)).epoch !== staleEpoch) return;
      lastErr = undefined;
    } catch (e) {
      lastErr = e;
    }
    const remaining = deadline - Date.now();
    if (remaining <= 0) {
      throw new StorageError(`position ${pos}: epoch ${staleEpoch} unchanged after waiting ${t.epochWaitTimeoutMs} ms for the layout to advance`, { cause: lastErr });
    }
    await sleep(Math.min(t.epochWaitPollMs, remaining), signal);
  }
}
