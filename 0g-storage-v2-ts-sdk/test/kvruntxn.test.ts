import { afterEach, describe, expect, it } from "vitest";
import { Outcome } from "../src/gen/kv/v1/kv_pb.js";
import { RefusalReason } from "../src/gen/layout/v1/layout_pb.js";
import { KvAbortError, KvBulkLoadError, KvUnknownOutcomeError } from "../src/kv/errors.js";
import type { KvTxn } from "../src/kv/txn.js";
import { kvRig, type Rig } from "./support/kvrig.js";

let rig: Rig;
afterEach(async () => { await rig.close(); });

const text = (b: Uint8Array | undefined) => (b === undefined ? undefined : new TextDecoder().decode(b));

async function withStream() {
  rig = await kvRig({ level: "write" });
  return rig.fake.store.create("s").stream;
}

describe("runTxn, as the Go SDK's RunTxn", () => {
  it("re-runs a conflict at a snapshot holding the commit it conflicted with", async () => {
    const s = await withStream();
    rig.fake.store.put(s, "n", "1");
    const snapshots: bigint[] = [];
    let runs = 0;
    const n = await rig.client.runTxn(async (t: KvTxn) => {
      snapshots.push(t.snapshot);
      const v = Number(text((await t.get(s, "n")).value));
      if (runs++ === 0) rig.fake.store.put(s, "n", "10"); // another committer, after this read
      t.put(s, "n", String(v + 1));
    });
    expect(runs).toBe(2);
    expect(snapshots).toEqual([1n, 2n]);
    expect(n).toBe(3n);
    expect(text((await rig.client.get(s, "n")).value)).toBe("11");
    expect(rig.fake.methods().filter((m) => m === "Begin").length).toBe(2);
  });

  it.each([Outcome.SNAPSHOT_TOO_OLD, Outcome.NEW_SEQUENCER])("re-runs outcome %s at a fresh snapshot", async (outcome) => {
    const s = await withStream();
    rig.fake.script.push({ outcome });
    let runs = 0;
    expect(await rig.client.runTxn((t) => { runs++; t.put(s, "k", "v"); })).toBe(1n);
    expect(runs).toBe(2);
  });

  it("returns a refusal, an unknown outcome and fn's own error without re-running", async () => {
    const s = await withStream();
    let runs = 0;
    rig.fake.script.push({ outcome: Outcome.REFUSED, reason: RefusalReason.NOT_A_WRITER });
    const refused = await rig.client.runTxn((t) => { runs++; t.put(s, "k", "v"); }).catch((e: unknown) => e) as KvAbortError;
    expect([refused.outcome, refused.refusal?.reason, runs]).toEqual(["REFUSED", "NOT_A_WRITER", 1]);
    rig.fake.script.push({ unknown: true });
    const unknown = await rig.client.runTxn((t) => { runs++; t.put(s, "k", "v"); }).catch((e: unknown) => e);
    expect(unknown).toBeInstanceOf(KvUnknownOutcomeError);
    expect(runs).toBe(2);
    expect(await (unknown as KvUnknownOutcomeError).resolve()).toBe(1n);
    const mine = new Error("app");
    await expect(rig.client.runTxn(() => { runs++; throw mine; })).rejects.toBe(mine);
    expect(runs).toBe(3);
  });

  it("runs at most maxAttempts times, then returns the last abort", async () => {
    const s = await withStream();
    for (let i = 0; i < 3; i++) rig.fake.script.push({ outcome: Outcome.SNAPSHOT_TOO_OLD });
    let runs = 0;
    const err = await rig.client.runTxn((t) => { runs++; t.put(s, "k", "v"); }, { maxAttempts: 3 }).catch((e: unknown) => e) as KvAbortError;
    expect([err.outcome, runs]).toEqual(["SNAPSHOT_TOO_OLD", 3]);
    await expect(rig.client.runTxn(() => {}, { maxAttempts: 0 })).rejects.toThrow(/maxAttempts/);
  });
});

describe("bulkLoad", () => {
  const pairs = (n: number) => Array.from({ length: n }, (_, i): [string, string] => [`k${i}`, `v${i}`]);

  it("writes the pairs as blind transactions of at most batch writes, from an iterable or an async one", async () => {
    const s = await withStream();
    expect(await rig.client.bulkLoad(s, pairs(5), 2)).toBe(3n);
    expect(rig.fake.headers.map((h) => h.reads.length)).toEqual([0, 0, 0]);
    expect(text((await rig.client.get(s, "k4")).value)).toBe("v4");
    async function* gen() { yield* pairs(4).map(([k, v]): [string, string] => [k, v + "!"]); }
    expect(await rig.client.bulkLoad(s, gen(), 2)).toBe(5n);
    expect(await rig.client.bulkLoad(s, [], 2)).toBe(0n);
    await expect(rig.client.bulkLoad(s, pairs(1), 0)).rejects.toThrow(/batch/);
  });

  it("stops at a refused batch, naming the last commit before it", async () => {
    const s = await withStream();
    rig.fake.script.push({ pass: true }, { outcome: Outcome.REFUSED, reason: RefusalReason.NOT_A_WRITER });
    const err = await rig.client.bulkLoad(s, pairs(6), 2).catch((e: unknown) => e) as KvBulkLoadError;
    expect(err).toBeInstanceOf(KvBulkLoadError);
    expect(err.committed).toBe(1n);
    expect((err.cause as KvAbortError).outcome).toBe("REFUSED");
  });

  // As the Go SDK's BulkLoad: a batch commits before the next pair is
  // pulled, and a load that stops releases its source.
  it("pulls no pair past a full batch before committing it, and closes the source when it stops", async () => {
    const s = await withStream();
    const commits = () => rig.fake.methods().filter((m) => m === "Commit").length;
    const pulls: number[] = [];
    let returned = 0;
    const src: AsyncIterator<[string, string]> & AsyncIterable<[string, string]> = {
      [Symbol.asyncIterator]() { return this; },
      async next() {
        pulls.push(commits());
        const i = pulls.length - 1;
        return i < 6 ? { done: false, value: [`k${i}`, `v${i}`] } : { done: true, value: undefined };
      },
      async return() { returned++; return { done: true, value: undefined }; },
    };
    rig.fake.script.push({ pass: true }, { outcome: Outcome.REFUSED, reason: RefusalReason.NOT_A_WRITER });
    await expect(rig.client.bulkLoad(s, src, 2)).rejects.toBeInstanceOf(KvBulkLoadError);
    expect(pulls).toEqual([0, 0, 1, 1]);
    expect(returned).toBe(1);
  });
});
