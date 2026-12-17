import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { RefusalReason as LayoutReason, RefusalSchema as LayoutRefusalSchema } from "../../src/gen/layout/v1/layout_pb.js";
import { RefusalReason as NodeReason, RefusalSchema as NodeRefusalSchema } from "../../src/gen/storage/v1/storage_pb.js";
import { DEFAULT_TUNING, type Tuning } from "../../src/tuning.js";

// fast is the tuning the flow tests run with: every wait in milliseconds.
export const fast: Tuning = {
  ...DEFAULT_TUNING,
  rpcTimeoutMs: 200,
  retryWindowMs: 60,
  retryBackoffMs: 1,
  retryMaxBackoffMs: 4,
  completeRetryBackoffMs: 1,
  controlPlaneWaitMs: 80,
  controlPlaneBackoffMs: 1,
  controlPlaneMaxBackoffMs: 4,
  epochWaitTimeoutMs: 80,
  epochWaitPollMs: 2,
  unreachableCooldownMs: 1_000,
  // Below the fake relayer's NO_HOT_NODE Retry-After of 1 s: a download
  // with no hot node gives up after one ask.
  hotWaitMs: 300,
};

export const layoutRefused = (reason: LayoutReason, retry: boolean, code = Code.FailedPrecondition) =>
  new ConnectError(`refused: ${LayoutReason[reason]}`, code, undefined, [{ desc: LayoutRefusalSchema, value: create(LayoutRefusalSchema, { reason, retry }) }]);

// accountRefused is the layout's account refusal for accountReason, with the
// console and resets_at a verdict's stop carries.
export const accountRefused = (accountReason: string, code = Code.FailedPrecondition, resetsAt = 0n, consoleUrl = "https://console.example") =>
  new ConnectError(`refused: ${accountReason}`, code, undefined, [{
    desc: LayoutRefusalSchema, value: create(LayoutRefusalSchema, { reason: LayoutReason.ACCOUNT, accountReason, resetsAt, consoleUrl }),
  }]);

export const nodeRefused = (reason: NodeReason, retry = false, code = Code.FailedPrecondition, currentEpoch = 0n) =>
  new ConnectError(`refused: ${NodeReason[reason]}`, code, undefined, [{ desc: NodeRefusalSchema, value: create(NodeRefusalSchema, { reason, retry, currentEpoch }) }]);

export const unavailable = (msg = "connection refused") => new ConnectError(msg, Code.Unavailable);
