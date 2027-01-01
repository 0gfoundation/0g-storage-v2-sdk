import { describe, expect, it } from "vitest";
import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { findTrailerError } from "@connectrpc/connect/protocol-grpc";
import {
  InsufficientBalanceError, IntegrityError, NoSuchFileError, OwnerCannotPayError, RefusedError, RelayerError, StorageError, isCompleteTransient,
  isNodeFull, isOverwrite, isRelayerTransient, isTransient, isUnanswered, isWrongEpoch, layoutRefusal, nodeRefusal,
  permanentCapabilityRefusal, publicError,
} from "../src/errors.js";
import { RefusalReason as LayoutReason, RefusalSchema as LayoutRefusalSchema } from "../src/gen/layout/v1/layout_pb.js";
import { RefusalReason as NodeReason, RefusalSchema as NodeRefusalSchema } from "../src/gen/storage/v1/storage_pb.js";
import { vector } from "./support/vectors.js";

interface RefusalVector {
  name: string; code: number; message: string; reason: string; retry: boolean; status: string;
  account_reason?: string; resets_at?: number; console_url?: string; changed_at?: number;
}

// The account service's verdict reasons and the runway: an account refusal
// for one is an InsufficientBalanceError (storage-accounts-design.md §6, §10.2).
const verdictReasons = ["closed", "sponsor_ending", "sponsor_cap", "pay_conflict", "no_funds", "account_budget", "principal_budget", "key_budget", "runway"];
const { refusals } = vector<{ refusals: RefusalVector[] }>("testdata/conformance/refusals.json");

// A status as a gRPC trailer carries it: the bytes of google.rpc.Status in
// grpc-status-details-bin, read by connect's own trailer parser.
function fromTrailer(v: RefusalVector): ConnectError {
  const err = findTrailerError(new Headers({
    "grpc-status": String(v.code),
    "grpc-message": encodeURIComponent(v.message),
    "grpc-status-details-bin": Buffer.from(v.status, "hex").toString("base64"),
  }));
  if (!err) throw new Error(`${v.name}: no error in the trailer`);
  return err;
}

// RM-34: every refusal vector reads back as Go writes it.
describe("the layout's refusals, as refusals.json carries them", () => {
  it.each(refusals.map((v) => [v.name, v] as const))("%s", (_name, v) => {
    const err = fromTrailer(v);
    expect(err.code).toBe(v.code);
    const r = layoutRefusal(err);
    expect(r && `REFUSAL_REASON_${LayoutReason[r.reason]}`).toBe(v.reason);
    expect(r?.retry).toBe(v.retry);
    expect(r?.changedAt).toBe(BigInt(v.changed_at ?? 0));
    expect(isTransient(err)).toBe(v.retry);
    const pub = publicError(err, "submit") as RefusedError;
    expect(pub).toBeInstanceOf(verdictReasons.includes(v.account_reason ?? "") ? InsufficientBalanceError : RefusedError);
    expect(pub.constructor === InsufficientBalanceError).toBe(verdictReasons.includes(v.account_reason ?? ""));
    expect(pub.reason).toBe(v.reason.replace("REFUSAL_REASON_", ""));
    expect(pub.accountReason).toBe(v.account_reason || undefined);
    expect(pub.resetsAt).toEqual(v.resets_at ? new Date(v.resets_at * 1000) : undefined);
    expect(pub.consoleUrl).toBe(v.console_url || undefined);
  });
});

// LB-05: an upload for another owner without a grant is refused, not retried.
it("refusals.json carries NO_UPLOAD_GRANT, PermissionDenied, not retried", () => {
  const v = refusals.find((r) => r.reason === "REFUSAL_REASON_NO_UPLOAD_GRANT");
  expect(v && [v.code, v.retry]).toEqual([Code.PermissionDenied, false]);
  expect(LayoutReason.NO_UPLOAD_GRANT).toBe(30);
});

