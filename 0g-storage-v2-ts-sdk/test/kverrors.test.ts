import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { describe, expect, it } from "vitest";
import { RefusedError, StorageError } from "../src/errors.js";
import { RefusalReason, RefusalSchema } from "../src/gen/layout/v1/layout_pb.js";
import { KvDomainMismatchError, KvInstanceMismatchError, KvLevelError, kvError } from "../src/kv/errors.js";
import { KvSigner } from "../src/kv/sign.js";

const instance = "0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed";
const other = "0x00000000000000000000000000000000000000a1";
const domain = { chainId: 16602n, verifyingContract: "0xcc1C3838D7E0DD987780fff7f28EAC7c70C5489b" };
const signer = new KvSigner(new Uint8Array(32).fill(1), domain, instance, Date.now);
const refusal = (reason: RefusalReason) => [{ desc: RefusalSchema, value: create(RefusalSchema, { reason, retry: false }) }];
const meta = (domainText = `16602:${domain.verifyingContract}`) => ({ "x-0g-instance": other, "x-0g-domain": domainText });

describe("kvError", () => {
  it("names both addresses when the call was signed for another instance", () => {
    const err = kvError(new ConnectError("signed for another instance; see x-0g-instance", Code.Unauthenticated, meta(), refusal(RefusalReason.AUTHORIZATION_MISMATCH)), "kv Status", signer);
    expect(err).toBeInstanceOf(KvInstanceMismatchError);
    expect(err).toBeInstanceOf(RefusedError);
    const e = err as KvInstanceMismatchError;
    expect([e.instance, e.answered, e.reason, e.code]).toEqual([instance, other, "AUTHORIZATION_MISMATCH", Code.Unauthenticated]);
    expect(e.message).toContain(instance);
    expect(e.message).toContain(other);
  });

  it("names both domains when an unauthenticated refusal comes from an instance of another domain", () => {
    const err = kvError(new ConnectError("unauthenticated", Code.Unauthenticated, meta(`16601:${domain.verifyingContract}`)), "kv Status", signer);
    expect(err).toBeInstanceOf(KvDomainMismatchError);
    const e = err as KvDomainMismatchError;
    expect([e.domain, e.answered]).toEqual([`16602:${domain.verifyingContract}`, `16601:${domain.verifyingContract}`]);
    // The same refusal under the client's own domain is an unknown key, a plain error.
    const plain = kvError(new ConnectError("unauthenticated", Code.Unauthenticated, meta(`16602:${domain.verifyingContract.toLowerCase()}`)), "kv Status", signer);
    expect(plain).not.toBeInstanceOf(KvDomainMismatchError);
    expect((plain as StorageError).code).toBe(Code.Unauthenticated);
  });

  it("reads the levels of a level refusal, a read-level Commit's included", () => {
    const e = kvError(new ConnectError("key level write does not allow DropStream; it needs own", Code.PermissionDenied), "kv DropStream", signer) as KvLevelError;
    expect(e).toBeInstanceOf(KvLevelError);
    expect([e.level, e.needs, e.code]).toEqual(["write", "own", Code.PermissionDenied]);
    const c = kvError(new ConnectError("key level read does not allow a Commit that writes or resolves; it needs write", Code.PermissionDenied), "kv Commit", signer) as KvLevelError;
    expect([c.level, c.needs]).toEqual(["read", "write"]);
    const none = kvError(new ConnectError("key level none does not allow Status; it needs read", Code.PermissionDenied), "kv Status", signer) as KvLevelError;
    expect(none.level).toBe("none");
  });

  it("passes a layout refusal on as a RefusedError, and a plain status as a StorageError with its code", () => {
    const r = kvError(new ConnectError("operator may not write", Code.PermissionDenied, {}, refusal(RefusalReason.NOT_A_WRITER)), "kv Commit", signer);
    expect(r).toBeInstanceOf(RefusedError);
    expect((r as RefusedError).reason).toBe("NOT_A_WRITER");
    const s = kvError(new ConnectError("no such stream", Code.NotFound), "kv GetStream", undefined) as StorageError;
    expect(s.constructor).toBe(StorageError);
    expect([s.code, s.message]).toEqual([Code.NotFound, "kv GetStream: no such stream"]);
    const own = new StorageError("mine");
    expect(kvError(own, "kv Get", signer)).toBe(own);
  });
});
