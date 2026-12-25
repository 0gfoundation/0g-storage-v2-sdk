import { describe, expect, it } from "vitest";
import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { isTransient, StorageError } from "../src/errors.js";
import { GetLayoutResponseSchema, RefusalReason } from "../src/gen/layout/v1/layout_pb.js";
import { Placement } from "../src/layout.js";
import { awaitEpochChange, retryControlPlane, sleep } from "../src/retry.js";
import { fast, layoutRefused, unavailable } from "./support/fakes.js";

// script answers a call from a list, then with its last entry forever.
function script<T>(...answers: (T | Error)[]) {
  let calls = 0;
  const call = async (): Promise<T> => {
    const a = answers[Math.min(calls++, answers.length - 1)]!;
    if (a instanceof Error) throw a;
    return a;
  };
  return { call, calls: () => calls };
}

describe("retryControlPlane", () => {
  it("rides out a layout that is restarting", async () => {
    const s = script<string>(unavailable(), unavailable(), "ok");
    expect(await retryControlPlane(fast, isTransient, s.call)).toBe("ok");
    expect(s.calls()).toBe(3);
  });

  it("gives up after the wait, with the last error", async () => {
    const s = script<string>(unavailable("down"));
    const start = Date.now();
    await expect(retryControlPlane(fast, isTransient, s.call)).rejects.toThrow("down");
    expect(Date.now() - start).toBeGreaterThanOrEqual(fast.controlPlaneWaitMs - 5);
    expect(s.calls()).toBeGreaterThan(3);
  });

  it("fails at once on an error that is not transient", async () => {
    // RM-48: a reason the layout keeps and never retries.
    const s = script<string>(layoutRefused(RefusalReason.PENDING_CAP, false), "ok");
    await expect(retryControlPlane(fast, isTransient, s.call)).rejects.toThrow("PENDING_CAP");
    expect(s.calls()).toBe(1);
  });

  it("rides through a seal wave for the epoch wait", async () => {
    const pending = layoutRefused(RefusalReason.RECONFIG_PENDING, true);
    const s = script<string>(pending, pending, pending, "ok");
    expect(await retryControlPlane({ ...fast, controlPlaneWaitMs: 1 }, isTransient, s.call)).toBe("ok");
    expect(s.calls()).toBe(4);
  });

  it("stops when the signal is aborted", async () => {
    const ac = new AbortController();
    const s = script<string>(unavailable());
    const p = retryControlPlane({ ...fast, controlPlaneWaitMs: 10_000 }, isTransient, s.call, ac.signal);
    await sleep(10);
    ac.abort(new Error("stopped"));
    await expect(p).rejects.toThrow("stopped");
  });
});

describe("awaitEpochChange", () => {
  const at = (epoch: bigint) => create(GetLayoutResponseSchema, { epoch, r: 1, chunkSize: 4n, segments: [{ startPos: 0n, stripes: [{ nodes: [{ providerId: 1n, endpoint: "h:1" }] }] }] });

  it("returns once the layout moves past the stale epoch", async () => {
    const answers = [at(1n), at(1n), at(1n), at(2n)];
    const p = new Placement({ getLayout: async () => answers.shift() ?? at(2n), nextTokens: async () => { throw new Error("unused"); } });
    await p.refresh();
    await awaitEpochChange(p, 0n, 1n, fast);
    expect((await p.resolve(0n)).epoch).toBe(2n);
  });

  it("fails once the epoch stays for the whole wait", async () => {
    const p = new Placement({ getLayout: async () => at(1n), nextTokens: async () => { throw new Error("unused"); } });
    await expect(awaitEpochChange(p, 0n, 1n, fast)).rejects.toThrow(StorageError);
  });

  it("keeps polling through a layout that fails to answer", async () => {
    const answers: (Error | ReturnType<typeof at>)[] = [at(1n), new ConnectError("down", Code.Unavailable), at(3n)];
    const p = new Placement({ getLayout: async () => { const a = answers.shift() ?? at(3n); if (a instanceof Error) throw a; return a; }, nextTokens: async () => { throw new Error("unused"); } });
    await p.refresh();
    await awaitEpochChange(p, 0n, 1n, fast);
    expect((await p.resolve(0n)).epoch).toBe(3n);
  });
});