// LG-02: a read of another owner's log without its grant is refused, not
// retried: it passes once the owner grants.
it("refusals.json carries NOT_A_LOG_READER, PermissionDenied, not retried", () => {
  const v = refusals.find((r) => r.reason === "REFUSAL_REASON_NOT_A_LOG_READER");
  expect(v && [v.code, v.retry]).toEqual([Code.PermissionDenied, false]);
  expect(LayoutReason.NOT_A_LOG_READER).toBe(32);
});

// An unsigned read of a file whose readers pay is refused, not retried as it
// is: signed, it is charged to its signer (paid-by-design.md §2).
it("refusals.json carries READER_PAYS, Unauthenticated, not retried", () => {
  const v = refusals.find((r) => r.reason === "REFUSAL_REASON_READER_PAYS");
  expect(v && [v.code, v.retry]).toEqual([Code.Unauthenticated, false]);
  expect(LayoutReason.READER_PAYS).toBe(33);
});

const nodeErr = (reason: NodeReason, retry = false, code = Code.FailedPrecondition, currentEpoch = 0n) =>
  new ConnectError("refused", code, undefined, [{ desc: NodeRefusalSchema, value: create(NodeRefusalSchema, { reason, retry, currentEpoch }) }]);

describe("a node's refusals", () => {
  it("reads the reason, retry flag and current epoch", () => {
    expect(nodeRefusal(nodeErr(NodeReason.WRONG_EPOCH, false, Code.FailedPrecondition, 9n))).toEqual({ reason: NodeReason.WRONG_EPOCH, retry: false, currentEpoch: 9n });
    expect(isWrongEpoch(nodeErr(NodeReason.WRONG_EPOCH))).toBe(true);
  });
  it("takes a refusal's retry flag over its code", () => {
    expect(isTransient(nodeErr(NodeReason.NODE_BUSY, true, Code.ResourceExhausted))).toBe(true);
    expect(isTransient(nodeErr(NodeReason.OUT_OF_SPACE, false, Code.ResourceExhausted))).toBe(false);
  });
  it("names a full node", () => {
    expect(isNodeFull(nodeErr(NodeReason.CAPACITY_EXHAUSTED))).toBe(true);
    expect(isNodeFull(nodeErr(NodeReason.OUT_OF_SPACE))).toBe(true);
    expect(isNodeFull(nodeErr(NodeReason.NODE_BUSY))).toBe(false);
  });
  it("tells an overwrite by its refusal alone", () => {
    expect(isOverwrite(nodeErr(NodeReason.OVERWRITE, false, Code.AlreadyExists))).toBe(true);
    expect(isOverwrite(new ConnectError("exists", Code.AlreadyExists))).toBe(false);
    expect(isOverwrite(nodeErr(NodeReason.WRONG_EPOCH, false, Code.AlreadyExists))).toBe(false);
  });
  it("holds a capability refused for good, but not an expired one", () => {
    for (const r of [NodeReason.WRITE_CAPABILITY_MISSING, NodeReason.WRITE_CAPABILITY_INVALID, NodeReason.WRITE_CAPABILITY_USER_MISMATCH, NodeReason.WRITE_CAPABILITY_OUT_OF_RANGE]) {
      expect(permanentCapabilityRefusal(nodeErr(r))).toBe(r);
    }
    expect(permanentCapabilityRefusal(nodeErr(NodeReason.WRITE_CAPABILITY_EXPIRED))).toBeUndefined();
  });
});

