import { randomBytes } from "node:crypto";
import { secp256k1 } from "@noble/curves/secp256k1.js";
import { addressOf } from "../../src/auth/binding.js";
import { KvClient, type KvOptions } from "../../src/kv/client.js";
import { FakeKv, type FakeKvOptions, type Level } from "./kvinstance.js";
import { mintTestCa } from "./testca.js";
import { hex } from "./vectors.js";

export const KV_DOMAIN = { chainId: 16602n, verifyingContract: "0xcc1C3838D7E0DD987780fff7f28EAC7c70C5489b" };

// Rig is a fake instance and a client of it, signing with user's key when
// the instance is guarded.
export interface Rig {
  fake: FakeKv;
  client: KvClient;
  user: string;
  userKey: string;
  operator: string;
  // The test CA's PEM, when the instance serves TLS.
  caPem: string | undefined;
  // The guarded instance's levels by key address, which a test may change.
  keys: Map<string, Level>;
  close(): Promise<void>;
}

export interface RigOptions extends Partial<FakeKvOptions> {
  // The caller key's level at a guarded instance; absent, the instance is
  // open and the client signs nothing.
  level?: Level;
  tls?: boolean;
  // The client's clock, and any options of its own.
  now?: () => number;
  client?: Partial<KvOptions>;
}

export const newKey = (): Uint8Array => {
  for (;;) {
    const k = new Uint8Array(randomBytes(32));
    if (secp256k1.utils.isValidSecretKey(k)) return k;
  }
};

export async function kvRig(o: RigOptions = {}): Promise<Rig> {
  const key = newKey();
  const user = addressOf(key);
  const operator = addressOf(newKey());
  const ca = o.tls ? mintTestCa() : undefined;
  const keys = new Map<string, Level>(o.level ? [[user.toLowerCase(), o.level]] : []);
  const fake = await FakeKv.start({ operator, domain: KV_DOMAIN, ...(o.level && { keys }), ...(ca && { identity: ca.leaf }), ...o });
  const signed: Partial<KvOptions> = o.level ? { userKey: hex(key), instanceAddress: operator, chainId: Number(KV_DOMAIN.chainId), storagePayouts: KV_DOMAIN.verifyingContract } : {};
  const transport: Partial<KvOptions> = ca ? { ca: ca.caPem } : { insecureTransport: true };
  const client = await KvClient.open({ address: fake.endpoint, ...transport, ...signed, ...o.client }, o.now ?? Date.now);
  return { fake, client, user, userKey: hex(key), operator, caPem: ca?.caPem, keys, close: async () => { client.close(); await fake.close(); } };
}
