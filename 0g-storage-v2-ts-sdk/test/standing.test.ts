import { create } from "@bufbuild/protobuf";
import { secp256k1 } from "@noble/curves/secp256k1.js";
import { afterEach, describe, expect, it } from "vitest";
import { addressOf } from "../src/auth/binding.js";
import { StorageError } from "../src/errors.js";
import { GetPricesResponseSchema, GetStandingResponseSchema, PayerStandingSchema } from "../src/gen/layout/v1/layout_pb.js";
import { RelayerClient, relayerURL } from "../src/relayer.js";
import { checkStanding, pricesOf, standingOf, type PayerStanding, type Standing } from "../src/standing.js";
import { fast } from "./support/fakes.js";
import { FakeRelayer } from "./support/relayer.js";

const ids = {
  accountId: "0193a8f0-6c1e-7a00-8000-00000000000a",
  principalId: "0193a8f0-6c1e-7a00-8000-00000000000c",
  keyId: "0193a8f0-6c1e-7a00-8000-00000000000b",
};

// randomKey is a fresh 32-byte key.
const randomKey = (): Uint8Array => secp256k1.utils.randomSecretKey();

const closers: (() => Promise<void>)[] = [];
afterEach(async () => { for (const c of closers.splice(0)) await c(); });

// relayerClientOf is a RelayerClient on fake that signs with key.
async function relayerClientOf(fake: FakeRelayer, key: Uint8Array): Promise<RelayerClient> {
  const r = new RelayerClient(relayerURL(fake.url || await fake.start()), fake.domain, key, fast);
  closers.push(() => r.close());
  return r;
}

