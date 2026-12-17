import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Code, ConnectError } from "@connectrpc/connect";
import * as cooldowns from "../src/cooldown.js";
import { WriteCooldown } from "../src/cooldown.js";
import { DEFAULT_TUNING } from "../src/tuning.js";
import { RefusalReason as NodeReason } from "../src/gen/storage/v1/storage_pb.js";
import type { NodeRef } from "../src/layout.js";
import { nodeRefused, unavailable } from "./support/fakes.js";

const ref = (id: number): NodeRef => ({ providerId: BigInt(id), endpoint: `node-${id}:9000`, operatorAddress: "" });

// Downloads read hot nodes through the relayer alone: no read of a storage
// node is left to keep a cooldown or a concurrency for.
describe("the read tuning", () => {
  it("is gone: no read Cooldown, no downloadConcurrency", () => {
    expect("Cooldown" in cooldowns).toBe(false);
    expect("downloadConcurrency" in DEFAULT_TUNING).toBe(false);
  });
});

// The write cooldown, as the Go client's unitPool.cooling keeps it
// (client/transfer/units.go: gaveUp, noteWrite, cooled, prune).
describe("WriteCooldown", () => {
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ["Date"] });
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  it("holds a node a chunk gave up on for ms, then forgets it", () => {
    const w = new WriteCooldown(1_000);
    w.gaveUp(ref(1));
    vi.advanceTimersByTime(999);
    expect(w.cooled([ref(1)])).toEqual(ref(1));
    vi.advanceTimersByTime(1);
    expect(w.cooled([ref(1)])).toBeUndefined();
    vi.setSystemTime(Date.now() - 500); // forgotten, not just past: set back, the clock finds nothing
    expect(w.cooled([ref(1)])).toBeUndefined();
  });

  it("answers the first of the replicas that is cooling", () => {
    const w = new WriteCooldown(1_000);
    w.gaveUp(ref(3));
    w.gaveUp(ref(2));
    expect(w.cooled([ref(1), ref(2), ref(3)])).toEqual(ref(2));
    expect(w.cooled([ref(1), ref(4)])).toBeUndefined();
  });

  it("lets a node out on any answer to a write, a refusal included, but not on one unanswered", () => {
    const w = new WriteCooldown(1_000);
    for (const answer of [undefined, nodeRefused(NodeReason.CAPACITY_EXHAUSTED, false, Code.ResourceExhausted), nodeRefused(NodeReason.WRONG_EPOCH), new ConnectError("no", Code.Internal)]) {
      w.gaveUp(ref(1));
      w.note(ref(1), unavailable());
      w.note(ref(1), new ConnectError("slow", Code.DeadlineExceeded));
      expect(w.cooled([ref(1)])).toEqual(ref(1));
      w.note(ref(1), answer);
      expect(w.cooled([ref(1)]), `after ${String(answer)}`).toBeUndefined();
    }
  });

  it("puts no node there for unanswered writes alone", () => {
    const w = new WriteCooldown(1_000);
    w.note(ref(1), unavailable());
    expect(w.cooled([ref(1)])).toBeUndefined();
  });

  it("drops the nodes a layout no longer names", () => {
    const w = new WriteCooldown(1_000);
    w.gaveUp(ref(1));
    w.gaveUp(ref(2));
    w.prune([ref(2), ref(3)]);
    expect(w.cooled([ref(1)])).toBeUndefined();
    expect(w.cooled([ref(2)])).toEqual(ref(2));
  });

  it("is off at 0 ms", () => {
    const w = new WriteCooldown(0);
    w.gaveUp(ref(1));
    expect(w.cooled([ref(1)])).toBeUndefined();
  });
});
