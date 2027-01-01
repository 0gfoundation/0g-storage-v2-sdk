import { Code, ConnectError } from "@connectrpc/connect";
import { RefusalReason as LayoutReason, RefusalSchema as LayoutRefusalSchema } from "./gen/layout/v1/layout_pb.js";
import { RefusalReason as NodeReason, RefusalSchema as NodeRefusalSchema } from "./gen/storage/v1/storage_pb.js";

export { Code };

// StorageError is every error the SDK throws of its own. code is the gRPC
// code of the call it came from, when one did.
export class StorageError extends Error {
  readonly code: Code | undefined;
  constructor(message: string, options?: { cause?: unknown; code?: Code | undefined }) {
    super(message, options?.cause === undefined ? undefined : { cause: options.cause });
    this.name = new.target.name;
    this.code = options?.code;
  }
}

// UsageError is a call the SDK refuses before anything is sent: a bad
// argument or a missing option.
export class UsageError extends StorageError {}

// AccountRefusal is what an account refusal (reason ACCOUNT) carries beside
// its reason, from a gRPC refusal or a relayer's body alike
// (storage-accounts-design.md §6, §10.2): accountReason why, resetsAt when a
// budget's or a cap's stop lifts by itself, and consoleUrl the console where
// the account's owner acts. Each is undefined on any other refusal, and
// resetsAt on a stop only someone acting lifts.
export interface AccountRefusal {
  accountReason?: string | undefined;
  resetsAt?: Date | undefined;
  consoleUrl?: string | undefined;
}

// RefusedError is a refusal from the layout or a storage node: the gRPC code,
// the refusal's reason (its enum name, e.g. "PENDING_CAP") and retry flag
// when the status carried one, and an account refusal's account reason,
// resets_at and console.
export class RefusedError extends StorageError {
  readonly reason: string | undefined;
  readonly retry: boolean;
  readonly accountReason: string | undefined;
  readonly resetsAt: Date | undefined;
  readonly consoleUrl: string | undefined;
  constructor(message: string, options: { cause?: unknown; code: Code; reason?: string; retry?: boolean } & AccountRefusal) {
    super(message, options);
    this.reason = options.reason;
    this.retry = options.retry ?? false;
    this.accountReason = options.accountReason;
    this.resetsAt = options.resetsAt;
    this.consoleUrl = options.consoleUrl;
  }
}

// InsufficientBalanceError is an account refusal for one of the verdict's
// reasons or the runway (verdictReasons): the account's owner pays, or waits
// for resetsAt, at consoleUrl. Through a relayer it is every 402, an
// upload's, a hot download's or a delete's (hot-storage-design.md §12).
export class InsufficientBalanceError extends RefusedError {}

// OwnerCannotPayError is a download that the file's owner, or the account
// its publish names to pay, cannot pay for now (private-reads-design.md
// §7.4, §12.1): the reader's own standing is not the cause, and only that
// account can lift it.
export class OwnerCannotPayError extends RefusedError {}

// verdictReasons are why the account service's verdict stops new priced
// usage and deletes, and runway, the payer's balance short of the storage
// it pays for (storage-accounts-design.md §10): the account reasons an
// InsufficientBalanceError carries. An account refusal for another (a key or
// an account the layout does not take, a limit, the account service out of
// reach) is a RefusedError.
const verdictReasons: ReadonlySet<string> = new Set([
  "closed", "sponsor_ending", "sponsor_cap", "pay_conflict", "no_funds", "account_budget", "principal_budget", "key_budget",
  "runway",
]);

// accountFields is an account refusal's fields as RefusedError holds them:
// empty strings and a zero resetsAt, the protocol's unset, are undefined.
export function accountFields(accountReason: string | undefined, resetsAt: bigint | number | undefined, consoleUrl: string | undefined): AccountRefusal {
  return {
    accountReason: accountReason || undefined,
    resetsAt: resetsAt ? new Date(Number(resetsAt) * 1000) : undefined,
    consoleUrl: consoleUrl || undefined,
  };
}

// NoSuchFileError is a file the layout does not know: no AVAILABLE copy of a
// data hash, no file with an id, or no file of the caller's to delete.
export class NoSuchFileError extends StorageError {}

