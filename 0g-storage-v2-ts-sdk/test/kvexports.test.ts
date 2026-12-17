import { describe, expect, expectTypeOf, it } from "vitest";
import * as sdk from "../src/index.js";

describe("the package", () => {
  it("exports the KV client, its iterator, errors and streamId, and its transaction as a type alone", () => {
    for (const name of [
      "KvClient", "KvIterator", "streamId", "StreamState", "KvAbortError", "KvBulkLoadError", "KvDomainMismatchError",
      "KvInstanceMismatchError", "KvLevelError", "KvTxnDoneError", "KvUnknownOutcomeError",
    ]) expect(sdk, name).toHaveProperty(name);
    expect(new sdk.KvTxnDoneError()).toBeInstanceOf(sdk.StorageError);
    // A transaction comes from begin: no app constructs one.
    expect(sdk).not.toHaveProperty("KvTxn");
    expectTypeOf<sdk.KvTxn["commit"]>().toBeFunction();
  });
});
