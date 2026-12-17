import { Code, ConnectError } from "@connectrpc/connect";
import { RefusedError, StorageError, accountFields, layoutRefusal, nodeRefusal, publicError, type AccountRefusal } from "../errors.js";
import { RefusalReason } from "../gen/layout/v1/layout_pb.js";
import { domainText, sameDomain, type KvSigner } from "./sign.js";

// KvOutcome is why a transaction did not commit (kv.v1.Outcome).
export type KvOutcome = "CONFLICT" | "SNAPSHOT_TOO_OLD" | "NEW_SEQUENCER" | "REFUSED";

// KvRefusal is a REFUSED transaction's layout Refusal: its reason's enum
// name (e.g. "NOT_A_WRITER"), its retry flag and an account refusal's
// fields.
export interface KvRefusal extends AccountRefusal {
  reason: string;
  retry: boolean;
}

// KvAbortError is a transaction the layout or the instance's pre-check did
// not commit (transactional-kv-design.md §13): outcome says why; for a
// conflict, commit names the commit it conflicted with, stream its stream
// and key the key's 16-byte hash (zero for a scanned or dropped stream);
// for REFUSED, refusal is the layout's Refusal when it gave one. runTxn
// re-runs CONFLICT, SNAPSHOT_TOO_OLD and NEW_SEQUENCER.
export class KvAbortError extends StorageError {
  constructor(
    readonly outcome: KvOutcome,
    readonly commit: bigint,
    readonly stream: Uint8Array,
    readonly key: Uint8Array,
    readonly detail: string,
    readonly refusal: KvRefusal | undefined,
  ) {
    super(`kv: aborted ${outcome} (commit ${commit})${detail ? " " + detail : ""}`);
  }
}

// KvUnknownOutcomeError is a Commit whose call ended after its record was
// uploaded and before its decision reached the client: it may have
// committed. resolve asks again with the same record, which returns the
// decision; a commit also shows up through replay either way. It is never
// re-run. The transaction it holds is #private, so a logger that copies the
// error never reaches the client or its key.
export class KvUnknownOutcomeError extends StorageError {
  readonly #txn: { resolve(options?: { signal?: AbortSignal }): Promise<bigint> };

  constructor(readonly record: bigint, txn: { resolve(options?: { signal?: AbortSignal }): Promise<bigint> }, options?: { cause?: unknown }) {
    super(`kv: commit outcome unknown (record ${record})`, options);
    this.#txn = txn;
  }

  resolve(options?: { signal?: AbortSignal }): Promise<bigint> {
    return this.#txn.resolve(options);
  }
}

// KvTxnDoneError is a call on a transaction whose Commit returned: a
// transaction commits once, and only resolve remains, for an unknown
// outcome.
export class KvTxnDoneError extends StorageError {
  constructor() {
    super("kv: the transaction has its outcome");
  }
}

// KvLevelError is a guarded instance's refusal of a call the key's level
// does not allow (kv-remote-access-design.md §5.4): level is the key's
// ("none" for a key with storage.read or storage.kv off), needs the
// method's. The account's console sets a key's level.
export class KvLevelError extends StorageError {
  constructor(message: string, readonly level: string, readonly needs: string, options: { cause: unknown }) {
    super(message, { ...options, code: Code.PermissionDenied });
  }
}

// KvInstanceMismatchError is a call signed for another instance than the
// one that answered: the client was given instance, and answered is the
// operator address the instance names. It is a misconfiguration, never
// re-sent.
export class KvInstanceMismatchError extends RefusedError {
  constructor(message: string, readonly instance: string, readonly answered: string, options: { cause: unknown }) {
    super(message, { ...options, code: Code.Unauthenticated, reason: "AUTHORIZATION_MISMATCH" });
  }
}

// KvDomainMismatchError is a call refused UNAUTHENTICATED by an instance
// that verifies under another domain than the client signs under: domain
// is the client's, answered the instance's, each <chain id>:<StoragePayouts>.
export class KvDomainMismatchError extends StorageError {
  constructor(message: string, readonly domain: string, readonly answered: string, options: { cause: unknown }) {
    super(message, { ...options, code: Code.Unauthenticated });
  }
}

// KvBulkLoadError is a bulk load that stopped: committed is the last
// batch's commit before it (0 for none), cause what stopped it.
export class KvBulkLoadError extends StorageError {
  constructor(readonly committed: bigint, cause: unknown) {
    super(`kv: the bulk load stopped after commit ${committed}: ${cause instanceof Error ? cause.message : String(cause)}`, {
      cause,
      code: cause instanceof StorageError ? cause.code : undefined,
    });
  }
}

const LEVEL = /^key level (\S+) does not allow .+; it needs (\S+)$/;

// kvError is the error the KV client throws for err from a call named
// context: its own errors as they are; a guarded instance's refusals as
// their classes, signer telling an instance or a domain other than the
// client's; a layout refusal the instance passed on as a RefusedError; any
// other failed call as a StorageError with its code; anything else as it
// is.
export function kvError(err: unknown, context: string, signer: KvSigner | undefined): unknown {
  if (err instanceof StorageError || !(err instanceof ConnectError)) return err;
  const msg = `${context}: ${err.rawMessage}`;
  const refusal = layoutRefusal(err);
  if (signer && refusal?.reason === RefusalReason.AUTHORIZATION_MISMATCH) {
    const answered = err.metadata.get("x-0g-instance") ?? "";
    return new KvInstanceMismatchError(`${context}: signed for instance ${signer.instance}, but the instance is ${answered || "unnamed"}`, signer.instance, answered, { cause: err });
  }
  if (signer && !refusal && err.code === Code.Unauthenticated) {
    const answered = err.metadata.get("x-0g-domain");
    if (answered !== null && !sameDomain(answered, signer.domain)) {
      const mine = domainText(signer.domain);
      return new KvDomainMismatchError(`${context}: signed under domain ${mine}, but the instance verifies under ${answered}`, mine, answered, { cause: err });
    }
  }
  const level = !refusal && err.code === Code.PermissionDenied ? LEVEL.exec(err.rawMessage) : null;
  if (level) return new KvLevelError(msg, level[1]!, level[2]!, { cause: err });
  if (refusal || nodeRefusal(err)) return publicError(err, context);
  return new StorageError(msg, { cause: err, code: err.code });
}

// abortRefusal is a REFUSED reply's Refusal as KvAbortError holds it.
export function abortRefusal(r: { reason: number; retry: boolean; accountReason: string; resetsAt: bigint; consoleUrl: string } | undefined): KvRefusal | undefined {
  return r && { reason: RefusalReason[r.reason] ?? String(r.reason), retry: r.retry, ...accountFields(r.accountReason, r.resetsAt, r.consoleUrl) };
}