describe("a status without a refusal", () => {
  it.each([
    [Code.Unavailable, true, true],
    [Code.DeadlineExceeded, true, true],
    [Code.Aborted, true, false],
    [Code.ResourceExhausted, true, false],
    [Code.Internal, false, false],
    [Code.InvalidArgument, false, false],
  ])("code %i: transient %s, unanswered %s", (code, transient, unanswered) => {
    const err = new ConnectError("x", code);
    expect(isTransient(err)).toBe(transient);
    expect(isUnanswered(err)).toBe(unanswered);
  });
  it("CompleteUpload's ResourceExhausted is permanent", () => {
    expect(isCompleteTransient(new ConnectError("too big", Code.ResourceExhausted))).toBe(false);
    expect(isCompleteTransient(new ConnectError("down", Code.Unavailable))).toBe(true);
  });
  it("an error no call returned is not transient", () => {
    expect(isTransient(new Error("boom"))).toBe(false);
  });
});

// A layout refusal with its account reason, resets_at and console.
const layoutRefusalErr = (code: Code, reason: LayoutReason, accountReason = "", resetsAt = 0n, consoleUrl = "") =>
  new ConnectError("refused", code, undefined, [{ desc: LayoutRefusalSchema, value: create(LayoutRefusalSchema, { reason, accountReason, resetsAt, consoleUrl }) }]);

describe("an account refusal", () => {
  it("maps an account refusal to InsufficientBalanceError with its reason and console", () => {
    const e = publicError(layoutRefusalErr(Code.FailedPrecondition, LayoutReason.ACCOUNT, "no_funds", 0n, "https://console.example"), "upload");
    expect(e).toBeInstanceOf(InsufficientBalanceError);
    expect((e as RefusedError).accountReason).toBe("no_funds");
    expect((e as RefusedError).consoleUrl).toBe("https://console.example");
    expect((e as RefusedError).resetsAt).toBeUndefined();
  });
  it("counts a runway refusal as an insufficient balance, with its console", () => {
    const e = publicError(layoutRefusalErr(Code.FailedPrecondition, LayoutReason.ACCOUNT, "runway", 0n, "https://console.example"), "upload");
    expect(e).toBeInstanceOf(InsufficientBalanceError);
    expect((e as RefusedError).consoleUrl).toBe("https://console.example");
  });
  it("names when a budget's stop resets", () => {
    const e = publicError(layoutRefusalErr(Code.FailedPrecondition, LayoutReason.ACCOUNT, "key_budget", 1767225600n, "https://console.example"), "upload") as RefusedError;
    expect(e).toBeInstanceOf(InsufficientBalanceError);
    expect(e.resetsAt).toEqual(new Date(1767225600 * 1000));
  });
  it("is a RefusedError for a key or an account the layout does not take", () => {
    for (const why of ["key_unknown", "key_revoked", "key_not_storage", "account_inactive", "account_unavailable", "lookup_rate"]) {
      const e = publicError(layoutRefusalErr(Code.PermissionDenied, LayoutReason.ACCOUNT, why, 0n, "https://console.example"), "upload") as RefusedError;
      expect(e.constructor, why).toBe(RefusedError);
      expect(e).toMatchObject({ reason: "ACCOUNT", accountReason: why, consoleUrl: "https://console.example" });
    }
  });
  it("reads erasing as a refusal to retry, never an insufficient balance", () => {
    const layout = new ConnectError("refused", Code.Unavailable, undefined, [{ desc: LayoutRefusalSchema, value: create(LayoutRefusalSchema, {
      reason: LayoutReason.ACCOUNT, retry: true, accountReason: "erasing", consoleUrl: "https://console.example",
    }) }]);
    const relayer = new RelayerError(503, { code: "Unavailable", reason: "ACCOUNT", message: "refused", accountReason: "erasing", consoleUrl: "https://console.example", retry: true });
    for (const err of [layout, relayer]) {
      const e = publicError(err, "upload") as RefusedError;
      expect(e).toBeInstanceOf(RefusedError);
      expect(e).not.toBeInstanceOf(InsufficientBalanceError);
      expect(e).toMatchObject({ retry: true, accountReason: "erasing", consoleUrl: "https://console.example" });
    }
    expect(isTransient(layout)).toBe(true);
    expect(isRelayerTransient(relayer)).toBe(true);
  });
  it("leaves the account fields unset on any other refusal", () => {
    // RM-48: a reason the layout keeps and never retries.
    const e = publicError(layoutRefusalErr(Code.ResourceExhausted, LayoutReason.PENDING_CAP), "upload") as RefusedError;
    expect(e.constructor).toBe(RefusedError);
    expect([e.accountReason, e.resetsAt, e.consoleUrl]).toEqual([undefined, undefined, undefined]);
  });
});

