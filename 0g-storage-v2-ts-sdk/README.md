# @0glabs/0g-storage-v2-ts-sdk

The 0G Storage v2 client for Node.js: upload, download, file status, delete,
listing, objects bigger than one file and balance. It speaks the same
protocol as the Go client in `0g-storage-client`, and reaches the testnet by
default, directly or through a relayer.

Node.js 22.12 or later. Browsers are not supported: they cannot present the
TLS client certificate the storage nodes expect. A web page, or a program in
any language, uses the relayer's HTTP API instead: see
[From a browser: the relayer's HTTP API](#from-a-browser-the-relayers-http-api).

## Install

```sh
npm install @0glabs/0g-storage-v2-ts-sdk@0.3.1
```

## Quick start

```ts
import { createInterface } from "node:readline/promises";
import { StorageClient, registerKey } from "@0glabs/0g-storage-v2-ts-sdk";

// Once: register a new storage key of your account, saved at keyFile.
const keyFile = "user.key";
const rl = createInterface({ input: process.stdin, output: process.stdout });
await registerKey({ email: "ada@example.com", code: (address) => rl.question(`the code mailed to ${address}: `) }, { keyFile });
rl.close();

// userKey is the key file, or the key itself in hex.
const client = await StorageClient.connect({ userKey: keyFile });

// The key's standing: its account serving or stopped, and what its budgets leave.
console.log(await client.balance()); // { accountId, principalId, keyId, verdict: "serve", allowanceMicros, ... }

// Upload a file: a path, a Uint8Array, an open FileHandle or a Readable.
const { fileId, dataHash, dedup } = await client.upload("photo.jpg", {
  onProgress: (p) => console.log(`${p.chunksDone}/${p.chunks}`),
});

// Anyone can download by data hash, and check a file's status.
await client.download(dataHash, "photo-copy.jpg");
console.log(await client.fileStatus(dataHash)); // { status: "AVAILABLE", size, chunks, fileIds, dataHash }

// List your account's files, newest first, a page at a time.
const { files, next } = await client.listFiles({ limit: 10 }); // [{ fileId, dataHash, size, availableAt }]

// Delete your file: it stops being billed and is erased from the nodes.
console.log(await client.delete(dataHash)); // { fileId, deletedAt, deletedNow, erasing }

await client.close();
```

- **On the testnet, register first, alone.** An upload is refused
  `no_funds` until 0G has funded the account: run the registration once,
  send your 0G contact the `accountId` it answers (`balance()` shows it
  too), and once funded run the rest without it. `registerKey` refuses a
  `keyFile` that exists.
- **Uploading the same content again** is a dedup: nothing is written, and the
  same file id comes back.
- **A failed upload resumes** when you run it again: only the chunks not yet
  stored are written.
- **A download to a path** goes to a temporary file beside it, renamed once
  every chunk is verified. A download to a `Writable` writes in order and
  leaves the stream open.
- **Every chunk is checked** against its hash on arrival. A node serving other
  bytes is passed over. Through a relayer, which checks each chunk itself,
  the whole file is checked against its data hash once it has arrived: a
  download to a `Writable` that fails may have written bytes first, so
  discard what it wrote.
- **`fileStatus({ fileId })`** looks a file up by id, which also shows an
  upload still `PENDING`.
- **`balance()`** is the standing of the `userKey`'s account, signed with
  the key: through the relayer, or else the layout's over the connection
  the key binds. It holds the account, principal and key the key resolves
  to; `verdict`, `serve`, or `stop` with a `reason` and, when the stop lifts
  by itself, `resetsAt`; `allowanceMicros`, the remainder of the key's
  bounds (the sponsorship's cap, when a sponsor pays, and the key's, its
  principal's and the account's budgets) in micro-USD, never the account's
  balance, and absent when no cap or budget is set; `payer`, for an owner
  of an account that pays for itself alone, the account's figures in
  micro-USD (`payerId`; `liveMicros`, its live balance, below 0 in debt;
  `recurringMicros`, the daily cost of what it keeps; `runwaySecs`, how
  long the balance lasts at that cost, as the layout reckons it; `lasts`,
  true while nothing recurs and the balance is positive), absent for anyone
  else;
  `prices`, the prices in effect (`storageMicrosPerTiBHour` per copy,
  `replicas`, `hotMicrosPerGiB`), from the relayer or the layout, whichever
  answered the standing; and
  `topUp`, for an account stopped for `no_funds`, the console where
  top-ups will be managed, not live yet: on the testnet, 0G funds the
  account.
- **`listFiles({ limit, before })`** lists the available files of the key's
  account, whichever of its keys uploaded them, newest first: at most
  `limit` (1 to 1000, 100 by default), below `before`, the previous page's
  `next`, which is absent on the last page. It needs `userKey`, which signs
  the relayer's request or binds the layout connection. Pending uploads and
  deleted files are left out.
- **Cancellation:** `upload`, `download`, `uploadObject`, `downloadObject`,
  `listFiles` and `balance` take a `signal` (an `AbortSignal`),
  and `close()` ends whatever is still running.

## Register a key

A `userKey` is a storage key of an account at the 0G account service: what
it uploads is that account's, and the account pays for it in USD.
`registerKey(signIn, options)` makes a new key, saves it at `keyFile` and
registers its address; the key never leaves your process. It signs in one
of three ways:

```ts
await registerKey({ email: "ada@example.com", code: (address) => askTheUser(address) }, { keyFile: "user.key" });
await registerKey({ walletKey: "wallet.key" }, { keyFile: "user.key" }); // the wallet's hex key, or a file holding it
const mgmtKey = process.env.MGMT_KEY;
if (!mgmtKey) throw new Error("set MGMT_KEY to a management key");
await registerKey({ mgmtKey }, { account: "0193a8f0-…", principal: "0193a8f0-…", keyFile: "user.key" });
// { key, address, keyId, accountId, principalId }
```

- **`email`**: the account service mails a code; `code` is asked for it,
  with the address, once it is mailed.
- **`walletKey`**: a sign-in message signed by the wallet, naming `console`'s
  host and `chainId`.
- **`mgmtKey`**: a management key, `mk-…`, holding `keys:create`, made at
  the account service ([below](#a-backends-key-an-org-and-a-service-principal)),
  for a script or an org's service principal. It signs no
  one in, so `account` and `principal` are required.

| Option | Default | |
|---|---|---|
| `accountService` | the testnet's | The 0G account service: `https://host[:port]`, or `http://` for a loopback host. |
| `console` | the testnet's | The 0G account console; a wallet sign-in names its host. |
| `chainId` | `16602` | The chain id a wallet sign-in names. |
| `account`, `principal` | your personal account, your own principal | Another account you belong to (an org's), and another principal in it, as your role allows. Required with `mgmtKey`. |
| `name` | `0g-storage-v2-ts-sdk` | The key's name, as the account service lists it. |
| `keyFile` | none | Where the new key is saved, `0600`, before it is registered: a path that must not exist yet. Required, but with `walletAsKey`. |
| `walletAsKey` | `false` | With `walletKey`, in place of `keyFile`: register the wallet itself as the storage key. It emits a warning, which holds: anyone holding the wallet can then use and spend the account, and removing the wallet from your user revokes the key. |
| `signal` | none | An `AbortSignal` that cancels the registration. |
| `timeoutMs` | `30000` | The time each call to the account service is given. |
| `attempts` | `3` | How many times a call is sent while the account service does not answer, answers `429` or `5xx`, or is still busy with the same request; sign-ins are sent once. |
| `backoffMs` | `500` | The pause between attempts. |

A refusal is an `AccountServiceError` with the service's `status` and
`reason`, and removes `keyFile`. One with `outcomeUnknown` keeps it: the key
may be registered all the same, which `balance()` with it tells. On the
testnet, 0G funds the account: send your 0G contact the `accountId`
`registerKey` answers. There is no self-serve top-up yet. It needs an email
bound before it holds data.

### A backend's key: an org and a service principal

A backend's key is best a key of an org's service principal: the org owns
the data and pays for it, and no person's account does. Orgs, service
principals and management keys are made through the account service's JSON
API over HTTPS, at `https://galileo-account-server.0g.ai` on the testnet
(`TESTNET.accountService`); there is no console yet. Sign in by email,
then send the session on every call as `Authorization: Bearer <session>`.
Errors are `{"error": {"code", "message"}}`.

```bash
AS="https://galileo-account-server.0g.ai"   # the testnet's, TESTNET.accountService
curl -s -X POST $AS/v1/auth/email/start -d '{"address": "ada@example.com"}'
S=$(curl -s -X POST $AS/v1/auth/email/verify -d '{"address": "ada@example.com", "code": "<the mailed code>"}' | jq -r .session)
ORG=$(curl -s -X POST $AS/v1/orgs -H "Authorization: Bearer $S" -d '{"name": "my-app"}' | jq -r .id)
SVC=$(curl -s -X POST $AS/v1/accounts/$ORG/services -H "Authorization: Bearer $S" -d '{"name": "backend"}' | jq -r .id)
(umask 077; curl -s -X POST $AS/v1/accounts/$ORG/keys -H "Authorization: Bearer $S" \
  -d "{\"type\": \"bearer\", \"principal_id\": \"$SVC\", \"scopes\": [\"keys:create\"]}" | jq -r .token > mgmt.key)
```

You own the org you make; signed in by email, it has the email it needs.
The management key is shown this once, and `mgmt.key` holds it: pass it as
`mgmtKey`, with `account` the org's id and `principal` the service's. Or
skip the management key: as the org's owner, `registerKey({ email, code },
{ account, principal, keyFile })` registers the key for the service
principal directly. On the testnet, send your 0G contact the org's id to
have it funded. The account service's other routes, for members, budgets,
limits and sponsorships, are not published yet: ask your 0G contact for the
ones you need.

## Objects bigger than one file

```ts
// Anything up to 40 TiB: a path, a Uint8Array, an open FileHandle or a Readable.
const { objectId, size, pieces } = await client.uploadObject("disk.img");
await client.downloadObject(objectId, "disk-copy.img");
console.log(await client.deleteObject(objectId)); // { list: { fileId, deletedAt, deletedNow, erasing }, pieces: [...] }
```

A file is at most the layout's largest file, 10 GiB by default. An object is
stored as ordinary files: its pieces, 4 GiB each on the testnet, and one
more, its piece list, which names them; the list's data hash is the
`objectId`, by which the object is downloaded and deleted. Each piece is
uploaded, billed and deleted as any file is, directly or through a relayer.

- **A failed `uploadObject` resumes** when you run it again: the list and the
  pieces already stored are a dedup, nothing written. A source that changed
  since it was hashed fails naming the piece, before that piece is sent.
- **`downloadObject`** reads whole objects, as `download` reads whole files,
  to a path or a `Writable`. Until every piece is stored, it fails naming the
  first piece missing: run the upload again.
- **`deleteObject`** deletes every piece, then the list. One that fails part
  way leaves the list: run it again to finish.
- **`pieceSize`**, an option of `uploadObject`, cuts smaller pieces, the
  chunk size times a power of two: for tests.

## Through a relayer

On the testnet the client goes through the testnet's relayer,
`https://galileo-storage-v2-relayer.0g.ai`, by default. `relayer` names
another, and `relayer: ""` takes the direct path. With `layout` given at
all, even the testnet's, the client goes direct unless `relayer` names a
relayer.

```ts
const client = await StorageClient.connect({ userKey: process.env.USER_KEY });               // through the testnet's relayer
const direct = await StorageClient.connect({ userKey: process.env.USER_KEY, relayer: "" });  // direct
```

A direct upload sends every chunk to each of its replicas, five times on the
testnet, four chunks at once. Through a relayer it sends each byte once, over HTTPS, and the
relayer writes the replicas: parts of 64 MiB, three at once, resumed where
they stopped. `download` and `downloadObject` read through it as it streams
the file, resuming where a stream was cut and checking the whole against its
data hash; `delete`, `listFiles`, and an object's uploads and deletes go
through it too. `fileStatus` stays direct.

### Hot downloads

```ts
await client.download(dataHash, "photo.jpg", { hot: true });
await client.downloadObject(objectId, "disk.img", { hot: true });
```

`hot: true` reads from hot nodes, caches run by storage providers, through
the relayer: fast, and billed to your key's account per GiB served, at
the network's hot price. It needs `userKey`,
which signs a request for each file, an object's pieces included; the
relayer answers a ticket for the hot node to read it from. A node that
fails or stalls is left for the next, and the download carries on from the
byte it reached, trying at most three. The whole file is checked against
its data hash, as any download is.

A hot download is refused while your account's verdict stops it (no
funds, a budget spent, …): an `InsufficientBalanceError`. With no hot node
to serve it, it is a `RefusedError` with `reason` `NO_HOT_NODE`. Either way the message says
so, and the download never falls back on its own: without `hot`, the
relayer serves the same file free, at its capped rate.

The relayer never holds your key: every upload and delete is signed with it,
under the chain id and StoragePayouts the client is configured with (never
the relayer's word), and your key's account pays, as for a direct upload. A relayer
whose `/v1/info` names another chain or StoragePayouts is refused with a
`UsageError` naming both, before anything is signed. `http://` is accepted for a loopback
relayer only.

## Options

`StorageClient.connect` takes:

| Option | Default | |
|---|---|---|
| `userKey` | none | Hex private key, or a path to a file holding it. Needed by `upload`, `delete`, `listFiles`, `balance()` and hot downloads. |
| `layout` | the testnet's | The layout service: `host`, `host:port`, `https://host` or `https://host:port`. |
| `serviceAddress` | the testnet's | The layout service's on-chain identity, which its certificate must be bound to. |
| `chainId` | `16602` | The chain's id, which a relayed request is signed under. |
| `storagePayouts` | the testnet's | The StoragePayouts contract, which a relayed request is signed under. |
| `relayer` | the testnet's, while `layout` is unset | A relayer's URL: uploads, downloads, deletes and listings then go through it. Empty: the direct path. |
| `insecureTransport` | `false` | Plaintext, unverified connections, for local development only. |
| `rpcTimeoutMs` | `5000` | The time a node call is given, before its payload's transfer time. |
| `minTransferRate` | `65536` | The slowest link, in bytes per second, a node call is given time for. |
| `unreachableCooldownMs` | `30000` | How long a node a read could not reach is asked last. |
| `console` | the testnet's, while `layout` is unset | The 0G account console, which `balance()` names as `topUp` for an account stopped for `no_funds`. |

## Errors

Every error the SDK throws is a `StorageError`, carrying the gRPC `code` of
the call it came from, if any:

| Error | When |
|---|---|
| `UsageError` | A bad argument or a missing option; nothing was sent. |
| `InsufficientBalanceError` | A `RefusedError` for the account's verdict (`accountReason` `no_funds`, `account_budget`, `principal_budget`, `key_budget`, `sponsor_ending`, `sponsor_cap`, `pay_conflict` or `closed`) or its `runway`: a stop lifts by itself at `resetsAt`, or as [The account](#the-account)'s table says; `consoleUrl` is where an owner will manage it, not live yet. |
| `RefusedError` | The layout, a node or a hot node refused, with its `reason` (`NO_HOT_NODE` when no hot node can serve a file, `ACCOUNT` for an account refusal, with its `accountReason`, `resetsAt` and `consoleUrl`, as for `email_required` or a `key_unknown` key) and `retry` flag. |
| `AccountServiceError` | From `registerKey`: the account service refused, or did not answer, with its `status`, `reason` and `outcomeUnknown`. |
| `NoSuchFileError` | No such file, or none of yours to delete; an object piece not stored. |
| `NotAnObjectError` | An `objectId` naming a file that is not a piece list. |
| `NotAvailableError` | The upload was written but not yet verified on every replica; run it again to resume. A `hashMismatch` among its `failures` is final: a replica holds other bytes, so delete the file and upload it again. |
| `ChunkUnavailableError` | No replica served a chunk; `causes` holds a `MissingChunkError` where data is lost. |
| `IntegrityError` | Data did not match its hash where no other copy could stand in. |

An account whose data is being erased (`accountReason` `erasing`) is a
`RefusedError` with `retry` set, never an `InsufficientBalanceError`: try
again once the erasure is done.

A layout or node that is restarting or reconfiguring is waited out (up to a
minute for the layout), as the Go client does. A relayer's refusals are
thrown as the same classes, and a busy or restarting relayer is waited out
the same way.

## From a browser: the relayer's HTTP API

A web page (a drive app, say) uploads, downloads, lists and deletes files
over the relayer's HTTP API, `https://galileo-storage-v2-relayer.0g.ai` on
the testnet. It answers CORS for any origin and uses no cookies: uploads,
deletes, listings, the standing and hot tickets are signed by the user, in
the request's headers; downloads are open. The examples below are plain JavaScript for a browser, with
[ethers](https://docs.ethers.org/v6/) for signing.

### The account

Every upload and delete is signed with an Ethereum key, a storage key of
an account at the 0G account service; the file is that account's, and the
account pays for it, as with the SDK. The page cannot register the key:
each user's key is registered once by `registerKey` in Node.js
([Register a key](#register-a-key)); there is no console yet.
Two choices:

- **A key the page holds** (`new ethers.Wallet(key)`), so nothing prompts:
  a key registered for the page, which the account service revokes
  (`DELETE /v1/keys/{id}`).
- **The user's wallet** (`await new ethers.BrowserProvider(window.ethereum).getSigner()`),
  once registered as a storage key itself (`walletAsKey`, with its
  warning). The wallet shows the data hash and size it signs: one prompt
  per upload, again every 15 minutes of a long one, and one per delete.

On the testnet, 0G funds the account ([Register a key](#register-a-key)); it needs an email bound
before it holds data. `GET /v1/standing`, signed with
a `Standing` statement, answers the key's standing: `{accountId,
principalId, keyId, verdict, reason, resetsAt, allowanceMicros, payer}`,
`allowanceMicros` the remainder of the key's bounds (the sponsorship's cap
and the key's, its principal's and the account's budgets), absent when no cap
or budget is set; `payer`, `{payerId, liveMicros, recurringMicros,
runwaySecs, lasts}`, the paying account's figures, set only for the owner of
an account that pays for itself. `GET /v1/prices`, unsigned, answers the
prices in effect: `{storageMicrosPerTibHour, hotMicrosPerGib, replicas}`,
storage per TiB-hour for each of the `replicas` copies and hot downloads per
GiB, in micro-USD; until a price is recorded it answers `503` with
`accountReason` `no_price`, `retry` true and a `Retry-After`.

A request the account refuses answers `reason` `ACCOUNT`, with
`accountReason`, `resetsAt` when the stop lifts by itself, and `consoleUrl`,
the console where an owner will manage these, not live yet: on the testnet,
0G funds the account, and the rest is done at the account service. Its
status says what to do:

| Status | `accountReason` | |
|---|---|---|
| `402` | `no_funds`, `runway`, `account_budget`, `principal_budget`, `key_budget`, `sponsor_ending`, `sponsor_cap`, `pay_conflict`, `closed` | The account's verdict stops new usage, or it does not cover the runway of what it would hold. `no_funds`, `runway`: the account is funded (on the testnet, through 0G). `account_budget`, `principal_budget`: an owner or billing manager raises it; `key_budget`: the key's own principal, an owner or admin raises it; or wait for `resetsAt`. `sponsor_cap`: wait for `resetsAt`, or the sponsor raises its cap. `sponsor_ending`: funding lifts nothing while the sponsorship hands back; the account's owner or billing manager leaves it at the account service (`POST /v1/sponsorships/{id}/leave`, with the sponsorship's id: the received one, the account as its `beneficiary_id`, that `GET /v1/accounts/{account id}/sponsorships` lists), and the account's own balance then serves. `pay_conflict`: ask 0G. `closed`: use another account. |
| `403` | `email_required`, `key_not_storage`, `account_inactive`, `limit_<name>` | `email_required`: an owner or billing manager binds an email login, from their own session: `POST /v1/me/logins/email/start` with `{"address"}` mails a code, then `POST /v1/me/logins` with `{"kind": "email", "address", "code"}`. A user `registerKey({ walletKey })` made gets that session by a wallet sign-in, since an email sign-in with a new address is a new user: `POST /v1/auth/wallet/nonce`, then `POST /v1/auth/wallet/verify` with `{"message", "signature"}`, the EIP-4361 message naming `console`'s host, as `registerKey` signs it. `key_not_storage`: register a storage key. `account_inactive`: the account or principal is not active; an owner or admin acts, or use another account. `limit_<name>`: the flag `<name>` (`upload`, `delete`, `hot` or `kv`) is off for the account, the principal or the key; an owner or admin turns it on at the account service. |
| `401` | `key_unknown`, `key_revoked` | The account service does not know the key, or it is revoked or expired: register another. |
| `429` | `limit_hot_tickets_per_minute` | The hot tickets' rate: try again shortly. |
| `503` | `account_unavailable`, `lookup_rate`, `no_price`, `contention`, `erasing` | Clears by itself: try again shortly. |

### Signing

A request that changes state carries a signed statement, EIP-712 typed data:

```js
const RELAYER = "https://galileo-storage-v2-relayer.0g.ai";

// The deployment's StoragePayouts, which GET /v1/info names.
const STORAGE_PAYOUTS = "0x…";

// The signing domain: GET /v1/info names the relayer's, which must be this
// one, or a statement recovers to an address the account service does not
// know.
const DOMAIN = { name: "0G Storage", version: "1", chainId: 16602, verifyingContract: STORAGE_PAYOUTS };
const TYPES = {
  Upload: [{ name: "dataHash", type: "bytes32" }, { name: "fileSize", type: "uint64" }, { name: "signedAt", type: "uint64" }],
  Delete: [{ name: "dataHash", type: "bytes32" }, { name: "signedAt", type: "uint64" }],
  HotDownload: [{ name: "dataHash", type: "bytes32" }, { name: "signedAt", type: "uint64" }],
  Standing: [{ name: "signedAt", type: "uint64" }],
  List: [{ name: "signedAt", type: "uint64" }],
};

// signed signs a statement with an ethers Signer and answers the headers
// that carry it. signedAt is unix seconds.
async function signed(signer, kind, value) {
  const signedAt = Math.floor(Date.now() / 1000);
  const sig = await signer.signTypedData(DOMAIN, { [kind]: TYPES[kind] }, { ...value, signedAt });
  // R ‖ S ‖ V with V 0 or 1: a wallet's V is 27 or 28.
  const v = parseInt(sig.slice(130), 16) % 27;
  return { "X-0G-Signature": sig.slice(0, 130) + v.toString(16).padStart(2, "0"), "X-0G-Signed-At": String(signedAt) };
}
```

- A statement is accepted within 15 minutes of `signedAt`, either side, on
  the relayer's clock. One `Upload` statement covers every request of its
  upload, so sign once and reuse the headers; sign again after 15 minutes.
- A `List` or `Standing` statement serves for 15 minutes too: reuse its
  headers for every listing or standing in that time, and the wallet prompts
  once instead of each time. Whoever holds those headers can list the
  account's files, or read its standing, for as long: keep them to the page.
- An `AUTHORIZATION_EXPIRED` refusal means the page's clock is off: sign
  with the time in the relayer's `Date` header.
- To check an implementation: under chain id 16602 and the test vectors'
  `verifyingContract`, `0x8A3366F6E2F44DaDa740Ea725C24F11a180CCEcD`, the
  test key
  `0x4c0883a69102937d6231471b5dbb6204fe5129617082792ae468d01a3f362318`
  (address `0x2c7536E3605D9C16a7a3D7b1898e529396a65c23`) signs `Upload`
  `{dataHash: 0x9f2c5e1a7b3d4c6e8f0a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60, fileSize: 10737418240, signedAt: 1762000000}`
  as digest `0xb71a3b531d68e64158b30100ab5b6f37d38fafef6602619365461fbeae055fd3`
  and signature
  `0x273f074fbe5d3e1b866ed886261aec85bbe7fbb7f4a83a5de346f08c964c5632074a5ee03452828256d58e7ab85f6e33e91514f96185c1f47553d808ff9a319200`.

### The data hash

A file is named by its data hash, a Merkle root over its chunks (1 MiB on
the testnet, `chunkSize` in `GET /v1/info`):

```js
// leaf = SHA-256(0x00 ‖ chunk), node = SHA-256(0x01 ‖ left ‖ right), the
// root an RFC 6962 Merkle tree hash (32 zero bytes for an empty file), and
// dataHash = SHA-256(0x02 ‖ u64be(chunkSize) ‖ u64be(fileSize) ‖ root).
const sha256 = async (...parts) => new Uint8Array(await crypto.subtle.digest("SHA-256", await new Blob(parts).arrayBuffer()));
const hex = (b) => Array.from(b, (x) => x.toString(16).padStart(2, "0")).join("");

async function merkleRoot(leaves) {
  if (leaves.length === 0) return new Uint8Array(32);
  if (leaves.length === 1) return leaves[0];
  let k = 1;
  while (k * 2 < leaves.length) k *= 2; // split at the largest power of two below the count
  return sha256(Uint8Array.of(1), await merkleRoot(leaves.slice(0, k)), await merkleRoot(leaves.slice(k)));
}

// hashFile answers a Blob's (a File's) data hash, 64 hex digits, and the
// hash of each chunk, its leaves.
async function hashFile(file, chunkSize) {
  const leaves = [];
  for (let at = 0; at < file.size; at += chunkSize) leaves.push(await sha256(Uint8Array.of(0), file.slice(at, at + chunkSize)));
  const sizes = new DataView(new ArrayBuffer(16));
  sizes.setBigUint64(0, BigInt(chunkSize));
  sizes.setBigUint64(8, BigInt(file.size));
  return { dataHash: hex(await sha256(Uint8Array.of(2), sizes, await merkleRoot(leaves))), leaves };
}
```

At 1 MiB chunks: the 5 bytes `hello` hash to
`6c62eba29a666677aa93b608a4363bab04951d281e1906d6246049a7dc2b8501`, and 2.5 MiB of zero bytes (three chunks) to
`76bdbfa9f0f3005c7a976203622a3c2f3237f1ecb8db0f6f5497abfcbad3fdca`.

### Upload

```js
// call makes one request and answers its JSON. A refusal is thrown with
// its status and JSON body: {code, reason, message, retry, ...}.
async function call(method, path, { headers = {}, body } = {}) {
  const res = await fetch(RELAYER + path, { method, headers, body });
  const answer = await res.json();
  if (!res.ok) throw Object.assign(new Error(answer.message), { status: res.status, ...answer });
  return answer;
}

const base64 = (b) => {
  let s = "";
  for (const x of b) s += String.fromCharCode(x);
  return btoa(s);
};

// upload stores a Blob (a File) for signer's account and answers its data hash.
async function upload(signer, file) {
  const info = await call("GET", "/v1/info"); // {chunkSize, maxFileSize, maxPartBytes, domain, ...}
  const { dataHash, leaves } = await hashFile(file, info.chunkSize);
  const auth = await signed(signer, "Upload", { dataHash: "0x" + dataHash, fileSize: file.size });
  const json = { ...auth, "Content-Type": "application/json" };
  const chunkHashes = base64(new Uint8Array(await new Blob(leaves).arrayBuffer()));

  // Begin: reserves the file, or resumes it, or finds the content stored.
  const begun = await call("POST", "/v1/uploads", { headers: json, body: JSON.stringify({ fileSize: file.size, dataHash, chunkHashes }) });
  if (begun.dedup) return dataHash; // stored already: nothing to send

  // Send the missing chunks, [from, to) ranges, in parts of whole chunks.
  const moved = [];
  const partChunks = Math.min(16, info.maxPartBytes / info.chunkSize);
  for (const [from, to] of begun.missing) {
    for (let i = from; i < to; i += partChunks) {
      const end = Math.min(to, i + partChunks);
      const part = await call("PUT", `/v1/uploads/${begun.fileId}/chunks/${i}`, {
        headers: { ...auth, "X-0G-Capability": begun.capability, "Content-Type": "application/octet-stream" },
        body: file.slice(i * info.chunkSize, end * info.chunkSize),
      });
      moved.push(...part.moved); // [[chunk, "position"], ...]: chunks written elsewhere
    }
  }

  // Complete: the file is available once every replica holds every chunk.
  await call("POST", `/v1/uploads/${begun.fileId}/complete`, { headers: json, body: JSON.stringify({ moved }) });
  return dataHash;
}
```

The relayer writes each chunk to every replica; the page sends each byte
once. File ids and positions are decimal strings. To go faster, send up to
8 parts at once; a part is at most `maxPartBytes`. When something fails:

- **A part refused with `retry: true`** (429, 503, or the connection
  dropped): wait its `Retry-After`, then send again the chunks not in its
  answer's `stored`, keeping its `moved`.
- **A part refused `409 CAPABILITY_STALE` or `NOT_PENDING`:** begin again,
  with `resume: true` and the `moved` list so far, and send the new
  `missing`.
- **Complete refused `409 INCOMPLETE`:** send its `missing` chunks and
  complete again. `503 PROBE_UNREACHABLE`: complete again later.
  `409 HASH_MISMATCH` is final: delete the file and upload it again.
- **The page closed mid-upload:** upload again, with `resume: true` in the
  begin: only the chunks not yet stored are sent.
- **An upload running for hours:** begin again every 12 hours, or its
  pending file is reclaimed after 24 hours without one.
- **`ACCOUNT`:** the account refused: its status and `accountReason` say
  why and what to do ([The account](#the-account)).

### Download

Anyone reads a file by its data hash, at a plain URL that `<img>`,
`<video>` and links can use too:

```js
const url = `${RELAYER}/v1/files/${dataHash}`;
const blob = await (await fetch(url)).blob();
```

- The relayer checks every chunk against the file's chunk hashes before it
  sends it. A page that wants its own proof hashes the bytes with
  `hashFile` and compares.
- It serves one byte range (`Range: bytes=N-`) and sends
  `ETag: "<dataHash>"`: resume a cut download with `Range` and
  `If-Match`.
- `GET /v1/files/{dataHash}/info` answers
  `{fileSize, chunkSize, chunks, fileIds}`; 404 until the file is
  available.
- `GET /v1/objects/{objectId}` reads an object uploaded by `uploadObject`.
- Free downloads are capped per client address: 2 at once, 5 MiB a
  second, and 20 GiB a day, past which they are refused `429` until
  00:00 UTC. A hot download ([below](#hot-downloads-1)) is paid for: its
  ticket allows twice its file's bytes, and a ticket spent once it brought
  bytes is asked for again from the same node; a hot node serves one
  account at most 8 streams at once.

### Hot downloads

A hot download is read from a hot node, fast, and billed per GiB to the
signer's account. The page asks the relayer for a ticket, signed as a
`HotDownload`, and drops the ticket's URL into an element or `fetch`; the
node serves `Range` and `If-Match` as the relayer does, with the same
`ETag`.

```js
// hotTicket asks for a ticket to read a file from a hot node, avoiding the
// providers whose nodes failed. It answers {url, ticket, providerId,
// fileSize, maxBytes, chunkSize, expiresAt}, expiresAt in unix seconds and
// maxBytes the bytes the ticket allows read, over every stream on it.
async function hotTicket(signer, dataHash, avoid = []) {
  const auth = await signed(signer, "HotDownload", { dataHash: "0x" + dataHash });
  return call("POST", `/v1/hot/${dataHash}`, { headers: { ...auth, "Content-Type": "application/json" }, body: JSON.stringify({ avoid }) });
}

const video = document.querySelector("video");
let ticket = await hotTicket(signer, dataHash);
video.src = ticket.url;

// An element cannot ask for a new ticket itself. The element fails when
// playback outlives the ticket (an hour), spends its maxBytes (twice the
// file: a replayed or looping video does), or its node dies. Ask for a new
// ticket and set src again at the same position: for the same node once
// this ticket brought bytes or expired, as a spent or expired ticket is no
// node's failure; otherwise avoiding the node that failed. Stop once three
// tickets have been used since playback last moved on (the one it moved on
// with included), so an error that recurs at the same frame does not buy
// tickets forever.
let brought = false; // whether this ticket's node sent any of the file
let from = 0; // the position this ticket's playback started at
let tries = 1; // tickets since playback last moved on, this one included
video.addEventListener("loadeddata", () => { brought = true; });
video.addEventListener("timeupdate", () => { if (video.currentTime > from) tries = 1; });
video.addEventListener("error", async () => {
  if (++tries > 3) return; // three tickets since playback moved on: offer the free URL
  const at = video.currentTime;
  const renew = brought || Date.now() / 1000 >= ticket.expiresAt;
  ticket = await hotTicket(signer, dataHash, renew ? [] : [ticket.providerId]);
  brought = false;
  from = at;
  video.src = ticket.url;
  video.currentTime = at;
  await video.play();
});
```

- **`<img src>` and links** take a ticket's URL the same way.
- **A ticket is a bearer token:** anyone with its URL reads the file, billed
  to the signer's account, until it expires. Keep it to the page.
- **`ACCOUNT`** refuses the ticket: the account's verdict stops new usage
  (`402`), or another of its reasons ([The account](#the-account)). Act as
  that table says, or read the free URL instead.
- **`503 NO_HOT_NODE`** means no hot node can serve the file now: read the
  free URL, or try later.
- **A node refusing a ticket** answers `401 TICKET_INVALID` or
  `TICKET_EXPIRED`, a ticket whose bytes are spent `416 TICKET_EXHAUSTED`,
  a node at capacity `503 AT_CAPACITY`, and a node already serving the
  account 8 streams `429 RATE_LIMITED`: ask for a new ticket. The SDK does
  so itself, on up to 3 nodes, so more than 8 concurrent hot reads per node
  fail once every node is full; a ticket expired or spent once it brought
  bytes it renews for the same node.

### List and delete

```js
// The signer's account's files, newest first: at most limit (1 to 1000),
// below before, the previous page's next, which is absent on the last page.
const { files, next } = await call("GET", "/v1/files?limit=100", { headers: await signed(signer, "List", {}) });
// files: [{ fileId, dataHash, fileSize, availableAt }], availableAt in unix seconds

// Delete a file of the signer's account: it stops being billed and is erased.
const deleted = await call("DELETE", `/v1/files/${dataHash}`, { headers: await signed(signer, "Delete", { dataHash: "0x" + dataHash }) });
// { fileId, deletedAt, deletedNow, erasing }
```

### Things to know

- **Files are public:** anyone with a data hash reads the file. Encrypt
  in the page what must stay private.
- **Files have no names:** the network stores bytes by data hash. Keep
  names and folders in your app, for example in a manifest file the app
  uploads and finds again as the newest file of the account it lists.
- **The same bytes are one file:** uploading them again answers `dedup`.
- **Refusals** are JSON, `{code, reason, message, retry}`, with `stored`
  and `moved` on a part that ended early and `missing` on `INCOMPLETE`.
  `retry: true` means the same request may pass later. Behind the load
  balancer, a 502, 503 or 504 that is not JSON may pass later too.
- **Limits per client address:** 50 requests a second, 5 begins a second,
  2 hot tickets a second, and the free downloads' caps above; 8 parts at
  once, 10 upload begins and 10 hot tickets a second per signing key.

## Development

```sh
npm run gen        # regenerate src/gen from 0g-storage-common/proto
npm run typecheck
npm run lint
npm test           # unit tests
npm run test:e2e   # needs the private development cluster: not in the public SDK repository
```

The unit tests read the vectors in `0g-storage-common` that the Go and Rust
tests share. The e2e suite starts the development cluster of the private
source repository, so the public copy has neither the suite nor the cluster.
