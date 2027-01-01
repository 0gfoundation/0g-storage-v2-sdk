import { StorageError } from "./errors.js";
import type { GetPricesResponse, GetStandingResponse } from "./gen/layout/v1/layout_pb.js";

// Standing is a key's standing with the account service, as the layout
// answers it from its cached verdict (storage-accounts-design.md §13), on
// either path. accountId, principalId and keyId are the account service's
// ids the key resolves to; verdict is "serve" or "stop", reason a stop's
// reason and resetsAt when a stop on a budget or a cap lifts by itself, each
// absent when there is none. allowanceMicros is what the signer's budgets
// alone leave, in micro-USD, never the payer's balance: absent when no
// budget bounds the signer, which is not 0 (D35). unpaidSince and reclaimAt
// are there while the account is unpaid: since when, and from when its data
// may be erased (§11). emailBound is whether an owner or a billing manager of
// the account has an email login: without one nobody is warned before
// reclaimAt. payer is the paying account's figures, for an owner of an
// account that pays for itself alone: absent for anyone else (S15).
export interface Standing {
  accountId: string;
  principalId: string;
  keyId: string;
  verdict: "serve" | "stop";
  reason?: string;
  resetsAt?: Date;
  allowanceMicros?: bigint;
  unpaidSince?: Date;
  reclaimAt?: Date;
  emailBound: boolean;
  payer?: PayerStanding;
}

// PayerStanding is the paying account's figures from the cached verdict
// (storage-accounts-design.md §13), in micro-USD: liveMicros its live
// balance, below 0 in debt (§15), and recurringMicros a day's cost of what
// it keeps; runwaySecs how long the balance lasts at that cost, as the
// layout reckons it, 0 when the balance is not positive; lasts true, with
// runwaySecs 0, while nothing recurs and the balance is positive.
export interface PayerStanding {
  payerId: string;
  liveMicros: bigint;
  recurringMicros: bigint;
  runwaySecs: bigint;
  lasts: boolean;
}

// Prices are the prices in effect, in micro-USD (storage-accounts-design.md
// §9, §13); replicas is the copies held of each byte, each paid for (D22).
export interface Prices {
  storageMicrosPerTiBHour: bigint;
  hotMicrosPerGiB: bigint;
  replicas: number;
}

// checkStanding is s, unless it is no standing, as the Go client's
// Standing.Check says: an empty account id, a verdict other than serve or
// stop, a stop without a reason or a serve with one, a reset before the Unix
// epoch, a negative allowance, data to be erased before it went unpaid, a
// payer's negative recurring cost or runway; never a negative live balance,
// which an owner in debt reads (§15). That is the layout's fault, a
// StorageError.
export function checkStanding(s: Standing): Standing {
  const fault = faultOf(s);
  if (fault) throw new StorageError(`the standing is malformed: ${fault}`);
  return s;
}

function faultOf(s: Standing): string | undefined {
  const reason = s.reason ?? "";
  if (s.accountId === "") return "no account id";
  if (s.verdict !== "serve" && s.verdict !== "stop") return `verdict ${JSON.stringify(s.verdict)}, want serve or stop`;
  if (s.verdict === "stop" && reason === "") return "a stop without a reason";
  if (s.verdict === "serve" && reason !== "") return `a serve with the reason ${JSON.stringify(reason)}`;
  if (s.resetsAt !== undefined && Number.isNaN(s.resetsAt.getTime())) return "a reset at no valid time";
  if (s.resetsAt !== undefined && s.resetsAt.getTime() < 0) return `resets at ${s.resetsAt.toISOString()}, before 1970`;
  if (s.allowanceMicros !== undefined && s.allowanceMicros < 0n) return `a negative allowance, ${s.allowanceMicros}`;
  if (s.unpaidSince !== undefined && !(s.reclaimAt !== undefined && s.reclaimAt >= s.unpaidSince)) return "unpaid, with no later time its data may be erased from";
  if (s.payer !== undefined && s.payer.recurringMicros < 0n) return `a negative recurring cost, ${s.payer.recurringMicros}`;
  if (s.payer !== undefined && s.payer.runwaySecs < 0n) return `a negative runway, ${s.payer.runwaySecs}`;
  return undefined;
}

// standingOf is the layout's GetStanding answer, checked: a resets_at of 0
// and an empty reason are none, an unpaid_since of 0 a paid account, an unset
// allowance_micros no budget, an unset payer no payer's figures.
export function standingOf(r: GetStandingResponse): Standing {
  const s: Standing = { accountId: r.accountId, principalId: r.principalId, keyId: r.keyId, verdict: r.verdict as Standing["verdict"], emailBound: r.emailBound };
  if (r.reason !== "") s.reason = r.reason;
  if (r.resetsAt !== 0n) s.resetsAt = new Date(Number(r.resetsAt) * 1000);
  if (r.unpaidSince !== 0n) {
    s.unpaidSince = new Date(Number(r.unpaidSince) * 1000);
    s.reclaimAt = new Date(Number(r.reclaimAt) * 1000);
  }
  if (r.allowanceMicros !== undefined) s.allowanceMicros = r.allowanceMicros;
  if (r.payer !== undefined) {
    const { payerId, liveMicros, recurringMicros, runwaySecs, lasts } = r.payer;
    s.payer = { payerId, liveMicros, recurringMicros, runwaySecs, lasts };
  }
  return checkStanding(s);
}

// pricesOf is the layout's GetPrices answer.
export function pricesOf(r: GetPricesResponse): Prices {
  return { storageMicrosPerTiBHour: r.storageMicrosPerTibHour, hotMicrosPerGiB: r.hotMicrosPerGib, replicas: r.replicas };
}
