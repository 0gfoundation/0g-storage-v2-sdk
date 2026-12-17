import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { sha256 } from "@noble/hashes/sha2.js";
import { getAddress } from "ethers";
import { RefusalReason, RefusalSchema } from "../../src/gen/layout/v1/layout_pb.js";
import { domainText } from "../../src/kv/sign.js";
import { digest, type Domain } from "../../src/relayauth.js";
import { recoverSigner } from "./sigs.js";
import { hex, unhex } from "./vectors.js";

// Level is a key's level at a guarded instance (kv-remote-access-design.md
// §5.1); none is a live key of the account with a flag off.
export type Level = "none" | "read" | "write" | "manage" | "own";
const RANK: Record<Level, number> = { none: 0, read: 1, write: 2, manage: 3, own: 4 };

// METHOD_LEVEL is the gate's table (§5.2): every method's level.
export const METHOD_LEVEL: Record<string, Exclude<Level, "none">> = {
  Status: "read", Begin: "read", Get: "read", Scan: "read", GetStream: "read", Commit: "read",
  CreateStream: "manage", GrantAdmin: "manage", RenounceAdmin: "manage", GrantWriter: "manage", RevokeWriter: "manage", SetWriterCap: "manage",
  RevokeAdmin: "own", OfferOwnership: "own", WithdrawOffer: "own", AcceptOwnership: "own", DropStream: "own",
};

// GateOptions are what a fake instance's gate admits by: its operator
// address and domain, and, when guarded, each key's level by address (an
// address not listed is unknown). nowMs is the instance's clock.
export interface GateOptions {
  operator: string;
  domain: Domain;
  keys?: Map<string, Level>;
  windowSecs?: number;
  nowMs?: () => number;
}

// Admitted is what the gate found of a call: the signer (none on an open
// instance) and its level.
export interface Admitted {
  signer: string | undefined;
  level: Level;
}

// FakeGate checks a call as a guarded instance's gate and body check do
// (§4.5, §4.6), on the headers and the first message's bytes, refusing as
// §5.4 says: every refusal carries x-0g-instance and x-0g-domain.
export class FakeGate {
  constructor(private readonly o: GateOptions) {}

  admit(method: string, header: Headers, first: Uint8Array): Admitted {
    const keys = this.o.keys;
    if (!keys) return { signer: undefined, level: "own" };
    const one = (name: string, re: RegExp) => {
      const v = header.get(name);
      if (v === null || v.includes(",") || !re.test(v)) throw this.refuse(Code.Unauthenticated, "unauthenticated");
      return v;
    };
    const sig = one("x-0g-signature", /^0x[0-9a-fA-F]{130}$/);
    const signedAt = BigInt(one("x-0g-signed-at", /^[0-9]{1,20}$/));
    const bodyHash = one("x-0g-body-sha256", /^0x[0-9a-fA-F]{64}$/);
    const instance = one("x-0g-instance", /^0x[0-9a-fA-F]{40}$/);
    const now = BigInt(Math.floor((this.o.nowMs ?? Date.now)() / 1000));
    const window = BigInt(this.o.windowSecs ?? 300);
    if (signedAt > now + window || signedAt < now - window) {
      throw this.refuse(Code.Unauthenticated, "signature expired; correct the clock from date", RefusalReason.AUTHORIZATION_EXPIRED);
    }
    if (getAddress(instance.toLowerCase()) !== getAddress(this.o.operator)) {
      throw this.refuse(Code.Unauthenticated, "signed for another instance; see x-0g-instance", RefusalReason.AUTHORIZATION_MISMATCH);
    }
    const d = digest(this.o.domain, { kind: "KVCall", instance: this.o.operator, method: `/kvinstance.v1.Instance/${method}`, bodyHash: unhex(bodyHash.slice(2)), signedAt });
    const signer = recoverSigner(d, unhex(sig.slice(2)));
    const level = signer && keys.get(signer.toLowerCase());
    if (!signer || !level) throw this.refuse(Code.Unauthenticated, "unauthenticated");
    const needs = METHOD_LEVEL[method];
    if (!needs) throw this.refuse(Code.Unimplemented, "unknown method");
    if (RANK[level] < RANK[needs]) throw this.refuse(Code.PermissionDenied, `key level ${level} does not allow ${method}; it needs ${needs}`);
    if ("0x" + hex(sha256(first)) !== bodyHash.toLowerCase()) throw this.refuse(Code.Unauthenticated, "unauthenticated");
    return { signer, level };
  }

  // refuse is a gate refusal: code and message, a Refusal detail when
  // reason is given, and the instance's address and domain.
  refuse(code: Code, message: string, reason?: RefusalReason): ConnectError {
    const meta = { "x-0g-instance": this.o.operator.toLowerCase(), "x-0g-domain": domainText(this.o.domain) };
    const details = reason === undefined ? [] : [{ desc: RefusalSchema, value: create(RefusalSchema, { reason, retry: false }) }];
    return new ConnectError(message, code, meta, details);
  }
}
