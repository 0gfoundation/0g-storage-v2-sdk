import { describe, expect, it } from "vitest";
import * as index from "../src/index.js";
import type {
  Bytes, KvConnectOptions, KvDeletable, KvDomain, KvEntry, KvIterator, KvOutcome, KvResult, KvSigner, KvStatus, KvStorage, KvStream,
  KvStreamInfo, KvTxn, KvValue,
} from "../src/index.js";

// The type exports, held by the compiler: typecheck fails if one is gone.
export type KvTypes = [
  KvConnectOptions, KvSigner, KvDomain, KvStorage, KvStream, KvValue, KvEntry, KvOutcome, KvResult, KvStreamInfo, KvStatus, KvDeletable,
  KvTxn, KvIterator, Bytes,
];

describe("the package index", () => {
  // TS-20
  it.each(["KvClient", "KvRefused", "KvPendingError", "streamId", "kvKeySigner", "KV_LABEL", "KV_MAX_RECORD", "KV_TESTNET_DOMAIN", "KV_RIGHTS"])(
    "exports %s",
    (name) => {
      expect((index as Record<string, unknown>)[name]).toBeDefined();
    },
  );

  // TS-20
  it.each(["KvTxnDoneError", "kvStatementProto", "Level", "StreamState", "KvAbortError", "KvUnknownOutcomeError"])("has no %s", (name) => {
    expect(name in index).toBe(false);
  });
});