// ProbeFailure is one position CompleteUpload could not verify: the endpoint
// probed and what it saw there (see layout.proto's ProbeFailure).
export interface ProbeFailure {
  position: bigint;
  endpoint: string;
  state: string;
  unreachable: boolean;
  epochBehind: boolean;
  hashMismatch: boolean;
}

// NotAvailableError is an upload whose chunks were written but which
// CompleteUpload still found PENDING after attempts tries. Its file id and
// reservation survive: running the same upload again resumes it, unless a
// failure is a hashMismatch, a replica holding other bytes, which is final:
// delete the file and upload it again. Through a relayer the probe's
// failures are not seen: cause is the relayer's last answer, and a hash
// mismatch is one failure whose position (-1n) and endpoint ("") are
// unknown.
export class NotAvailableError extends StorageError {
  readonly fileId: bigint;
  readonly attempts: number;
  readonly failures: ProbeFailure[];
  constructor(fileId: bigint, attempts: number, failures: ProbeFailure[], cause?: Error) {
    super(`file ${fileId} not available after ${attempts} CompleteUpload attempts: ${cause ? cause.message : `${failures.length} failing position(s)`}`, { cause });
    this.fileId = fileId;
    this.attempts = attempts;
    this.failures = failures;
  }
}

// MissingChunkError is a committed position whose chain tail, the commit
// point, holds no data (EMPTY or HOLE): loss, not unavailability.
export class MissingChunkError extends StorageError {
  readonly position: bigint;
  readonly tail: string;
  readonly state: string;
  constructor(position: bigint, tail: string, state: string) {
    super(`chunk at position ${position} missing: commit point (tail ${tail}) holds no data (${state})`);
    this.position = position;
    this.tail = tail;
    this.state = state;
  }
}

// ChunkUnavailableError is a chunk no replica of any copy served with bytes
// matching its hash. tried names each replica asked and its answer; causes
// holds each copy's error, a MissingChunkError among them when a tail held
// no data.
export class ChunkUnavailableError extends StorageError {
  readonly index: number;
  readonly tried: string[];
  readonly causes: unknown[];
  constructor(index: number, tried: string[], causes: unknown[]) {
    super(`chunk ${index}: no replica served it (tried ${tried.join("; ")})`);
    this.index = index;
    this.tried = tried;
    this.causes = causes;
  }
}

// IntegrityError is data that does not match its hash where no other copy
// can stand in: the layout's chunk hashes against the data hash, or a source
// file that changed while it was uploaded.
export class IntegrityError extends StorageError {}

// NotAnObjectError is a file read as an object's piece list that is not one:
// the reason is Go's object.Decode's, word for word.
export class NotAnObjectError extends StorageError {
  constructor(reason: string) {
    super(`not an object: ${reason}`);
  }
}

// ChunkRange is the chunks [from, to) of a file, by index.
export type ChunkRange = [from: number, to: number];

// RelayerAnswer is the body of a relayer's refusal (relayer-design.md §6.5):
// code a gRPC code's name, reason a RefusalReason name or one of the
// relayer's own ("" for none), retry whether the same request may succeed
// later unchanged; an account refusal (reason ACCOUNT) names its account
// reason, resetsAt (Unix seconds) and the console. A part that ended early
// says which of its chunks committed and where chunks moved; an INCOMPLETE
// completion which chunks are missing; an out-of-order visibility change's
// AUTHORIZATION_MISMATCH the file's changedAt, unix seconds, which a
// re-signed statement must pass (private-reads-design.md §5.3).
export interface RelayerAnswer {
  code: string;
  reason: string;
  message: string;
  retry: boolean;
  accountReason?: string;
  resetsAt?: number;
  consoleUrl?: string;
  stored?: ChunkRange[];
  moved?: Map<number, bigint>;
  missing?: ChunkRange[];
  changedAt?: number;
}

// RelayerError is a relayer request that did not succeed: its HTTP status
// and answer, or status 0 for one no answer came back to. retryAfterMs is
// the answer's Retry-After, and date its Date, which corrects the signing
// clock. publicError throws it as the class the direct path throws for the
// same reason.
export class RelayerError extends Error {
  constructor(
    readonly status: number,
    readonly answer: RelayerAnswer,
    readonly retryAfterMs = 0,
    readonly date: number | undefined = undefined,
    options?: { cause?: unknown },
  ) {
    super(answer.message, options);
    this.name = "RelayerError";
  }

