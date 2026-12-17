import { Code } from "@connectrpc/connect";
import { afterEach, describe, expect, it } from "vitest";
import { StorageError } from "../src/errors.js";
import { StreamState } from "../src/gen/kv/v1/kv_pb.js";
import { streamId } from "../src/kv/keys.js";
import { kvRig, type Rig } from "./support/kvrig.js";

let rig: Rig;
afterEach(async () => { await rig.close(); });

describe("the KV client's stream calls", () => {
  it("each act as the operator on the instance, signed by the caller's key", async () => {
    rig = await kvRig({ level: "own" });
    const c = rig.client;
    const info = await c.createStream("accounts");
    expect(info.stream).toEqual(streamId(rig.operator, "accounts"));
    const s = info.stream;
    expect((await c.getStream(s)).name).toBe("accounts");
    expect((await c.grantAdmin(s, "p-1")).admins).toEqual(["p-1"]);
    expect((await c.revokeAdmin(s, "p-1")).admins).toEqual([]);
    await c.grantAdmin(s, rig.fake.store.principal);
    expect((await c.renounceAdmin(s)).admins).toEqual([]);
    expect((await c.grantWriter(s, "p-2")).writers).toEqual(["p-2"]);
    const capped = await c.setWriterCap(s, "p-2", 1024n);
    expect(capped.writerCaps.map((w) => [w.principalId, w.maxRecordBytesPerDay])).toEqual([["p-2", 1024n]]);
    expect((await c.clearWriterCap(s, "p-2")).writerCaps).toEqual([]);
    expect((await c.revokeWriter(s, "p-2")).writers).toEqual([]);
    expect((await c.offerOwnership(s, "a-other")).pendingAccount).toBe("a-other");
    expect((await c.withdrawOffer(s)).pendingAccount).toBe("");
    await c.offerOwnership(s, "a-other");
    expect((await c.acceptOwnership(s)).pendingAccount).toBe("");
    expect((await c.dropStream(s)).state).toBe(StreamState.DROPPED);
    expect(rig.fake.methods()).toEqual([
      "CreateStream", "GetStream", "GrantAdmin", "RevokeAdmin", "GrantAdmin", "RenounceAdmin", "GrantWriter", "SetWriterCap", "SetWriterCap",
      "RevokeWriter", "OfferOwnership", "WithdrawOffer", "OfferOwnership", "AcceptOwnership", "DropStream",
    ]);
    for (const seen of rig.fake.seen) expect(seen.admitted?.signer).toBe(rig.user);
  });

  it("refuse a stream id that is not 16 bytes before sending anything", async () => {
    rig = await kvRig({ level: "own" });
    await expect(rig.client.getStream(new Uint8Array(15))).rejects.toThrow(/16 bytes/);
    expect(rig.fake.seen).toEqual([]);
  });

  it("pass an instance's plain refusal on with its code", async () => {
    rig = await kvRig({ level: "own" });
    const err = await rig.client.getStream(new Uint8Array(16)).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(StorageError);
    expect((err as StorageError).code).toBe(Code.NotFound);
    expect((err as StorageError).message).toBe("kv GetStream: no such stream");
  });
});
