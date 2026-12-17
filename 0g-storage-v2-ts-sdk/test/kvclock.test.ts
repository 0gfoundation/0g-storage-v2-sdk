import { afterEach, describe, expect, it } from "vitest";
import { RefusedError } from "../src/errors.js";
import { kvRig, type Rig } from "./support/kvrig.js";
import { hex } from "./support/vectors.js";

let rig: Rig;
afterEach(async () => { await rig.close(); });

const tenMinutes = 600_000;
async function* source(s: string) { yield new TextEncoder().encode(s); }

describe("the client's clock", () => {
  it("is corrected from a stale statement's refusal, and the call signed and sent once more", async () => {
    rig = await kvRig({ level: "write", now: () => Date.now() + tenMinutes });
    const s = rig.fake.store.create("s").stream;
    const t = await rig.client.begin();
    t.putStream(s, "k", source("v"), 1);
    expect(await t.commit()).toBe(1n);
    expect(rig.fake.methods()).toEqual(["Begin", "Begin", "Commit"]);
    expect(rig.fake.seen.map((x) => x.admitted !== undefined)).toEqual([false, true, true]);
  });

  it("re-sends a Commit refused as stale with a fresh salt while it holds its values, never one whose source was read", async () => {
    let skew = 0;
    rig = await kvRig({ level: "write", nowMs: () => Date.now() + skew });
    const s = rig.fake.store.create("s").stream;
    const t = await rig.client.begin();
    t.put(s, "k", "v");
    skew = tenMinutes; // the instance's clock jumps
    expect(await t.commit()).toBe(1n);
    const [a, b] = rig.fake.headers.map((h) => hex(h.salt));
    expect(a).not.toBe(b);
    const u = await rig.client.begin();
    skew = 2 * tenMinutes;
    let read!: () => void;
    rig.fake.holdCommit = new Promise((r) => { read = r; });
    u.putStream(s, "j", (async function* () { yield new TextEncoder().encode("w"); read(); })(), 1);
    const err = await u.commit().catch((e: unknown) => e) as RefusedError;
    expect(err).toBeInstanceOf(RefusedError);
    expect(err.reason).toBe("AUTHORIZATION_EXPIRED");
    expect(rig.fake.methods().slice(-2)).toEqual(["Begin", "Commit"]);
    expect((await rig.client.get(s, "j")).found).toBe(false);
  });
});
