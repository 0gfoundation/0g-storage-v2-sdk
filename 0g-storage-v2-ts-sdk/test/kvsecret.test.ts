import { afterEach, describe, expect, it } from "vitest";
import { KvUnknownOutcomeError } from "../src/kv/errors.js";
import { kvRig, type Rig } from "./support/kvrig.js";
import { holdsKey, views } from "./support/secret.js";
import { unhex } from "./support/vectors.js";

let rig: Rig | undefined;
afterEach(async () => { await rig?.close(); rig = undefined; });

// Goal 5 (kv-remote-access-design.md §2): no log line holds the caller's key,
// whatever an app logs of the KV client's objects and errors.
describe("the KV client's objects and errors", () => {
  it("hold the caller's key in nothing a logger, util.inspect or JSON reaches", async () => {
    rig = await kvRig({ level: "write" });
    const key = unhex(rig.userKey);
    const s = rig.fake.store.create("s").stream;
    rig.fake.script.push({ unknown: true });
    const t = await rig.client.begin();
    t.put(s, "k", "v");
    const err = await t.commit().catch((e: unknown) => e);
    expect(err).toBeInstanceOf(KvUnknownOutcomeError);
    const objects: Record<string, object> = { err: err as object, client: rig.client, txn: t, signer: rig.client.signer!, iterator: rig.client.scan(s), txnIterator: (await rig.client.begin()).scan(s) };
    for (const [name, o] of Object.entries(objects)) {
      for (const [i, text] of views(o).entries()) expect(holdsKey(text, key), `${name}, view ${i}`).toBe(false);
    }
    // The error still resolves through the transaction it holds.
    expect(await (err as KvUnknownOutcomeError).resolve()).toBeGreaterThan(0n);
  });
});
