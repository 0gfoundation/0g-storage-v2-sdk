# @0glabs/0g-storage-v2-ts-sdk

The 0G Storage v2 client for Node.js: upload, download, file status, delete,
listing, sharing and publishing, objects bigger than one file and balance;
and a client of a KV node ([KV](#kv)). It speaks the same protocol as the
Go client in `0g-storage-client`, and reaches the testnet by default,
directly or through a relayer.

Node.js 22.12 or later. Browsers are not supported: they cannot present the
TLS client certificate the storage nodes expect. A web page, or a program in
any language, uses the relayer's HTTP API instead: see
[From a browser: the relayer's HTTP API](#from-a-browser-the-relayers-http-api).

## Install

```sh
npm install @0glabs/0g-storage-v2-ts-sdk@0.7.0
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

// Download a file of your key's account by data hash, and check its status
// (fileStatus answers your account's own files, and needs userKey).
await client.download(dataHash, "photo-copy.jpg");
console.log(await client.fileStatus(dataHash)); // { status: "AVAILABLE", size, chunks, fileIds, dataHash }

// List your account's files, newest first, a page at a time.
const { files, next } = await client.listFiles({ limit: 10 }); // [{ fileId, dataHash, size, availableAt, public, object }]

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
- **Every download is checked.** The hot node serving it checks each chunk
  against its hash, and the client checks the whole file against its data
  hash as it arrives: a download to a `Writable` that fails may have written
  bytes first, so discard what it wrote.
- **`fileStatus({ fileId })`** looks one of your account's files up by id (it
  needs `userKey`), which also shows an upload still `PENDING`, and when the
  upload began and finished:
  `submittedAt` and `availableAt` (absent while `PENDING`).
- **`balance()`** is the standing of the `userKey`'s account, signed with
  the key: through the relayer, or else the layout's over the connection
  the key binds. It holds the account, principal and key the key resolves
  to; `verdict`, `serve`, or `stop` with a `reason` and, when the stop lifts
  by itself, `resetsAt`; `allowanceMicros`, the remainder of the key's
  bounds (the sponsorship's cap, when a sponsor pays, and the key's, its
  principal's and the account's budgets) in micro-USD, never the account's
  balance, and absent when no cap or budget is set; `unpaidSince` and
  `reclaimAt`, while the account is unpaid, since when and from when its data
  may be erased; `emailBound`, whether an owner or billing manager has an
  email login, to be warned before that; `payer`, for an owner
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
  deleted files are left out. Each file says whether it is `public`, and
  whether as an `object`, whose pieces it opens too.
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
`registerKey` answers. There is no self-serve top-up yet. An email is
optional, but the account service warns only by email before an unpaid
account's data is erased: a user made by a wallet has none, and reads from
when in `balance()` (`reclaimAt`).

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

You own the org you make; signed in by email, you are warned before its
unpaid data is erased. The management key is shown this once, and `mgmt.key`
holds it: pass it as `mgmtKey`, with `account` the org's id and `principal`
the service's. Or skip the management key: as the org's owner,
`registerKey({ email, code }, { account, principal, keyFile })` registers
the key for the service principal directly. On the testnet, send your 0G
contact the org's id to have it funded. The account service's other routes,
for members, budgets, limits and sponsorships, are not published yet: ask
your 0G contact for the ones you need.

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
- **`deleteObject`** reads the list as `download` reads a file, through the
  relayer, then deletes every piece, then the list. One that fails part way
  leaves the list: run it again to finish.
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
they stopped. `delete`, `listFiles`, and an object's uploads and deletes go
through it too. `fileStatus` stays direct. Every download goes through it,
read from hot nodes (below): with `relayer: ""` the client uploads, looks
files up and deletes them, but downloads nothing.

### Downloads read hot nodes

`download`, `downloadObject` and `deleteObject`'s read of an object's list
read from hot nodes, caches run by storage providers, through the relayer:
billed per GiB served to the file's account, at the network's hot price,
whoever reads, or to your own for a public file whose readers pay. Each file, an object's pieces included, takes a ticket the
relayer answers for the hot node to read it from, asked signed with your
`userKey` or unsigned. A node that fails or stalls is left for the next,
and the download carries on from the byte it reached, trying at most three.
The whole file is checked against its data hash. A download reads:

- with a `userKey`, your account's files, whichever of its keys uploaded
  them;
- a file shared with you, with its grant, the `grant` of a share link:
  `download(dataHash, "photo.jpg", { grant })`, or
  `downloadObject(objectId, "disk.img", { grant })` for a shared object;
- a public file: `download(dataHash, "photo.jpg", { owner })`, `owner` the
  account that published it. The download is billed to that account, to
  another that agreed to pay, or to yours, as the publish said
  ([below](#who-pays-for-a-public-files-downloads)).

A client made without a `userKey` downloads anonymously: with a grant, and
public files an account pays for. A public file whose readers pay is refused
`READER_PAYS` (a `RefusedError`): connect with a `userKey`. Anything else is
a `NoSuchFileError`, "not found, or not readable with this key or grant".
`deleteObject` reads the list the same way, billed as a download, so it
needs what a download needs: a key with `read` off is refused `limit_read`
(a `RefusedError`), and nothing is deleted.

A download is refused while your account's verdict stops it (no funds, a
budget spent, …): an `InsufficientBalanceError`. A reader from outside the
file's account is refused while the file's owner, or the account paying for
its downloads, cannot pay: an `OwnerCannotPayError` (`OWNER_CANNOT_PAY`),
which only that account can lift.
`HOT_BUSY`, too many outside readers of one owner being admitted, the
owner not admissible just now, or who pays changing, is retried. A first ticket answered `NO_HOT_NODE`, as from a restarted layout,
is asked again for up to 3 minutes, the hot wait; then it is a
`RefusedError` with `reason` `NO_HOT_NODE`: try again later. A hot node's
`429`, a reader already running 8 downloads on it, is waited out for its
`Retry-After` on the same ticket, as long; so is a node that gives no
answer and is named again, as the layout does for a reader from outside the
file's account, without counting toward the three. A deployment that runs no hot
storage serves no downloads, and says so. There is no other path to fall
back on.

The relayer never holds your key: every upload and delete is signed with it,
under the chain id and StoragePayouts the client is configured with (never
the relayer's word), and your key's account pays, as for a direct upload. A relayer
whose `/v1/info` names another chain or StoragePayouts is refused with a
`UsageError` naming both, before anything is signed. `http://` is accepted for a loopback
relayer only.

## Sharing and publishing

Your account's files are private. Two ways let others read one: a share
link, whose downloads your account pays for, and a publish, which says who
pays:

```ts
// A share link: a read grant signed with your key, here, lasting an hour.
const { grant, url, expiresAt } = await client.share(dataHash, { expiresInSecs: 3600 });
// url: `${relayer}/v1/files/${dataHash}?grant=${grant}`; downloads take { grant }.
await client.endLinks(dataHash); // { fileId, grantsCutoff }: every link signed so far ends

// Public, your account paying: anyone downloads it, with any key or none.
const { url: publicUrl } = await client.setPublic(dataHash, true, { paidBy: "owner" }); // `${relayer}/v1/files/${dataHash}?owner=${accountId}`
await client.upload("photo.jpg", { public: true, paidBy: "owner" }); // { fileId, dataHash, dedup, public: true, paidBy, url }
// Public, each reader paying for its own downloads, with its own key.
await client.setPublic(dataHash, true);
await client.setPublic(dataHash, false); // private again

// Objects: their pieces too.
await client.shareObject(objectId, { expiresInSecs: 3600 });
await client.publishObject(objectId, { paidBy: "owner" });
```

- **`share`** and **`shareObject`** sign a grant on this machine and answer
  a `Link`, `{grant, url, expiresAt}`: whoever holds the grant or the link
  downloads that one file, or object, until `expiresAt`. `expiresInSecs` is
  whole seconds from 1 to 604800 (7 days, `MAX_GRANT_LIFE_SECS`), by
  default `shareExpiresInSecs` of the connect options, else
  `DEFAULT_SHARE_EXPIRES_IN_SECS`, a day; anything else is a `UsageError`,
  nothing signed. A share needs a relayer, which its link names. A link is
  a bearer: keep it as you would the file. `decodeGrant` reads a grant's
  form into a `Grant` (`object`, `hash`, `signedAt`, `expiresAt`) without
  checking its signature.
- **Share an object only if you built it:** an app sharing what its users
  uploaded uses `share`, never `shareObject`, since a crafted piece list's
  last piece can name, and bill your account for, any one of its files.
  The same holds for `publishObject`.
- **`endLinks`** ends every link of the file signed so far, by any of the
  account's keys, and answers `LinksEnded`, `{fileId, grantsCutoff}`;
  later shares from this client open the file at once. Tickets already
  handed out serve until they expire, within an hour. When this machine's
  clock is behind the deployment's, a process warning says the clock is
  behind by how much: links signed in that gap still open the file.
- **`setPublic`** and **`publishObject`** answer `Published`, `{fileId,
  public, object, accountId, paidBy, url?}`. `upload` and `uploadObject` with
  `{ public: true }` publish once stored and add `public`, `paidBy` and `url`
  to their answer; a publish that fails throws, leaving the file stored and
  private, and the same upload run again publishes it.
- A link opened in a browser redirects to a hot node, and the bytes it gets
  are unverified; `download` checks every byte.

### Who pays for a public file's downloads

`setPublic`, `publishObject` and a public upload take `PublishOptions`,
`{ paidBy? }`:

- **`paidBy: "owner"`**: your account pays for every download, whoever
  reads. The answer's `paidBy` is your account's id and, through a relayer,
  `url` its public link.
- **`paidBy: agreement`**: another account pays for every download, as it
  agreed to ([below](#another-account-pays)). The answer's `paidBy` is that
  account's id, and `url` the public link.
- **left out**: each reader pays for its own downloads, billed to its account
  as a download of its own files is, without being asked first. Its key
  needs its `read` and `hot` flags on. A download without a key is refused
  `READER_PAYS`, a plain link's too, so the answer has no `url`, and its
  `paidBy` is `""`. A web page plays such a file from a ticket the reader
  signs ([Hot downloads](#hot-downloads)).

Publish again to change who pays; `listFiles` tells it for each file.
Whoever pays, the file is served to others only while your account is in good
standing, and so is an account that pays for them all: once either is
stopped (no funds, a budget spent), they are refused `OWNER_CANNOT_PAY`.

### Another account pays

An account agrees to pay for another's public file with a key of its own,
whose `read` and `publish` flags are on:

```ts
// The paying account, once the file is stored. owner is the id of the
// account that holds it: its balance() answers it as accountId.
const agreement = await payer.payForDownloads({ owner, dataHash });

// The file's account, given that agreement, a string, within 15 minutes.
await client.setPublic(dataHash, true, { paidBy: agreement });

// The paying account, whenever it likes: each reader pays from then on.
await payer.stopPaying({ owner, dataHash }); // true, or false when it was not paying
```

- **An agreement** is for that one file, or with `object: true` for that
  object and its pieces (`publishObject`), and is used once. A publish whose
  agreement does not hold is refused `PAYER_SIGNATURE_INVALID`, a
  `RefusedError`, and changes nothing: the paying account agrees again.
  `upload` and `uploadObject` take none: publish once the file is stored.
- **It sets no limit.** The paying account pays for every download, as an
  owner does with `paidBy: "owner"`, until `stopPaying`, or until you publish
  the file again or make it private. An agreement not used yet can't be taken
  back: it works until 15 minutes after it was signed. Nothing lists the
  files an account pays for: keep what it agrees to.
- `payForDownloads` changes nothing by itself. It needs a relayer, which
  says which account the key is of.

### What outside readers cost

Publishing, sharing, ending links and agreeing to pay need the key's `read`
and `publish` flags (`storage.publish`): turning `publish` off is the only
thing that keeps a key from spending the account's money on outside readers.
The account pays for those of what it shares, of what it publishes with
`paidBy: "owner"` and of what it agreed to pay for, with no cap, in no
member's budget; they show in its usage as one line whose member is the
account's own id. Only the account
budget, its funds or making the file private stop scripted downloads, and
reaching the budget stops the account's own downloads and uploads too: set
an account budget, publish what outsiders may hammer from an account of its
own, and keep private what they should not download. The budget and free
balance must cover the caps of 2 hours of outside tickets, twice the file's
size each, or readers are refused `OWNER_CANNOT_PAY` early: a 1 GiB file
opened by 1,000 viewers an hour holds about 4 TiB of caps.

## Labels and upload grants

```ts
// A label (text or bytes, at most 32 bytes) makes a file of its own beside
// the same content unlabelled; lookups and deletes by hash name it.
const { fileId, dataHash } = await client.upload("report.pdf", { label: "inbox" });
await client.fileStatus(dataHash, { label: "inbox" });
await client.delete(dataHash, { label: "inbox", expectedFileId: fileId });

// An owner's or admin's key lets another account upload, under a label,
// files this account owns and pays for: here at most 1 GiB a UTC day.
await client.grantUpload(writerAccountId, { label: "inbox", dailyByteCap: 1n << 30n }); // { grantee, label, dailyByteCap, createdAt, usedToday }
console.log(await client.listUploadGrants()); // every grant the account made, with usedToday

// The writer's client uploads for the owner, under that label.
await writer.upload("report.pdf", { owner: ownerAccountId, label: "inbox" });

// A page of the account's uploads under the label, in position order, unfinished ones included.
const { uploads, completeThrough, state, registryId } = await client.listUploads({ label: "inbox" });
await client.revokeUpload(writerAccountId, { label: "inbox" }); // true if there was one

// An owner's or admin's key makes another account its log reader of a
// label: the reader's keys list, settle and download this account's
// uploads of the label, billed to this account.
await client.grantLogReader(readerAccountId, { label: "inbox" }); // { reader, label, createdAt }
console.log(await client.listLogReaders()); // every log reader the account made
// The reader's client lists the owner's uploads directly (no relayer).
await reader.listUploads({ owner: ownerAccountId, label: "inbox" });
await client.revokeLogReader(readerAccountId, { label: "inbox" }); // true if there was one
```

- **Labels.** `upload` takes `label`; `fileStatus` and `delete` take the
  `label` of the file they name by hash, and `delete` an `expectedFileId`
  that deletes that file alone. Downloads, sharing, publishing and objects
  address unlabelled files only, and `listFiles` lists unlabelled files
  only: `listUploads` lists a label's files.
- **Grants.** Only a key of an owner or admin of the account manages its
  grants; a repeat `grantUpload` replaces the cap, and `revokeUpload` stops
  new uploads only. An upload with `owner` is the owner's file, on its bill
  and gates; the owner's keys and its log readers of the label list it,
  and only the owner's keys delete it. Without a grant
  for its label it is a `RefusedError` with `reason` `NO_UPLOAD_GRANT`;
  past the day's cap, `UPLOAD_GRANT_CAP` until its `resetsAt`, the next
  00:00 UTC, which is not retried. A refusal of the owner's account is
  worded for the owner, with no `consoleUrl`.
- **`listUploads({ label, from, limit })`** answers `uploads` (each with
  its `fileId`, `startPos`, `available`, `uploaderAccount`, `uploaderKey`,
  `size`, `dataHash`, `chunkHashes` and `submittedAt`; no positions: a
  reader downloads an upload by its `fileId`), `completeThrough`, where the
  next page's `from` starts, the account's `state`, `erasedThrough` and
  `registryId`. Through a relayer it lists the key's own account; direct,
  `owner` names an account that made the key's account its log reader of
  the label.
- **Log readers.** `grantLogReader(reader, { label })` makes the reader
  account this account's log reader of a label (never empty): the
  reader's keys, each with `storage.read`, list the account's uploads of
  the label, settle them and download them through hot nodes (`download`
  with `{ owner, fileId }`), billed to the owner, with no cap but the
  owner's budgets and funds. A KV node's account is one ([KV](#kv)). Only
  a key of an owner or admin manages them; a repeat grant keeps when it
  was first made. After `revokeLogReader` the reader's keys list, settle
  and get tickets for none of the label's uploads. A reader's listing of
  an owner that has not granted it is a `RefusedError` with `reason`
  `NOT_A_LOG_READER`, not retried.

## Options

`StorageClient.connect` takes:

| Option | Default | |
|---|---|---|
| `userKey` | none | Hex private key, or a path to a file holding it. Needed by `upload`, `delete`, `listFiles`, `listUploads`, `balance()`, `share`, the visibility and the grant calls; without it a download is anonymous: grants, and public files an account pays for, alone. |
| `layout` | the testnet's | The layout service: `host`, `host:port`, `https://host` or `https://host:port`. |
| `serviceAddress` | the testnet's | The layout service's on-chain identity, which its certificate must be bound to. |
| `chainId` | `16602` | The chain's id, which a relayed request is signed under. |
| `storagePayouts` | the testnet's | The StoragePayouts contract, which a relayed request is signed under. |
| `relayer` | the testnet's, while `layout` is unset | A relayer's URL: every download reads hot nodes through it, and uploads, deletes and listings then go through it too. Empty: the direct path, which downloads nothing. |
| `insecureTransport` | `false` | Plaintext, unverified connections, for local development only. |
| `rpcTimeoutMs` | `5000` | The time a node call is given, before its payload's transfer time. |
| `minTransferRate` | `65536` | The slowest link, in bytes per second, a node call is given time for. |
| `unreachableCooldownMs` | `30000` | How long a node a direct upload gave up on is skipped, once by each chunk whose chain holds it. `0` turns it off. |
| `shareExpiresInSecs` | `DEFAULT_SHARE_EXPIRES_IN_SECS`, a day | How long a share lasts unless `share` is told: whole seconds, 1 to 604800. |
| `console` | the testnet's, while `layout` is unset | The 0G account console, which `balance()` names as `topUp` for an account stopped for `no_funds`. |

## Errors

Every error the SDK throws is a `StorageError`, carrying the gRPC `code` of
the call it came from, if any:

| Error | When |
|---|---|
| `UsageError` | A bad argument or a missing option; nothing was sent. |
| `InsufficientBalanceError` | A `RefusedError` for the account's verdict (`accountReason` `no_funds`, `account_budget`, `principal_budget`, `key_budget`, `sponsor_ending`, `sponsor_cap`, `pay_conflict` or `closed`) or its `runway`: a stop lifts by itself at `resetsAt`, or as [The account](#the-account)'s table says; `consoleUrl` is where an owner will manage it, not live yet. |
| `OwnerCannotPayError` | A `RefusedError` with `reason` `OWNER_CANNOT_PAY`: the file's owner, or the account paying for its downloads, cannot pay now, so no reader from outside the file's account is served. Only that account can lift it. |
| `RefusedError` | The layout, a node or a hot node refused, with its `reason` (`NO_HOT_NODE` when no hot node can serve a file, `READ_GRANT_INVALID` or `READ_GRANT_EXPIRED` for a grant that does not open it, `READER_PAYS` for a download without a key of a public file whose readers pay, `PAYER_SIGNATURE_INVALID` for a publish whose agreement to pay does not hold, `ACCOUNT` for an account refusal, with its `accountReason`, `resetsAt` and `consoleUrl`, as for `email_required` or a `key_unknown` key) and `retry` flag. |
| `AccountServiceError` | From `registerKey`: the account service refused, or did not answer, with its `status`, `reason` and `outcomeUnknown`. |
| `NoSuchFileError` | No such file, or none this key or grant reads: a download reads your account's files, a grant's and public ones, and a delete deletes only your own; an object piece not stored. |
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

## KV

`KvClient` is a client of a KV node. A KV stream lives in storage as
records, files of its owner under the label `KV_LABEL` (`"zg-kv"`), and KV
nodes replay them in position order. Storage alone decides each record's
fate; the node reports it, and the client waits for that report.

```ts
import { KvClient, KvPendingError, KvRefused, KV_LABEL, KV_RIGHTS, kvKeySigner } from "@0glabs/0g-storage-v2-ts-sdk";

// node is host:port; every read, owner call and upload is signed by signer
// (kvKeySigner's, or an ethers Signer, so a wallet can sign).
const kv = await KvClient.connect({ node: "kv.example:7600", signer: kvKeySigner(privateKeyHex) });
const s = kv.stream(ownerAccountId, "profiles"); // asks the node nothing

// The node replays an owner that made the node's account its log reader of
// KV_LABEL and that its operator follows: the owner grants it once.
await ownerStorage.grantLogReader(kv.account, { label: KV_LABEL });

await kv.create(s); // the owner's keys alone create a stream
const { position, outcome } = await kv.put(s, "user/1", "Ada"); // outcome.kind "committed"
const v = await kv.get(s, "user/1"); // { found, value, version, applied }
for await (const e of kv.scan(s, { prefix: "user/" })) console.log(e.key, e.value);

// A transaction: one record. Its first read fixes its snapshot; on a
// conflict fn runs again from new reads.
await kv.run(s, async (tx) => {
  const n = await tx.get("count");
  const count = n.found ? Number(new TextDecoder().decode(n.value)) : 0;
  tx.put("count", String(count + 1));
});

// A wait ends by the node's answer or the signal alone.
try {
  await kv.put(s, "user/2", "Grace", { signal: AbortSignal.timeout(60_000) });
} catch (e) {
  if (e instanceof KvPendingError) console.log("ask later:", e.position); // kv.outcome(s, e.position)
  else if (e instanceof KvRefused) console.log(e.kind, e.reason, e.position);
  else throw e;
}

// Another account writes with the owner's upload grant for the KV label and
// the stream's write right; the owner keeps admin, public reads and drop.
await ownerStorage.grantUpload(writerAccountId, { label: KV_LABEL, dailyByteCap: 1n << 30n });
await kv.grant(s, writerAccountId, KV_RIGHTS.read | KV_RIGHTS.write);

kv.close();
```

`KvClient.connect` takes `node`, `signer` and:

| Option | Default | |
|---|---|---|
| `domain` | `KV_TESTNET_DOMAIN` | The domain every statement is signed in. |
| `ca` | Node's roots | The node's CA: PEM text, or the path of a PEM file. |
| `insecureTransport` | `false` | Plaintext, to a loopback host (`127.0.0.1:7600`) alone. |
| `storage` | none | A `StorageClient` (`storage: client`): writes become your own uploads, and `cleanup` deletes through it. |
| `maxResends` | `3` | Records a write may send again past its first: conflict re-runs and hole re-sends share it. |
| `outcomePollMs` | `1000` | How often a write asks its record's outcome while it waits. |

- **Being replayed.** A node replays an owner only when the owner has
  made the node's account, `kv.account`, its log reader of `KV_LABEL`
  (`grantLogReader`, [above](#labels-and-upload-grants)) and the node's
  operator follows the owner: grant it, then ask the operator. The nodes
  one operator runs share the account, so one grant admits them all.
  `kv.account` is `""` until the node has looked its key up: connect
  again. Until both, the node serves the owner as one it does not follow
  (unfollowed). Once it follows, `status(owner)`'s `wait` says why it
  waits on the owner: `not_a_log_reader`, the grant is missing, or
  `owner_cannot_pay`, the owner cannot pay for the node's downloads; `""`
  when it does not wait. Every record a node downloads is billed to the
  owner; a revoke stops the node at its next listing.
- **Writes.** `put`, `delete`, `create`, `grant`, `revoke`, `setPublic`
  and `drop` are blind records, reading nothing; `run` sends one record of
  its reads and writes, and nothing when it writes nothing (`undefined`).
  Through the node, the client signs the relayer's Upload statement and
  the node uploads the record. With `storage:`, the record is your own
  upload under `KV_LABEL`, with no check before it is stored, and its
  position is its file id − 1.
- **Outcomes.** A write answers `{ position, outcome }` once the node
  reports the record committed. A conflict runs `run`'s function again; a
  record whose upload storage released (a hole the node's stream shows
  above it) is sent again with a new nonce. Past `maxResends`, or for any
  other outcome, it throws `KvRefused` with its `kind` (`conflict`,
  `denied`, `invalid`, `none`, or `refused` by the node's check before
  anything is stored), `reason`, `entryIndex` and `position` (0 when
  nothing was stored). A committed DROP is never sent again.
- **Waiting.** Only the node's answer or your `signal` ends a wait: every
  call takes `{ signal }` last, so `{ signal: AbortSignal.timeout(60_000) }`
  bounds one. A halted or unserved owner, or a busy node, keeps the wait.
  A wait ended without an outcome, by your `signal` or a node error,
  throws `KvPendingError` with the record's `position`: its fate is
  unknown, the record may still commit, and the client sends and deletes
  nothing. Ask `kv.outcome(s, position)` later. A node that answers
  unfollowed does not follow the owner, or the owner has not made its
  account a log reader, and knows no fate: the wait ends
  in a `KvPendingError` with `unfollowed` true, and the record must never
  be sent again. Any other error from a write (the node
  lost mid-write, your `signal` firing during the upload, a failed upload)
  comes with no position, and the record may still commit too: read the
  state before you run the write again, or it may apply twice.
- **An upload-only key** (its account's `storage.read` off) holds none of
  its account's rights at a node. It writes blind records only (`put`,
  `delete`, or a `run` that reads nothing; a record that reads is
  refused), and learns no outcome: its writes end in a `KvRefused` of kind
  `none` at the record's position, never sent again, whatever storage
  decided. It reads public streams alone and makes no owner call.
- **Reads** are signed for the stream; `at` reads at a position, else the
  stream's applied one. `info(s)` is the stream as the node shows it to
  you, `outcome(s, position)` one record's outcome, and `status(owner)` the
  owner's replay: `halted` streams and `ownerHalt`.
- **`cleanup(ownerAccountId)`** needs `storage:` and deletes only the
  records the node lists as deletable (`deletable(owner)`), each under
  `KV_LABEL` with its file id expected, so no other file of the same
  content goes, then tells the node; it answers how many went. A stream's
  DROP record is kept.
- **Halts.** An owner halt (`ownerHalt`) is the node's, cleared by
  storage's repair or the node's operator: the client only waits. A stream
  halted by a record of an unknown format version (`halted`) is ended by
  upgrading the nodes. Only if no node release reads that version does the
  owner delete the record itself: `listUploads({ label: KV_LABEL, from:
  position, limit: 1 })` gives the data hash of file id `position + 1n`,
  then `delete(dataHash, { label: KV_LABEL, expectedFileId: position + 1n
  })`. The client never deletes it.

## From a browser: the relayer's HTTP API

A web page (a drive app, say) uploads, downloads, lists and deletes files
over the relayer's HTTP API, `https://galileo-storage-v2-relayer.0g.ai` on
the testnet. It answers CORS for any origin and uses no cookies: uploads,
deletes, listings, the standing, publishing and ending links are signed by
the user, in the request's headers; a link, and a hot ticket with a grant or
for a public file an account pays for, are not. The examples below are plain
JavaScript for a browser, with [ethers](https://docs.ethers.org/v6/) for
signing.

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

On the testnet, 0G funds the account ([Register a key](#register-a-key)).
`GET /v1/standing`, signed with a `Standing` statement, answers the key's
standing:
`{accountId, principalId, keyId, verdict, reason, resetsAt, unpaidSince, reclaimAt, emailBound, allowanceMicros, payer}`,
the times unix seconds, 0 for none; `unpaidSince` and `reclaimAt`, since
when the account is unpaid and from when its data may be erased;
`emailBound`, whether anyone is warned by email before that;
`allowanceMicros` the remainder of the key's bounds (the sponsorship's cap
and the key's, its principal's and the account's budgets), absent when no
cap or budget is set; `payer`,
`{payerId, liveMicros, recurringMicros, runwaySecs, lasts}`, the paying
account's figures, set only for the owner of an account that pays for
itself. `GET /v1/prices`, unsigned, answers the prices in effect:
`{storageMicrosPerTibHour, hotMicrosPerGib, replicas}`, storage per TiB-hour
for each of the `replicas` copies and hot downloads per GiB, in micro-USD;
until a price is recorded it answers `503` with `accountReason` `no_price`,
`retry` true and a `Retry-After`.

A request the account refuses answers `reason` `ACCOUNT`, with
`accountReason`, `resetsAt` when the stop lifts by itself, and `consoleUrl`,
the console where an owner will manage these, not live yet: on the testnet,
0G funds the account, and the rest is done at the account service. Its
status says what to do:

| Status | `accountReason` | |
|---|---|---|
| `402` | `no_funds`, `runway`, `account_budget`, `principal_budget`, `key_budget`, `sponsor_ending`, `sponsor_cap`, `pay_conflict`, `closed` | The account's verdict stops new usage and deletes, or it does not cover the runway of what it would hold. `no_funds`, `runway`: the account is funded (on the testnet, through 0G). `account_budget`, `principal_budget`: an owner or billing manager raises it; `key_budget`: the key's own principal, an owner or admin raises it; or wait for `resetsAt`. `sponsor_cap`: wait for `resetsAt`, or the sponsor raises its cap. `sponsor_ending`: funding lifts nothing while the sponsorship hands back; the account's owner or billing manager leaves it at the account service (`POST /v1/sponsorships/{id}/leave`, with the sponsorship's id: the received one, the account as its `beneficiary_id`, that `GET /v1/accounts/{account id}/sponsorships` lists), and the account's own balance then serves. `pay_conflict`: ask 0G. `closed`: use another account. |
| `403` | `email_required`, `key_not_storage`, `account_inactive`, `limit_<name>` | `email_required`, only where the deployment requires an email: an owner or billing manager binds an email login, from their own session: `POST /v1/me/logins/email/start` with `{"address"}` mails a code, then `POST /v1/me/logins` with `{"kind": "email", "address", "code"}`. A user `registerKey({ walletKey })` made gets that session by a wallet sign-in, since an email sign-in with a new address is a new user: `POST /v1/auth/wallet/nonce`, then `POST /v1/auth/wallet/verify` with `{"message", "signature"}`, the EIP-4361 message naming `console`'s host, as `registerKey` signs it. `key_not_storage`: register a storage key. `account_inactive`: the account or principal is not active; an owner or admin acts, or use another account. `limit_<name>`: the flag `<name>` (`upload`, `delete`, `hot`, `read` or `publish`) is off for the account, the principal or the key; an owner or admin turns it on at the account service. |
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
  Upload: [
    { name: "owner", type: "string" }, { name: "label", type: "bytes" },
    { name: "dataHash", type: "bytes32" }, { name: "fileSize", type: "uint64" }, { name: "signedAt", type: "uint64" },
  ],
  Delete: [{ name: "label", type: "bytes" }, { name: "dataHash", type: "bytes32" }, { name: "signedAt", type: "uint64" }],
  HotDownload: [{ name: "dataHash", type: "bytes32" }, { name: "signedAt", type: "uint64" }],
  Standing: [{ name: "signedAt", type: "uint64" }],
  List: [{ name: "signedAt", type: "uint64" }],
  Publish: [{ name: "dataHash", type: "bytes32" }, { name: "paidBy", type: "string" }, { name: "signedAt", type: "uint64" }],
  PublishObject: [{ name: "dataHash", type: "bytes32" }, { name: "paidBy", type: "string" }, { name: "signedAt", type: "uint64" }],
  Unpublish: [{ name: "dataHash", type: "bytes32" }, { name: "signedAt", type: "uint64" }],
  EndReadGrants: [{ name: "dataHash", type: "bytes32" }, { name: "signedAt", type: "uint64" }],
  PayForDownloads: [
    { name: "owner", type: "string" }, { name: "dataHash", type: "bytes32" },
    { name: "object", type: "bool" }, { name: "signedAt", type: "uint64" },
  ],
  StopPaying: [{ name: "owner", type: "string" }, { name: "dataHash", type: "bytes32" }, { name: "signedAt", type: "uint64" }],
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
  `{owner: "", label: "0x", dataHash: 0x9f2c5e1a7b3d4c6e8f0a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60, fileSize: 10737418240, signedAt: 1762000000}`
  as digest `0x7ce70dbd71df1c8fbecae37ba873d4bebdefb70eff606725ec17a44a5a9707f5`
  and signature
  `0x2642e0d6039369ee0fc81790368fff16ce68b1c5fa18ac1a8b8e72740cd1fb0e10e29d88d8ca2fd44ad8b9450bf5dd3355a9e25a080a5111dac59d3427f0206e00`.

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
  // owner "" is the signer's own account, label "0x" none.
  const auth = await signed(signer, "Upload", { owner: "", label: "0x", dataHash: "0x" + dataHash, fileSize: file.size });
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

The relayer serves no file's bytes: a page reads a file from a hot node,
on a ticket. Two ways:

- **A link** in an element's `src`, a link's `href` or a `fetch`: nothing to
  sign, and the element replays and seeks by itself ([Links](#links)).
- **A ticket** the page asks for itself ([Hot downloads](#hot-downloads)),
  signed with a key of the account that holds the file, or of any account for
  a public file whose readers pay; or unsigned, with a grant or for a public
  file an account pays for.

An object uploaded by `uploadObject` is read piece by piece on tickets, its
list first; a piece of a shared or published object sends the list's bytes
with its ask.

### Links

A share link carries a grant that `share` signs in Node.js (your backend,
say); the link of a public file that an account pays for names the file's
own account, as `setPublic` answers it. A public file whose readers pay has
no link:

```js
// linkOf is the relayer's link to a file: with a grant, a share link; with
// an owner, a public file's link, naming the account that holds it.
function linkOf(dataHash, { grant, owner }) {
  return `${RELAYER}/v1/files/${dataHash}?` + (grant ? `grant=${grant}` : `owner=${owner}`);
}

const video = document.querySelector("video");
video.src = linkOf(dataHash, { grant });
```

- `GET /v1/files/{dataHash}?grant=…`, or for a public file
  `${RELAYER}/v1/files/${dataHash}?owner=${accountId}`, answers `307` to a
  fresh hot ticket's URL, with `Cache-Control: no-store`. The hash is
  lower-case hex without `0x`.
- It is anonymous: signature headers are ignored, and an `owner` that is not
  an account id is `400`. `HEAD` is `405`.
- 20 requests a second per client address, a burst of 40. Asked again from
  the same address within 5 minutes, it answers the same ticket, so a
  reload or a seek takes no new one.
- The bytes come from a hot provider's host, unverified: hash them with
  `hashFile` when it matters, or download with the SDK, which checks every
  byte.
- A share link is a bearer until it expires or `endLinks` ends it, and each
  use bills the account that shared it: keep it to the people it is for.
- Refusals are the API's JSON: `401 READ_GRANT_INVALID` or
  `READ_GRANT_EXPIRED` for a grant that does not open the file, `401
  READER_PAYS` for a public file whose readers pay, `402
  OWNER_CANNOT_PAY` when the file's owner, or the account paying for its
  downloads, cannot pay, `404` for a file the link does not open, `429` past the rate, and `503 NO_HOT_NODE` or
  `HOT_BUSY`: try again later.

### Hot downloads

A hot download is read from a hot node, fast, and billed per GiB to the
file's account, or for a public file to [whoever pays for
it](#who-pays-for-a-public-files-downloads). The page asks the relayer for a
ticket, `POST /v1/hot/{dataHash}` with `{avoid, grant?, objectList?, owner?,
fileId?}` (`fileId` names one file of `owner`'s, as a labelled file is
read): signed as a `HotDownload` with a key, or with neither signature
header, anonymous, with a grant or for a public file an account pays for. A
request with either header is signed and must verify. The page reads the
ticket's URL with `fetch`, or sets it as an element's `src`.

```js
// hotTicket asks for a ticket to read a file from a hot node, avoiding the
// providers whose nodes failed: signed by signer, or anonymous with signer
// null. It answers {url, ticket, providerId, fileSize, maxBytes, chunkSize,
// expiresAt}, expiresAt in unix seconds and maxBytes the bytes the ticket
// allows read, over every download on it.
async function hotTicket(signer, dataHash, { avoid = [], grant, owner, objectList } = {}) {
  const auth = signer ? await signed(signer, "HotDownload", { dataHash: "0x" + dataHash }) : {};
  return call("POST", `/v1/hot/${dataHash}`, { headers: { ...auth, "Content-Type": "application/json" }, body: JSON.stringify({ avoid, grant, owner, objectList }) });
}

const ticket = await hotTicket(null, dataHash, { grant });
const res = await fetch(ticket.url, { headers: { Range: "bytes=0-" } });
```

- The node serves one byte range (`Range: bytes=N-`) and sends
  `ETag: "<dataHash>"`: resume a cut download with `Range` and
  `If-Match`. A page that wants its own proof hashes the bytes with
  `hashFile` and compares.
- A ticket allows twice its file's bytes, and a ticket spent once it
  brought bytes is asked for again from the same node. A hot node serves
  one reader at most 8 downloads at once: a key's reader is its account,
  an anonymous one its client address.
- `objectList` is a piece list's bytes in standard base64, for a piece of
  a shared or published object; the body is at most 430,844 bytes. `avoid`
  counts only for a download your account pays for.
- The relayer answers `404` for a file this key, grant or owner does not
  open, `401 READ_GRANT_INVALID` or `READ_GRANT_EXPIRED` for a grant that
  does not open it, before the layout is asked, `401 READER_PAYS` for an
  anonymous ask for a public file whose readers pay, and `402
  OWNER_CANNOT_PAY` when the file's owner, or the account paying for its
  downloads, cannot pay.
- **A ticket is a bearer token:** anyone with its URL reads the file, on the
  bill of whoever pays for the ticket, until it expires. Keep it to the page.
- **`ACCOUNT`** refuses the ticket: the account's verdict stops new usage
  (`402`), or another of its reasons ([The account](#the-account)). Act as
  that table says.
- **`503 NO_HOT_NODE`** means no hot node can serve the file now, `503
  HOT_BUSY` too many outside readers of its owner being admitted, the
  owner not admissible just now or who pays changing, `503 AT_CAPACITY` the relayer's tickets
  in flight: try again after `Retry-After`.
- **A node refusing a ticket** answers `401 TICKET_INVALID` or
  `TICKET_EXPIRED`, a ticket whose bytes are spent `416 TICKET_EXHAUSTED`
  and a node at capacity `503 AT_CAPACITY`: ask for a new ticket. A node
  already serving the reader 8 downloads answers `429 RATE_LIMITED`: wait
  its `Retry-After` and try the same ticket again. The SDK does both
  itself, waiting up to 3 minutes before it moves to another node.

### List and delete

```js
// The signer's account's files, newest first: at most limit (1 to 1000),
// below before, the previous page's next, which is absent on the last page.
const { files, next } = await call("GET", "/v1/files?limit=100", { headers: await signed(signer, "List", {}) });
// files: [{ fileId, dataHash, fileSize, availableAt, public, object, paidBy }], availableAt in unix seconds

// Delete a file of the signer's account: it stops being billed and is erased.
const deleted = await call("DELETE", `/v1/files/${dataHash}`, { headers: await signed(signer, "Delete", { label: "0x", dataHash: "0x" + dataHash }) });
// { fileId, deletedAt, deletedNow, erasing }

// Publish a file of the signer's account, which pays for its downloads:
// anyone downloads it by its link.
const publish = await signed(signer, "Publish", { dataHash: "0x" + dataHash, paidBy: "owner" });
const vis = await call("PUT", `/v1/files/${dataHash}/public`, { headers: { ...publish, "Content-Type": "application/json" }, body: JSON.stringify({ paidBy: "owner" }) });
// { fileId, public, object, accountId, paidBy }: its link is `${RELAYER}/v1/files/${dataHash}?owner=${vis.accountId}`

// Make it private again, and end every share link signed for it so far.
await call("DELETE", `/v1/files/${dataHash}/public`, { headers: await signed(signer, "Unpublish", { dataHash: "0x" + dataHash }) });
const ended = await call("DELETE", `/v1/files/${dataHash}/grants`, { headers: await signed(signer, "EndReadGrants", { dataHash: "0x" + dataHash }) });
// { fileId, grantsCutoff }: grants signed at or before grantsCutoff, unix seconds, open nothing more
```

- For each reader to pay for its own downloads, sign `paidBy: ""` and send no
  body: the file has no link, and a reader signs its ticket ask.
- For another account to pay, a key of that account signs a `PayForDownloads`
  of `{ owner, dataHash, object }`, `owner` the id of the file's account, and
  hands over its account's id, `signedAt` and signature. Take `signedAt` from
  the relayer's `Date` header, not the page's clock: dated before the upload
  it is refused, dated ahead it can outlast a stop. Sign that id as the
  publish's `paidBy`, within 15 minutes, and send `{ paidBy, payerSignedAt,
  payerSignature }`: one that does not hold is `401 PAYER_SIGNATURE_INVALID`.
  `DELETE` of `/v1/files/${dataHash}/payer?owner=${owner}`, signed by that
  account as a `StopPaying` of `{ owner, dataHash }`, ends it and answers
  `{ stopped }`.
- An object is published with `PUT` to `/v1/files/${dataHash}/public?object=true`,
  signed as a `PublishObject`, its list's data hash as `dataHash`: its pieces
  open too. Publish only objects you built.
- A change signed at or before the file's last change answers `401
  AUTHORIZATION_MISMATCH` with `changedAt`: once the clock is past it, sign
  again. Sign a file's next statement in a later second than its last.
- Share links are signed by `share` in Node.js; a page only uses them
  ([Links](#links)).

### Things to know

- **Files are private to their account:** a key reads only its own
  account's files, unless another account publishes or shares one, and the
  storage nodes serve a read only on a ticket the layout mints. Storage providers and hot node operators hold the bytes in
  plaintext, and a hot provider sees every file that is downloaded: encrypt
  before uploading what they must not see.
- **Files have no names:** the network stores bytes by data hash. Keep
  names and folders in your app, for example in a manifest file the app
  uploads and finds again as the newest file of the account it lists.
- **The same bytes are one file:** uploading them again answers `dedup`.
- **Refusals** are JSON, `{code, reason, message, retry}`, with `stored`
  and `moved` on a part that ended early and `missing` on `INCOMPLETE`.
  `retry: true` means the same request may pass later. Behind the load
  balancer, a 502, 503 or 504 that is not JSON may pass later too.
- **Limits per client address** (an IPv6 address counting by its /64): 150
  requests, 5 begins and 10 unsigned hot ticket requests a second, and 20
  link requests a second (a burst of 40); 8 parts at once, 10 upload begins
  and 100 hot tickets a second per signing key, which a signed ticket
  request takes alone. A relayer instance holds at most 256 ticket requests
  in flight: past them `503 AT_CAPACITY`, retried.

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