  // unreachable is a request to who that got no answer: a connection
  // refused or cut, or an answer that could not be read.
  static unreachable(cause: unknown, who = "the relayer"): RelayerError {
    const why = cause instanceof Error ? cause.message : String(cause);
    return new RelayerError(0, { code: "Unavailable", reason: "", message: `${who} did not answer: ${why}`, retry: true }, 0, undefined, { cause });
  }
}

// isRelayerNotFound is whether err is the relayer's own answer that what
// was asked is not there: a 404 whose body is its NotFound refusal. A 404
// without it, a plain-text one from whatever answers a wrong URL say, is
// not.
export function isRelayerNotFound(err: unknown): boolean {
  return err instanceof RelayerError && err.status === 404 && err.answer.code === "NotFound";
}

// isRelayerTransient is whether a relayer request may succeed if made again:
// its answer says retry, or it was a 503, or a 429 but a grant's daily
// cap's (UPLOAD_GRANT_CAP, not retried, which lifts at its resetsAt, past
// any wait), or no answer came back.
export function isRelayerTransient(err: unknown): boolean {
  if (!(err instanceof RelayerError)) return false;
  const grantCap = err.status === 429 && !err.answer.retry && (err.answer.resetsAt ?? 0) > 0;
  return err.answer.retry || err.status === 0 || (err.status === 429 && !grantCap) || err.status === 503;
}

// The refusal details a status may carry. A layout refusal's changedAt is set
// on an out-of-order visibility change's AUTHORIZATION_MISMATCH alone: the
// time a re-signed statement must pass (private-reads-design.md §5.3).
export interface LayoutRefusal { reason: LayoutReason; retry: boolean; accountReason: string; resetsAt: bigint; consoleUrl: string; changedAt: bigint }
export interface NodeRefusal { reason: NodeReason; retry: boolean; currentEpoch: bigint }

function connectError(err: unknown): ConnectError | undefined {
  return err instanceof ConnectError ? err : undefined;
}

// codeOf is err's gRPC code, undefined for an error no call returned.
export function codeOf(err: unknown): Code | undefined {
  return connectError(err)?.code;
}

// layoutRefusal is the layout.v1.Refusal err's status carries, if any.
export function layoutRefusal(err: unknown): LayoutRefusal | undefined {
  const d = connectError(err)?.findDetails(LayoutRefusalSchema)[0];
  return d && { reason: d.reason, retry: d.retry, accountReason: d.accountReason, resetsAt: d.resetsAt, consoleUrl: d.consoleUrl, changedAt: d.changedAt };
}

// nodeRefusal is the storage.v1.Refusal err's status carries, if any.
export function nodeRefusal(err: unknown): NodeRefusal | undefined {
  const d = connectError(err)?.findDetails(NodeRefusalSchema)[0];
  return d && { reason: d.reason, retry: d.retry, currentEpoch: d.currentEpoch };
}

const nodeRefusedFor = (err: unknown, ...reasons: NodeReason[]): boolean => {
  const r = nodeRefusal(err);
  return r !== undefined && reasons.includes(r.reason);
};

// isTransient is whether a retry may succeed: a refusal by its retry flag,
// whatever its code; a status without one when its code is Unavailable,
// DeadlineExceeded, Aborted or ResourceExhausted.
export function isTransient(err: unknown): boolean {
  const r = nodeRefusal(err) ?? layoutRefusal(err);
  if (r) return r.retry;
  const c = codeOf(err);
  return c === Code.Unavailable || c === Code.DeadlineExceeded || c === Code.Aborted || c === Code.ResourceExhausted;
}

// isCompleteTransient is isTransient for CompleteUpload, whose
// ResourceExhausted (a file over the size its probe can answer) is permanent.
export const isCompleteTransient = (err: unknown): boolean => codeOf(err) !== Code.ResourceExhausted && isTransient(err);

// isUnanswered is a call no node answered: Unavailable or DeadlineExceeded.
export function isUnanswered(err: unknown): boolean {
  const c = codeOf(err);
  return c === Code.Unavailable || c === Code.DeadlineExceeded;
}

export const isWrongEpoch = (err: unknown): boolean => nodeRefusedFor(err, NodeReason.WRONG_EPOCH);
export const isNodeBusy = (err: unknown): boolean => nodeRefusedFor(err, NodeReason.NODE_BUSY);
export const isNodeFull = (err: unknown): boolean => nodeRefusedFor(err, NodeReason.CAPACITY_EXHAUSTED, NodeReason.OUT_OF_SPACE);

