import { secp256k1 } from "@noble/curves/secp256k1.js";
import { computeAddress } from "ethers";
import { hex } from "./vectors.js";

// recoverSigner is what a verifier makes of sig over digest, as Go's
// relayauth.Recover does: 65 bytes with V in {0, 1} (a wallet's 27 or 28 is
// refused), else no address; a high S is accepted.
export function recoverSigner(digest: Uint8Array, sig: Uint8Array): string | undefined {
  if (sig.length !== 65 || sig[64]! > 1) return undefined;
  const rec = new Uint8Array(65);
  rec[0] = sig[64]!;
  rec.set(sig.subarray(0, 64), 1);
  return computeAddress("0x" + hex(secp256k1.recoverPublicKey(rec, digest, { prehash: false })));
}