describe("publicError", () => {
  it("makes NotFound a NoSuchFileError", () => {
    expect(publicError(new ConnectError("no file", Code.NotFound), "find")).toBeInstanceOf(NoSuchFileError);
  });
  it("keeps the code of any other failed call", () => {
    const e = publicError(new ConnectError("down", Code.Unavailable), "find") as StorageError;
    expect(e).toBeInstanceOf(StorageError);
    expect(e.code).toBe(Code.Unavailable);
    expect(e.message).toBe("find: down");
  });
  it("passes the SDK's own errors and others through", () => {
    const own = new NoSuchFileError("x");
    const other = new TypeError("y");
    expect(publicError(own, "c")).toBe(own);
    expect(publicError(other, "c")).toBe(other);
  });
});

// An answer of the relayer's, as relayer-design.md §6.5 spells it.
const relayed = (status: number, code: string, reason: string, retry = false) => new RelayerError(status, { code, reason, message: "refused", retry });
const relayedAccount = (status: number, code: string, accountReason: string, resetsAt?: number) =>
  new RelayerError(status, { code, reason: "ACCOUNT", message: "refused", retry: false, accountReason, consoleUrl: "https://console.example", ...(resetsAt !== undefined && { resetsAt }) });

describe("the relayer's refusals", () => {
  it.each([
    ["an account out of funds", relayedAccount(402, "FailedPrecondition", "no_funds"), InsufficientBalanceError, Code.FailedPrecondition, "ACCOUNT"],
    ["a revoked key", relayedAccount(401, "PermissionDenied", "key_revoked"), RefusedError, Code.PermissionDenied, "ACCOUNT"],
    ["a spent re-token budget", relayed(409, "ResourceExhausted", "RETRY_BUDGET"), RefusedError, Code.ResourceExhausted, "RETRY_BUDGET"],
    ["a stale statement", relayed(401, "PermissionDenied", "AUTHORIZATION_EXPIRED"), RefusedError, Code.PermissionDenied, "AUTHORIZATION_EXPIRED"],
    ["a relayer the layout does not list", relayed(403, "PermissionDenied", "UNAUTHORIZED"), RefusedError, Code.PermissionDenied, "UNAUTHORIZED"],
    ["an unsigned read its reader pays for", relayed(401, "Unauthenticated", "READER_PAYS"), RefusedError, Code.Unauthenticated, "READER_PAYS"],
    ["an agreement to pay that does not hold", relayed(401, "PermissionDenied", "PAYER_SIGNATURE_INVALID"), RefusedError, Code.PermissionDenied, "PAYER_SIGNATURE_INVALID"],
    ["a full relayer", relayed(503, "Unavailable", "AT_CAPACITY", true), RefusedError, Code.Unavailable, "AT_CAPACITY"],
    ["no hot node to try", relayed(503, "Unavailable", "NO_HOT_NODE", true), RefusedError, Code.Unavailable, "NO_HOT_NODE"],
    ["a hot node refusing its ticket", relayed(401, "PermissionDenied", "TICKET_INVALID"), RefusedError, Code.PermissionDenied, "TICKET_INVALID"],
    ["a hot node's expired ticket", relayed(401, "PermissionDenied", "TICKET_EXPIRED"), RefusedError, Code.PermissionDenied, "TICKET_EXPIRED"],
    ["a chunk unlike its hash", relayed(409, "InvalidArgument", "CHUNK_MISMATCH"), IntegrityError, Code.InvalidArgument, undefined],
    ["no such file", relayed(404, "NotFound", ""), NoSuchFileError, Code.NotFound, undefined],
    ["a 404 not the relayer's, a plain-text one", relayed(404, "Unknown", ""), StorageError, Code.Unknown, undefined],
    ["a layout unavailable", relayed(503, "Unavailable", "", true), StorageError, Code.Unavailable, undefined],
    ["a relayer out of reach", RelayerError.unreachable(new Error("connect ECONNREFUSED")), StorageError, Code.Unavailable, undefined],
  ])("%s is the class the direct path throws", (_name, err, cls, code, reason) => {
    const pub = publicError(err, "upload") as StorageError;
    expect(pub.constructor).toBe(cls);
    expect(pub.code).toBe(code);
    expect(pub.cause).toBe(err);
    expect(pub.message).toBe(`upload: ${err.message}`);
    if (reason) expect(pub).toMatchObject({ reason, retry: err.answer.retry });
  });

  it("makes OWNER_CANNOT_PAY its own error, not the reader's InsufficientBalanceError, and exports it", async () => {
    const answer = { code: "FailedPrecondition", reason: "OWNER_CANNOT_PAY", message: "the file's owner, or the account paying for its downloads, cannot pay now", retry: false };
    const owner = publicError(new RelayerError(402, answer), "download") as RefusedError;
    expect(owner).toBeInstanceOf(OwnerCannotPayError);
    expect(owner).not.toBeInstanceOf(InsufficientBalanceError);
    expect(owner).toMatchObject({ code: Code.FailedPrecondition, reason: "OWNER_CANNOT_PAY", retry: false });
    expect(owner.message).toBe("download: the file's owner, or the account paying for its downloads, cannot pay now");
    expect(publicError(relayedAccount(402, "FailedPrecondition", "no_funds"), "download")).toBeInstanceOf(InsufficientBalanceError);
    expect((await import("../src/index.js")).OwnerCannotPayError).toBe(OwnerCannotPayError);
  });

  it("carries an account refusal's reason, resets_at and console from the relayer's body", () => {
    const e = publicError(relayedAccount(402, "FailedPrecondition", "account_budget", 1767225600), "upload") as RefusedError;
    expect(e).toBeInstanceOf(InsufficientBalanceError);
    expect(e).toMatchObject({ reason: "ACCOUNT", accountReason: "account_budget", consoleUrl: "https://console.example" });
    expect(e.resetsAt).toEqual(new Date(1767225600 * 1000));
    const other = publicError(relayed(409, "ResourceExhausted", "RETRY_BUDGET"), "upload") as RefusedError;
    expect([other.accountReason, other.resetsAt, other.consoleUrl]).toEqual([undefined, undefined, undefined]);
  });

  it("retries what may succeed later: retry, 429, 503, and no answer", () => {
    expect(isRelayerTransient(relayed(409, "Unavailable", "STRIPE_DOWN", true))).toBe(true);
    expect(isRelayerTransient(relayed(429, "ResourceExhausted", "RATE_LIMITED"))).toBe(true);
    expect(isRelayerTransient(relayed(503, "Unavailable", "PART_TIMEOUT"))).toBe(true);
    expect(isRelayerTransient(RelayerError.unreachable(new Error("reset")))).toBe(true);
    expect(isRelayerTransient(relayed(409, "FailedPrecondition", "CAPABILITY_STALE"))).toBe(false);
    expect(isRelayerTransient(relayed(500, "Internal", ""))).toBe(false);
    // A grant's daily cap, not retried, lifts at its resetsAt, past any wait.
    const capped = new RelayerError(429, { code: "ResourceExhausted", reason: "UPLOAD_GRANT_CAP", message: "past the cap", retry: false, resetsAt: 1_766_102_400 });
    expect(isRelayerTransient(capped)).toBe(false);
    expect(isRelayerTransient(new Error("boom"))).toBe(false);
  });
});