// isOverwrite is a write refused because its position holds an entry: the
// node's OVERWRITE refusal.
export const isOverwrite = (err: unknown): boolean => nodeRefusedFor(err, NodeReason.OVERWRITE);

// permanentCapabilityRefusal is the reason a node refused the upload's write
// capability for good (missing, invalid, another user's or another range's),
// undefined otherwise. An expired capability is not one: a re-token cures it.
export function permanentCapabilityRefusal(err: unknown): NodeReason | undefined {
  const r = nodeRefusal(err)?.reason;
  switch (r) {
    case NodeReason.WRITE_CAPABILITY_MISSING:
    case NodeReason.WRITE_CAPABILITY_INVALID:
    case NodeReason.WRITE_CAPABILITY_USER_MISMATCH:
    case NodeReason.WRITE_CAPABILITY_OUT_OF_RANGE:
      return r;
  }
  return undefined;
}

export const isReconfigPending = (err: unknown): boolean => layoutRefusal(err)?.reason === LayoutReason.RECONFIG_PENDING;

// publicError is the error the SDK throws for err: its own errors as they
// are, a refusal as a RefusedError (InsufficientBalanceError for an account
// refusal for one of the verdict's reasons), any other failed call as a
// StorageError with its code, and anything else as it is.
export function publicError(err: unknown, context: string): unknown {
  if (err instanceof StorageError) return err;
  if (err instanceof RelayerError) return relayerPublicError(err, context);
  const ce = connectError(err);
  if (!ce) return err;
  const msg = `${context}: ${ce.rawMessage}`;
  const lr = layoutRefusal(ce);
  if (lr) {
    const opts = { cause: ce, code: ce.code, reason: LayoutReason[lr.reason], retry: lr.retry, ...accountFields(lr.accountReason, lr.resetsAt, lr.consoleUrl) };
    const short = lr.reason === LayoutReason.ACCOUNT && verdictReasons.has(lr.accountReason);
    return short ? new InsufficientBalanceError(msg, opts) : new RefusedError(msg, opts);
  }
  const nr = nodeRefusal(ce);
  if (nr) return new RefusedError(msg, { cause: ce, code: ce.code, reason: NodeReason[nr.reason], retry: nr.retry });
  if (ce.code === Code.NotFound) return new NoSuchFileError(msg, { cause: ce, code: ce.code });
  return new StorageError(msg, { cause: ce, code: ce.code });
}

// relayerPublicError is the error the SDK throws for a relayer's refusal,
// or a hot node's: the class the direct path throws for the same reason,
// carrying the code and any account refusal's fields the relayer named. A
// 402, or an account refusal for one of the verdict's reasons, is an
// InsufficientBalanceError, but OWNER_CANNOT_PAY is an
// OwnerCannotPayError; a chunk unlike its leaf an IntegrityError,
// final; any other reason a RefusedError (NO_HOT_NODE, TICKET_INVALID,
// TICKET_EXPIRED and AT_CAPACITY among them); no such file a
// NoSuchFileError; anything else a StorageError. A replica holding other
// bytes at completion is the upload's NotAvailableError, which
// uploadRelayed throws.
function relayerPublicError(e: RelayerError, context: string): StorageError {
  const msg = `${context}: ${e.message}`;
  const named = Code[e.answer.code as keyof typeof Code] as Code | undefined;
  const { reason, retry, accountReason } = e.answer;
  const opts = { cause: e, code: typeof named === "number" ? named : Code.Unknown };
  const account = accountFields(accountReason, e.answer.resetsAt, e.answer.consoleUrl);
  if (reason === "OWNER_CANNOT_PAY") return new OwnerCannotPayError(msg, { ...opts, reason, retry });
  if (e.status === 402 || (reason === "ACCOUNT" && verdictReasons.has(accountReason ?? ""))) {
    return new InsufficientBalanceError(msg, { ...opts, reason, retry, ...account });
  }
  switch (reason) {
    case "CHUNK_MISMATCH":
      return new IntegrityError(msg, opts);
    case "":
      return isRelayerNotFound(e) ? new NoSuchFileError(msg, opts) : new StorageError(msg, opts);
  }
  return new RefusedError(msg, { ...opts, reason, retry, ...account });
}