describe("the standing and the prices", () => {
  it("reads the layout's standing and prices", () => {
    // No budget bounds the owner: allowanceMicros is unset, which is not 0.
    const stop = standingOf(create(GetStandingResponseSchema, { ...ids, verdict: "stop", reason: "no_funds", resetsAt: 0n }));
    expect(stop).toEqual({ ...ids, verdict: "stop", reason: "no_funds", emailBound: false });
    for (const k of ["resetsAt", "unpaidSince", "reclaimAt"]) expect(k in stop, k).toBe(false);
    expect("allowanceMicros" in stop).toBe(false);
    expect(standingOf(create(GetStandingResponseSchema, { ...ids, verdict: "stop", reason: "no_funds", allowanceMicros: 0n })))
      .toEqual({ ...ids, verdict: "stop", reason: "no_funds", allowanceMicros: 0n, emailBound: false });
    expect("payer" in stop).toBe(false);

    // An owner of an account that pays for itself also reads its payer's figures.
    const payer: PayerStanding = { payerId: ids.accountId, liveMicros: 0n, recurringMicros: 1_250_000n, runwaySecs: 0n, lasts: false };
    expect(standingOf(create(GetStandingResponseSchema, { ...ids, verdict: "stop", reason: "no_funds", payer: create(PayerStandingSchema, payer) })))
      .toEqual({ ...ids, verdict: "stop", reason: "no_funds", payer, emailBound: false });

    // An unpaid account's says since when, and from when its data may be erased.
    expect(standingOf(create(GetStandingResponseSchema, { ...ids, verdict: "stop", reason: "no_funds", unpaidSince: 1_800_000_000n, reclaimAt: 1_800_007_200n, emailBound: true })))
      .toEqual({ ...ids, verdict: "stop", reason: "no_funds", emailBound: true,
        unpaidSince: new Date("2027-01-15T08:00:00Z"), reclaimAt: new Date("2027-01-15T10:00:00Z") });

    const prices = create(GetPricesResponseSchema, { windowStart: 1_800_057_600n, storageMicrosPerTibHour: 13_700n, hotMicrosPerGib: 50_000n, replicas: 3 });
    expect(pricesOf(prices)).toEqual({ storageMicrosPerTiBHour: 13_700n, hotMicrosPerGiB: 50_000n, replicas: 3 });
  });

  it("refuses a standing that is not one", () => {
    const serve: Standing = { ...ids, verdict: "serve", emailBound: true };
    const noFunds: Standing = { ...ids, verdict: "stop", reason: "no_funds", emailBound: true };
    const bad: Standing[] = [
      { ...serve, accountId: "" },
      { ...serve, verdict: "maybe" as Standing["verdict"] },
      { ...serve, verdict: "stop" },
      { ...serve, reason: "no_funds" },
      { ...serve, allowanceMicros: -1n },
      { ...noFunds, reason: "key_budget", resetsAt: new Date(-1000) },
      { ...noFunds, unpaidSince: new Date(1000) },
      { ...noFunds, unpaidSince: new Date(1000), reclaimAt: new Date(999) },
      { ...noFunds, unpaidSince: new Date(1000), reclaimAt: new Date(NaN) },
      { ...serve, payer: { payerId: ids.accountId, liveMicros: 0n, recurringMicros: -1n, runwaySecs: 0n, lasts: false } },
      { ...serve, payer: { payerId: ids.accountId, liveMicros: 0n, recurringMicros: 0n, runwaySecs: -1n, lasts: false } },
    ];
    for (const s of bad) {
      expect(() => checkStanding(s), JSON.stringify(s, (_, v) => (typeof v === "bigint" ? `${v}n` : v))).toThrow(StorageError);
    }
    expect(checkStanding({ ...serve, allowanceMicros: 1n })).toEqual({ ...serve, allowanceMicros: 1n });
    expect(checkStanding(serve)).toEqual(serve);
    // An owner in debt reads its balance (spec §15).
    const inDebt: Standing = { ...noFunds, unpaidSince: new Date(1000), reclaimAt: new Date(1000),
      payer: { payerId: ids.accountId, liveMicros: -2_500_000n, recurringMicros: 1_250_000n, runwaySecs: 0n, lasts: false } };
    expect(checkStanding(inDebt)).toEqual(inDebt);
  });

  it("reads the standing through the relayer, signed by the key, and checks it, and its prices, unsigned", async () => {
    const fake = new FakeRelayer();
    closers.push(() => fake.close());
    const key = randomKey();
    const r = await relayerClientOf(fake, key);
    const who = addressOf(key).toLowerCase();
    const serve = { ...ids, verdict: "serve", reason: "", resetsAt: 0 };

    fake.standings.set(who, { ...serve, allowanceMicros: 4_200_000 });
    expect((await r.standing()).allowanceMicros).toBe(4_200_000n);

    fake.standings.set(who, serve);
    const s = await r.standing();
    expect(s).toEqual({ ...ids, verdict: "serve", emailBound: true });
    expect("allowanceMicros" in s).toBe(false);

    fake.standings.set(who, { ...serve, verdict: "stop", reason: "no_funds", unpaidSince: 1_800_000_000, reclaimAt: 1_800_007_200, emailBound: false });
    expect(await r.standing()).toEqual({ ...ids, verdict: "stop", reason: "no_funds", emailBound: false,
      unpaidSince: new Date("2027-01-15T08:00:00Z"), reclaimAt: new Date("2027-01-15T10:00:00Z") });

    const payer = { payerId: ids.accountId, liveMicros: 10_500_000, recurringMicros: 1_250_000, runwaySecs: 725_760, lasts: false };
    fake.standings.set(who, { ...serve, payer });
    expect(await r.standing()).toEqual({ ...ids, verdict: "serve", emailBound: true,
      payer: { payerId: ids.accountId, liveMicros: 10_500_000n, recurringMicros: 1_250_000n, runwaySecs: 725_760n, lasts: false } });

    // An owner in debt reads its balance below 0 (spec §15).
    fake.standings.set(who, { ...serve, payer: { ...payer, liveMicros: -2_500_000, runwaySecs: 0 } });
    expect((await r.standing()).payer).toEqual({ payerId: ids.accountId, liveMicros: -2_500_000n, recurringMicros: 1_250_000n, runwaySecs: 0n, lasts: false });

    // The layout saturates a runway past what a double holds exactly at
    // MaxInt64 by design, which JSON.parse reads as 2^63: still a runway.
    fake.standings.set(who, { ...serve, payer: { ...payer, recurringMicros: 1, runwaySecs: 2 ** 63 } });
    expect((await r.standing()).payer?.runwaySecs).toBe(2n ** 63n);

    for (const bad of [{ reason: "no_funds" }, { emailBound: "yes" }, { unpaidSince: "0" }, { unpaidSince: 5, reclaimAt: 4 }]) {
      fake.standings.set(who, { ...serve, ...bad });
      await expect(r.standing(), JSON.stringify(bad)).rejects.toThrow(StorageError);
    }
    for (const bad of [{ ...payer, lasts: "no" }, { ...payer, liveMicros: 2 ** 53 }, { ...payer, payerId: 7 }, { ...payer, recurringMicros: -1 },
      { ...payer, runwaySecs: -1 }, { ...payer, runwaySecs: 1.5 }, { ...payer, runwaySecs: "7" }]) {
      fake.standings.set(who, { ...serve, payer: bad });
      await expect(r.standing(), JSON.stringify(bad)).rejects.toThrow(StorageError);
    }

    // The prices are an open read: each rate a bigint, as the layout's.
    fake.prices = { storageMicrosPerTibHour: 13_700, hotMicrosPerGib: 50_000, replicas: 5 };
    expect(await r.prices()).toEqual({ storageMicrosPerTiBHour: 13_700n, hotMicrosPerGiB: 50_000n, replicas: 5 });
    expect(fake.calls).toEqual([...Array(17).fill("standing"), "prices"]);
  });

  it("rides out the relayer's no_price on the prices, and refuses prices that are not", async () => {
    const fake = new FakeRelayer();
    closers.push(() => fake.close());
    const r = await relayerClientOf(fake, randomKey());
    fake.prices = { storageMicrosPerTibHour: 13_700, hotMicrosPerGib: 50_000, replicas: 5 };
    // Before a price is recorded the relayer answers 503 no_price, retried.
    const noPrice = { status: 503, code: "Unavailable", reason: "", retry: true, accountReason: "no_price" };
    fake.pricesRefusals.push(noPrice, noPrice);
    expect(await r.prices()).toEqual({ storageMicrosPerTiBHour: 13_700n, hotMicrosPerGiB: 50_000n, replicas: 5 });
    expect(fake.calls).toEqual(["prices", "prices", "prices"]);

    for (const bad of [{ ...fake.prices, replicas: -1 }, { ...fake.prices, storageMicrosPerTibHour: "13700" }, { ...fake.prices, hotMicrosPerGib: 2 ** 53 },
      { storageMicrosPerTibHour: 13_700, replicas: 5 }]) {
      fake.prices = bad;
      await expect(r.prices(), JSON.stringify(bad)).rejects.toThrow(StorageError);
    }
  });
});
