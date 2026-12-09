# 0G Storage client

`client` uploads files to a 0G Storage v2 network, downloads them back, and
deletes them.
Every file is chunked, written to R storage nodes, and identified by its
**data hash**, a Merkle root over its chunks that `upload` prints and every
other command accepts. Downloads check each chunk against that hash, so a bad
copy is skipped, never returned.

Uploads are paid in USD by the account your key is registered in, at the
0G account service. Downloads are free, or fast for a price per GiB, billed
to the same account, with `download -hot`.

## Install

The binaries, the Go SDKs and their source are public, in the
[0g-storage-v2-sdk](https://github.com/0gfoundation/0g-storage-v2-sdk)
repository. From Node.js or a browser, use the TS SDK, public on npm, or the
relayer's HTTP API: see the [TS SDK README](../0g-storage-v2-ts-sdk/README.md)
and its
[From a browser: the relayer's HTTP API](../0g-storage-v2-ts-sdk/README.md#from-a-browser-the-relayers-http-api).

Download your platform's archive and `SHA256SUMS` from the
[Releases page](https://github.com/0gfoundation/0g-storage-v2-sdk/releases):
`linux-amd64`, `linux-arm64`, `darwin-amd64` (Intel Mac) or `darwin-arm64`
(Apple silicon). Each holds `client` and `kvload`; `linux-amd64` also holds
`zg_kv`, the [KV instance](../0g-storage-kv/README.md).

```bash
v=v0.3.1 p=linux-amd64
curl -fLO https://github.com/0gfoundation/0g-storage-v2-sdk/releases/download/$v/0g-storage-$v-$p.tar.gz
curl -fLO https://github.com/0gfoundation/0g-storage-v2-sdk/releases/download/$v/SHA256SUMS
grep "$p.tar.gz" SHA256SUMS | sha256sum -c      # macOS: | shasum -a 256 -c
tar -xzf 0g-storage-$v-$p.tar.gz && cd 0g-storage-$v-$p
```

On macOS, a binary downloaded with a browser rather than `curl` is
quarantined: `xattr -d com.apple.quarantine client kvload` lets it run.

Or build it from source, with Go 1.25 or newer:

```bash
git clone --branch v0.3.1 https://github.com/0gfoundation/0g-storage-v2-sdk
cd 0g-storage-v2-sdk/0g-storage-client
go build -o client ./cmd/client
```

`./client version` prints the release a downloaded binary is from; a binary
built from source prints `dev`.

To use the client library in your own Go module: `transfer` uploads and
downloads, `relayclient` goes through the relayer, and `register` registers
your storage key and writes its key file:

```bash
go get github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer@v0.3.1
go get github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/relayclient@v0.3.1
go get github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/register@v0.3.1
```

## Testnet

| | |
|---|---|
| Chain | 0G testnet, chain id 16602 |
| Layout service | `galileo-storage-v2-layout.0g.ai` |
| Layout service identity | `0x829827341a449f9B23356fC5627747C756C20616` |
| Relayer | `https://galileo-storage-v2-relayer.0g.ai` |
| ProviderRegistry | `0x05d7cee08fe90a934805C77713b7c7117Cb83186` |
| StoragePayouts | `0xcc1C3838D7E0DD987780fff7f28EAC7c70C5489b` |
| Account service | `https://galileo-account-server.0g.ai` |
| Account console | `https://galileo-account.0g.ai` |

By default the client dials the testnet's layout service and verifies it
against the testnet's on-chain identity, `StoragePayouts.layoutServiceSigner()`
(the layout service identity above),
goes through the testnet's relayer ([below](#through-a-relayer)) signing
under the testnet's chain id and StoragePayouts, and registers keys with the
testnet's account service and console, so `-layout`, `-service-address`,
`-relayer`, `-chain-id`, `-payouts`, `-account-service` and `-console` are not
needed there. `-layout`
takes an address as a URL too (`https://galileo-storage-v2-layout.0g.ai`);
without a port it is 443. The client makes no chain call: it needs no RPC
and no gas.

Upgrades keep the testnet's data in place, but it is a test network:
nothing promises its data lasts, so keep your own copy of what matters.

## 1. Register a key

Your key is a storage key of an account at the 0G account service: what it
uploads is that account's, and the account pays for it. `client register`
makes a new key on your machine, saves it at `-user-key` and registers its
address with the account service. Sign in one of three ways:

```bash
./client register -email ada@example.com -user-key user.key
# client: register: a code was mailed to ada@example.com; type it and press Enter:
# client: register: key 0x… registered as 0193a8f0-… in account 0193a8f0-… (principal 0193a8f0-…); saved to user.key

./client register -wallet-key wallet.key -user-key user.key
./client register -mgmt-key mgmt.key -account 0193a8f0-… -principal 0193a8f0-… -user-key user.key
```

- **`-email <address>`**: the account service mails a code to the address;
  type it when asked.
- **`-wallet-key <path>`**: sign in with the wallet whose hex private key the
  file holds. It signs a sign-in message naming `-console`'s host and
  `-chain-id`.
- **`-mgmt-key <path>`**: a `0600` file holding a management key, `mk-…`,
  with `keys:create` (or `CLIENT_MGMT_KEY`, the key itself), made at the
  account service, for a script or an org's service principal. It signs no
  one in, so `-account` and `-principal` are required: the ids of the
  account and the principal the management key was made for.

The key goes into your personal account, as your own principal, unless
`-account <id>` names another account you belong to (an org's) and
`-principal <id>` another principal in it, as your role allows. `-name`
names the key, as the account service lists it.

`-wallet-as-key`, with `-wallet-key` and without `-user-key`, registers the
wallet itself as the storage key and saves nothing. It prints a warning,
which holds: anyone holding the wallet can then use and spend the account,
and removing the wallet from your user revokes the key. A new key is safer.

What is saved where: the new key at `-user-key`, a file that must not exist
yet, written `0600` (only you can read it; the client refuses a key file
that others can), as `0x` and 64 hex digits. The key never leaves your
machine: the account service holds its address alone, as a key of the
account and principal `register` prints. A refused registration removes the
file. One whose outcome is unknown keeps it and says how to tell: if
`client balance -user-key user.key` answers, the key is registered.

`CLIENT_USER_KEY=<hex>` works instead of `-user-key` for the other
commands, e.g. on CI. `./client address -user-key user.key` prints the key's
address.

A user made by a wallet sign-in has no email, and its account stores nothing
new until one is bound (`email_required`). `client bind-email` binds one: it
signs in with the wallet, as `register -wallet-key` does, and the account
service mails a code to the address. An email sign-in with a new address
cannot do it: it makes a new user.

```bash
./client bind-email -wallet-key wallet.key -email ada@example.com
# client: bind-email: a code was mailed to ada@example.com; type it and press Enter:
# client: bind-email: wallet 0x… signs in as your user <user id>: ada@example.com is bound to it as its email
```

A wrong or expired code is refused `bad_code`: run it again for a new one.
An address another user holds is refused `login_taken`; one your user holds
already is bound again. The address is bound to whichever user the wallet
signs in as, and bind-email names the wallet's address: a storage key passed
by mistake shows as the address `register` and `address` print for it. To
move an address bound with the wrong wallet, unbind it with that wallet, then
bind it with the right one:

```bash
./client unbind-email -wallet-key user.key -email ada@example.com
# client: unbind-email: ada@example.com is unbound from your user
# client: unbind-email: every session of your user was ended: sign in again where you need one
./client bind-email -wallet-key wallet.key -email ada@example.com
```

`unbind-email` ends every session of the user, as any unlink at the account
service does. An address the wallet's user does not hold is refused
`no_such_login`, and a user's last login that signs in `last_login`. An
account no other email binds is email-unbound again once its user's last
email goes: it stores nothing new (`email_required`) until one is bound.

## 2. Fund your account

The account pays in USD. On the testnet, 0G funds the account: send your
0G contact the account id `register` printed.
There is no self-serve top-up yet. It needs an email bound before it holds
data (`email_required`), and a balance that covers the runway of what it
would then hold (`runway`, [Costs](#costs)); with no funds left
(`no_funds`), it takes nothing new. `balance` prints your key's standing,
signed with your key:

```bash
./client balance -user-key user.key
# client: balance: account 0193a8f0-…: serving, allowance $4.20
# client: balance: live $10.50, recurring $1.25 a day, runway 8d 9h
# client: balance: prices: storage $0.0137 per TiB-hour per copy, 5 copies, hot downloads $0.05 per GiB
```

- **`serving, allowance $4.20`**: the account takes new usage, and the
  allowance is what the key's bounds leave: the sponsorship's cap, when a
  sponsor pays, and the key's, its principal's and the account's budgets,
  set at the account service. It is never the account's balance. With no cap or
  budget set, the line is `serving, not limited by a budget`.
- **`stopped (<reason>)`**: it takes nothing new, for that reason, with
  `, until <time>` (UTC) when the stop lifts by itself, as a budget's does
  at its period's end. A stop for `no_funds` adds
  `client: balance: top up at <console>`, `-console` or the testnet's, or,
  with `-layout` set and no `-console`,
  `client: balance: top up in the 0G account console`. The console is not
  live yet: on the testnet, 0G funds the account.
- **`live <usd>, recurring <usd> a day, runway <time>`**: for an owner of
  an account that pays for itself, the account's live balance (below
  zero in debt), the daily cost of what it keeps, and how long the balance
  lasts at that cost, as the layout reckons it (`8d 9h`, `5h`, `under 1h`).
  While nothing recurs and the balance is positive there is no runway part:
  it lasts. A member of an org, or a sponsored account, sees no such line.
- **`prices: …`**: the prices in effect ([Costs](#costs)), from the relayer
  or, on the direct path (`-relayer ""`), the layout.

## 3. Upload

```bash
./client upload -user-key user.key -file photo.jpg
# client: upload: fileId=12 available: chunks=3 positions=[…] dataHash=<hash>
```

Keep the `dataHash`. The upload also writes `photo.jpg.manifest.json` (or the
path in `-manifest`), which lists where each chunk was stored. You don't need
it: `download -hash` finds the file by itself.

Uploading content that is already stored in your key's account writes
nothing and reports `dedup`. An interrupted upload resumes where it stopped when you
run the same command again.

## 4. Check a file

```bash
./client file-status -hash <hash>
./client file-status -file 12     # by fileId
```

By hash it lists the files holding an available copy. By id it also shows an
upload that has not finished (`PENDING`).

`./client hash -file photo.jpg` prints a file's data hash without uploading
it.

## 5. Download

```bash
./client download -hash <hash> -out photo.jpg
./client download -manifest photo.jpg.manifest.json -out photo.jpg
```

`-out` appears only once the whole file is downloaded and checked.

### Hot downloads

```bash
./client download -hot -user-key user.key -hash <hash> -out photo.jpg
./client download -hot -user-key user.key -object <id> -out disk.img
```

`-hot` reads from hot nodes, caches run by storage providers, through the
relayer: fast, and billed to your key's account per GiB served, at the
network's hot price ([Costs](#costs)). Your key signs a request for each
file, an object's pieces included; the relayer answers a ticket for the
hot node to read it from. If that node fails, the download moves to the
next one and carries on from the byte it reached, trying at most three.
The whole file is checked against its hash, as any download is.

Each ticket reads at most its file's size times the layout's `[hot]
ticket_reads` (2 on the testnet), over every stream on it; past that the
node refuses it `416 TICKET_EXHAUSTED`. The download then asks a new ticket
for the same node when the spent one had brought bytes, which does not count
among the three, and moves to the next node when not. A ticket counts toward
your budgets and the paying account's balance at its cap from when it is
issued, so a budget that covers one read of the file but not two refuses
it; the bill counts only the bytes served.

A hot download is refused while your account takes nothing new
(`402 ACCOUNT <reason>`, followed by a line saying what to do, as
[below](#when-something-goes-wrong)), or when no hot node can serve it
(`503 NO_HOT_NODE`). The download then stops and says so; it never
falls back on its own. Run it again without `-hot` to read the file free
through the relayer, at the free path's capped rate.

## 6. Delete a file

```bash
./client delete -user-key user.key -hash <hash>
# client: delete: 0x<hash> deleted (file 12); erasing 3 chunks from the storage nodes
```

It deletes your account's file with that hash, whichever of the account's
keys uploaded it: from then on `download` and
`file-status` no longer find it, and its billing stops — you pay up to the
second of the delete. A file another account uploaded with the same content is
theirs and stays. The storage nodes erase their copies over the next cleanup
cycles (hourly on the testnet); until they have, the file still counts toward
the runway an upload needs. Run the same command again to see how far that
has got:

```
client: delete: 0x<hash> already deleted at 2026-11-04T10:00:00Z (file 12); erased from every node
```

Deleting an upload that has not finished aborts it. Nothing is refunded, and
copies other people downloaded stay with them.

## Objects bigger than one file

```bash
./client upload -user-key user.key -file disk.img
# client: upload: object <id> stored: size=21474836480 pieces=5
./client download -object <id> -out disk.img
./client delete -user-key user.key -object <id>
# client: delete: object 0x<id> deleted (5 pieces and its list); erasing 20486 chunks from the storage nodes
```

A file bigger than one piece, 4 GiB on the testnet, is stored as an
object: ordinary files of 4 GiB, its pieces, and one more, its piece list,
which names them. `-object` stores a smaller file the same way. Keep the
`<id>`: it is the piece list's data hash, by which the object is downloaded
and deleted; an object writes no manifest. An interrupted upload resumes when
you run the same command again: the pieces already stored are not sent
again. Each piece is billed as any file is, until the object is deleted.
`delete -object` deletes every piece, then the list; one interrupted leaves
the list, and running it again finishes it.

## 7. List files

```bash
./client list -user-key user.key -limit 2
# client: list: fileId=14 dataHash=<hash> size=1024 availableAt=2026-11-07T08:00:00Z
# client: list: fileId=12 dataHash=<hash> size=2048 availableAt=2026-11-06T09:30:00Z
# client: list: more: -before 12
```

It lists your account's available files, whichever of its keys uploaded
them, newest first, a page at a time (100 by default, `-limit` up to 1000);
pass the `-before` it prints for the next page. The listing is private: the
key proves itself, signing the relayer's request or binding the direct
connection, and lists its own account's files only. Uploads still in
progress and deleted files are not listed.

## Through a relayer

On the testnet, `upload`, `download -hash`, `download -object`, `delete`,
`list` and `balance` go through the testnet's relayer by default, over HTTPS:
`https://galileo-storage-v2-relayer.0g.ai`. `-relayer <url>` names another;
`-relayer ""` takes the direct path. With `-layout` given at all, even the
testnet's, a verb goes direct unless `-relayer` names a relayer, and
`download -manifest` always reads the manifest's positions directly.

```bash
./client upload -user-key user.key -file photo.jpg                  # through the testnet's relayer
./client upload -user-key user.key -file photo.jpg -relayer ""      # direct
```

A direct upload sends every chunk to each of the R nodes from your machine;
through a relayer it sends each byte once, and the relayer writes the
copies. Your key never leaves your machine: every upload
and delete is signed with it, under the chain id and StoragePayouts of
`-chain-id` and `-payouts` (the testnet's by default), and your key's
account pays, as for a direct upload. A download through a relayer that is cut midway, or
stalls for a minute, resumes where it stopped. `http://` is accepted for a
relayer on this machine only.

## Costs

Storage is billed in USD per TiB-hour for each copy held: a byte held
costs the storage price times the copies (R, 5 on the testnet). A hot
download is billed per GiB served. `client balance` reads both prices from
the relayer, or from the layout on the direct path (`-relayer ""`):

```
client: balance: prices: storage $0.0137 per TiB-hour per copy, 5 copies, hot downloads $0.05 per GiB
```

At those prices a TiB held for a 30-day month costs
$0.0137 × 5 copies × 720 hours = $49.32. There is no gas: the client makes
no chain call, and the account pays from what it was topped up with. An
upload is refused (`runway`) unless the account's balance covers the
runway, 7 days on the testnet, of everything it would then hold.

## Good to know

- **Files are public.** Anyone can download a file by its hash or id. Encrypt
  before uploading if that matters.
- **Largest file:** 10 GiB by default; `upload` stores anything bigger than
  4 GiB as an object ([above](#objects-bigger-than-one-file)), up to 40 TiB.
- **Speed:** an upload sends every chunk to all R nodes from your machine, so
  it runs at about a fifth of your upload bandwidth; through a relayer, at
  your upload bandwidth. A download reads each chunk from one copy and runs at
  your download bandwidth.

## When something goes wrong

A request your key's account refuses fails with an error line, then a line
saying what to do. Through a relayer the error line names the status
(`402`, `403`, `401`, `429` or `503`), `ACCOUNT` and the reason,
`402 ACCOUNT no_funds` say; on the direct path it is the layout's gRPC
status and message, which never says `ACCOUNT`. The second line is the same
on both paths: where an owner acts, it names the console the refusal
carries, `at https://console.example` say, or `in the 0G account console`
when it carries none. That console is where these will be managed, and is
not live yet: on the testnet 0G funds the account, and the rest is done at
the account service, as the table says. `client balance` shows the key's
standing.

| Reason | What to do |
|---|---|
| `no_funds` | The paying account has no funds left: it is funded (on the testnet, through 0G). |
| `runway` | The paying account does not cover the runway kept for what it would hold: it is funded (on the testnet, through 0G). |
| `email_required` | The account needs an email before it holds data: an owner or billing manager binds an email login. A user `client register -wallet-key` made runs `client bind-email -wallet-key wallet.key -email <address>` ([above](#1-register-a-key)). Otherwise it is bound at the account service, from their own session, sent as `Authorization: Bearer <session>`: `POST /v1/me/logins/email/start` with `{"address"}` mails a code, then `POST /v1/me/logins` with `{"kind": "email", "address", "code"}`. |
| `account_budget`, `principal_budget`, `key_budget` | That budget is spent, until the time the line names if it resets. At the account service, an owner or billing manager raises `account_budget` or `principal_budget`; the key's own principal, an owner or admin raises `key_budget`. |
| `sponsor_ending` | The sponsorship paying for the account is handing back, and funding the account lifts nothing until it ends: an owner or billing manager leaves it at the account service (`POST /v1/sponsorships/{id}/leave`). |
| `sponsor_cap` | The sponsor's cap for the account is spent, until the time the line names. |
| `limit_<name>` | The flag `<name>` (`upload`, `delete`, `hot` or `kv`) is off for the account, the principal or the key: an owner or admin turns it on at the account service. |
| `closed` | The account is closed: it stores and serves nothing new. |
| `pay_conflict` | Pay has not linked the paying account: its data is kept, and nothing new is admitted until Pay settles it. |
| `key_unknown`, `key_not_storage` | The account service does not know this key as a storage key: register one with `client register`. |
| `key_revoked` | The key is revoked or has expired: register another with `client register`. |
| `account_inactive` | The account, or your principal in it, is not active. |
| `account_unavailable`, `no_price` | The account service cannot be reached, or storage has no price yet: try again shortly. |
| `lookup_rate` | Too many requests with unknown keys from this address: try again in a minute. |
| `contention` | The account is busy with another request: try again. |
| `erasing` | The account's data is being erased: try again once it is done. |

Other messages:

| Message | Meaning |
|---|---|
| `not yet available: N failing position(s)` | Some copies could not be confirmed. Run the same upload again; it resumes. |
| `a user key is required` | Pass `-user-key <file>` or set `CLIENT_USER_KEY`. |
| `has mode 0644 … chmod 600` | The key file is readable by others: `chmod 600 user.key`. |
| `no file with this hash` (from `delete`) | The key's account has no file with that hash, or deleted it long enough ago that the record is gone. Check `-hash` and `-user-key`. |
| `no hot download … 402 ACCOUNT …` (from `download -hot`) | Your account takes nothing new; the next line says why and what to do, [above](#when-something-goes-wrong). Or download without `-hot`, free. |
| `no hot download … NO_HOT_NODE`, or `hot nodes tried: 3` | No hot node can serve the file now. Run it again later, or without `-hot`, free. |
| `416 TICKET_EXHAUSTED` (from `download -hot`) | The hot download's ticket has read all the bytes it allows. The client renews it for the same node itself, so a download only fails on it when a node refuses a fresh ticket so, in `hot nodes tried: 3`: run it again. |
| `piece N of M … is not stored` (from `download -object`) | The object's upload has not finished, or its delete has begun. Run the upload again to finish it. |
| `the relayer names another signing domain` | `-chain-id` or `-payouts` is not the chain or StoragePayouts of the deployment the relayer serves; the message names both. Nothing was signed: set them to that deployment's. |
| `relayclient: 401 AUTHORIZATION_…` | The relayer or the layout refused your signature: your clock is more than 15 minutes off, or the relayer and the layout disagree on the signing domain, which its operator must fix. |
| `authtls: server binding is … want …` | The server at `-layout` is not the expected layout service; check `-layout`, or pass the deployment's `-service-address`. |

## Other flags

| Flag | Commands | |
|---|---|---|
| `-layout <address>` | upload, download, hash, file-status, delete, list, balance | the layout service, for a deployment other than the testnet: `host`, `host:port`, `https://host` or `https://host:port`, the port 443 when absent |
| `-service-address <0x…>` | upload, download, hash, file-status, delete, list, balance | the layout service's on-chain identity, `StoragePayouts.layoutServiceSigner()`, for a deployment other than the testnet |
| `-insecure-transport` | upload, download, hash, file-status, delete, list, balance | plaintext, no identity check: local development only |
| `-object` | upload | store the file as an object, whatever its size ([above](#objects-bigger-than-one-file)) |
| `-object <id>` | download, delete | the object to download or delete, in place of `-hash` |
| `-hot`, `-user-key <path>` | download | read from hot nodes, billed per GiB to the key's account ([above](#hot-downloads)) |
| `-relayer <url>` | upload, download -hash, download -object, delete, list, balance | go through a relayer ([above](#through-a-relayer)): the testnet's by default while `-layout` is unset; empty is the direct path |
| `-chain-id <id>`, `-payouts <0x…>` | upload, download, delete, list, balance | the chain id and StoragePayouts relayed requests are signed under, for a deployment other than the testnet |
| `-console <url>` | balance | the console a stop for `no_funds` names to top up at: the testnet's by default while `-layout` is unset |
| `-email <address>`, `-wallet-key <path>`, `-mgmt-key <path>` | register | how to sign in, one of the three ([above](#1-register-a-key)); `CLIENT_MGMT_KEY` stands in for `-mgmt-key` |
| `-account <id>`, `-principal <id>` | register | the account and principal the key is registered in: your personal account and own principal by default; both required with `-mgmt-key` |
| `-user-key <path>` | register | where the new key is saved, a path that must not exist yet |
| `-wallet-as-key` | register | with `-wallet-key`, in place of `-user-key`: register the wallet itself, with a warning ([above](#1-register-a-key)) |
| `-name <name>` | register | the key's name, as the account service lists it |
| `-wallet-key <path>`, `-email <address>` | bind-email, unbind-email | the wallet that signs in, and the address bound to or unbound from its user ([above](#1-register-a-key)) |
| `-account-service <url>` | register, bind-email, unbind-email | the 0G account service: `https://host[:port]`, or `http://` for a loopback host; the testnet's by default |
| `-console <url>` | register, bind-email, unbind-email | the 0G account console, whose host a wallet sign-in names; the testnet's by default |
| `-chain-id <id>` | register, bind-email, unbind-email | the chain id a wallet sign-in names; the testnet's by default |
| `-rpc-timeout <duration>` | upload, download | deadline of each chunk transfer |
| `-min-transfer-rate <B/s>` | upload, download | the slowest link a chunk is given time for |
| `-unreachable-cooldown <duration>` | download | how long a node a chunk read could not reach is asked after the other copies (default 30s; negative: never) |

`./client <command> -h` lists every flag of a command.

## Go library

The CLI is built on three packages a Go app can use as well:
[Install](#install) has the `go get` lines. A Node.js app uses the
[TS SDK](../0g-storage-v2-ts-sdk/README.md).

- `register` makes and registers a storage key, as `client register` does.
- `relayclient` goes through a relayer: upload, download free or hot, list,
  standing and delete.
- `transfer` takes the direct path, to the layout service and the storage
  nodes, and holds the types both answer.

The pieces below make one program, in a module of your own. It reads from
the environment:

| Variable | Value |
|---|---|
| `ZG_RELAYER` | the relayer, `https://host` ([testnet table](#testnet)) |
| `ZG_CHAIN_ID` | the chain id requests are signed under (testnet table) |
| `ZG_STORAGE_PAYOUTS` | StoragePayouts (testnet table): with the chain id, the signing domain |
| `ZG_ACCOUNT_SERVICE` | the account service, `https://host` (testnet table) |
| `ZG_MGMT_KEY` | your management key itself, `mk-…`, holding `keys:create`: the key, not a file path as the CLI's `-mgmt-key` takes |
| `ZG_ACCOUNT`, `ZG_PRINCIPAL` | the ids of your account and of the principal the management key was made for |

The last three are your own, and only the first run, which registers the
key, reads them. It imports:

```go
import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/register"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/relayclient"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/account"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/placement"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
)
```

### Register a key

`register.Key` signs in with exactly one of `SignIn`'s `Email` (with a
`Code` callback), `Wallet` or `MgmtKey`, and registers the key. A management
key signs no one in, so `Config` names the account and the principal. Save
the key first, with `register.WriteKeyFile` (`0600`, never over an existing
file): the key never leaves your process. `Config.AccountService` has no
default; a wallet sign-in also needs `Console` and `ChainID`. A refusal
leaves the key unregistered, so the program removes `user.key` and the next
run registers a new one. After `ErrUnknownOutcome` the key may be
registered, so the file is kept: a later run loads `user.key` with
`loadKey` ([below](#reading-refusals)) and registers nothing. If that run
is refused `key_unknown`, delete `user.key` and run again. `loadKey` also
loads a key file `client register -user-key` saved. `register.BindEmail`
binds an email to the user a wallet signs in as, by a `code` callback, as
`client bind-email` does, and `register.UnbindEmail` removes one, as
`client unbind-email` does.

```go
func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	chainID, err := strconv.ParseUint(must("ZG_CHAIN_ID"), 10, 64)
	if err != nil {
		log.Fatalf("ZG_CHAIN_ID: %v", err)
	}

	key, err := loadKey("user.key")
	if errors.Is(err, fs.ErrNotExist) {
		cfg := register.Config{
			AccountService: must("ZG_ACCOUNT_SERVICE"),
			Account:        must("ZG_ACCOUNT"),
			Principal:      must("ZG_PRINCIPAL"),
			Name:           "storage-app",
		}
		in := register.SignIn{MgmtKey: must("ZG_MGMT_KEY")}
		if key, err = crypto.GenerateKey(); err != nil {
			log.Fatal(err)
		}
		if err := register.WriteKeyFile("user.key", key); err != nil {
			log.Fatal(err)
		}
		reg, err := register.Key(ctx, cfg, in, key)
		if errors.Is(err, register.ErrUnknownOutcome) {
			log.Fatalf("user.key is kept and may be registered: run again; if that run is refused key_unknown, delete user.key and run again: %v", err)
		}
		if err != nil {
			os.Remove("user.key") // refused: the key is not registered
			var ae *account.Error
			if errors.As(err, &ae) {
				log.Fatalf("the account service refused: %d %s: %s", ae.Status, ae.Code, ae.Message)
			}
			log.Fatal(err)
		}
		fmt.Printf("registered key %s (%s) in account %s as principal %s\n", reg.KeyID, reg.Address, reg.AccountID, reg.PrincipalID)
	} else if err != nil {
		log.Fatal(err)
	}
```

### Through a relayer

`relayclient.New` takes the relayer's URL (`https://`, or `http://` on this
machine), the key, and the signing domain: the chain id and StoragePayouts.
The domain is the app's own. Before its first signed call the client reads the
relayer's `/v1/info`, and refuses one naming another domain with
`relayclient.ErrDomainMismatch`, before anything is signed. A zero
`relayclient.Options` takes every default. A nil key makes a client of the
open calls alone: `Download`, `Open`, `Info` and `Prices`.

```go
	rc, err := relayclient.New(must("ZG_RELAYER"), key, relayauth.Domain{
		ChainID:           chainID,
		VerifyingContract: common.HexToAddress(must("ZG_STORAGE_PAYOUTS")),
	}, relayclient.Options{})
	if err != nil {
		log.Fatal(err)
	}

	data := []byte("hello, 0G Storage")
	fileID, m, err := rc.UploadFile(ctx, bytes.NewReader(data), int64(len(data)))
	if err != nil {
		fatal("upload", err)
	}
	dataHash, err := hex.DecodeString(m.DataHash)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("uploaded file %d, data hash %s\n", fileID, m.DataHash)

	var got bytes.Buffer
	if err := rc.Download(ctx, dataHash, &got); err != nil {
		fatal("download", err)
	}
	fmt.Printf("downloaded %d bytes\n", got.Len())

	for before := uint64(0); ; {
		page, err := rc.ListFiles(ctx, 100, before)
		if err != nil {
			fatal("list", err)
		}
		for _, f := range page.Files {
			fmt.Printf("file %d %x %d bytes, available %s\n", f.FileID, f.DataHash, f.FileSize, f.AvailableAt)
		}
		if page.Next == 0 {
			break
		}
		before = page.Next
	}

	s, err := rc.Standing(ctx)
	if err != nil {
		fatal("standing", err)
	}
	fmt.Printf("account %s: %s %s\n", s.AccountID, s.Verdict, s.Reason)
	if s.AllowanceMicros != nil {
		fmt.Printf("budgets leave %d micro-USD\n", *s.AllowanceMicros)
	}
```

| Call | Signed with the key | What it does |
|---|---|---|
| `UploadFile(ctx, r, size)` | yes | Uploads; answers the file id and a `transfer.Manifest` whose `DataHash` is hex. Content the account holds already is a dedup. Run again, it resumes. |
| `Download(ctx, dataHash, w)` | no | The free download: rate-capped, resumed when cut, checked against the data hash. |
| `Open(ctx, dataHash)` | no | A `transfer.File`, for its size and byte ranges. |
| `Hot()` | yes | A `transfer.FileReader` over hot nodes, billed per GiB ([below](#hot-downloads-from-go)). |
| `ListFiles(ctx, limit, before)` | yes | The account's available files, newest first; pass `Next` back until it is 0. |
| `Standing(ctx)` | yes | `serve` or `stop` with a `Reason` and `ResetsAt`, and `AllowanceMicros`, what the budgets and a sponsor's cap leave (nil when none is set), never the balance; `Payer`, the paying account's live balance, daily cost and runway, for an owner of an account that pays for itself alone (nil for anyone else). |
| `Delete(ctx, dataHash)` | yes | Deletes the account's file; a missing one wraps `transfer.ErrNoSuchFile`. |
| `Prices(ctx)` | no | The prices in effect, a `transfer.Prices`: storage per TiB-hour per copy, the copies, and hot downloads per GiB ([Costs](#costs)). |

`*relayclient.Client` is a `transfer.Files`, so `transfer.UploadObject`,
`DownloadObject` and `DeleteObject` store objects bigger than one file
through it. Calls wait out a busy relayer, a `429` or a `503`, for
`Options.Wait`, a minute by default.

### Hot downloads from Go

`Hot().Open` asks the relayer for a ticket, signed with the key, and reads
from the hot node it names, billed per GiB to the key's account. A node that
fails is left for the next, at most `Options.HotProviders` (3). A ticket
reads at most its file's size times the layout's `[hot] ticket_reads`, over
every stream on it, re-reads of the opened file included: a ticket spent
(`416 TICKET_EXHAUSTED`) after it brought bytes is renewed for the same node,
not counted as failing, and a fresh one refused so leaves the node. A ticket
counts toward the budgets at its cap from when it is issued. A hot read never
falls back on the free path: a refused ticket (the account's standing, or
no hot node) or every node failing is `relayclient.ErrHotUnavailable`, and
`Download` still serves the file free.

```go
	f, err := rc.Hot().Open(ctx, dataHash)
	if err == nil {
		var hot bytes.Buffer
		err = f.ReadRange(ctx, 0, f.Size(), &hot)
		if err == nil {
			fmt.Printf("hot download: %d bytes\n", hot.Len())
		}
	}
	if errors.Is(err, relayclient.ErrHotUnavailable) {
		report("hot download", err) // Download still serves it free
	} else if err != nil {
		fatal("hot download", err)
	}

	d, err := rc.Delete(ctx, dataHash)
	if errors.Is(err, transfer.ErrNoSuchFile) {
		log.Fatal("no such file of this account")
	} else if err != nil {
		fatal("delete", err)
	}
	fmt.Printf("deleted file %d at %s (now: %v), %d positions left to erase\n", d.FileID, d.DeletedAt, d.DeletedNow, d.Erasing)
}
```

### Reading refusals

`placement.RefusalOf` reads a refusal of the layout's the same way on both
paths: through a relayer, the `*relayclient.Error` rebuilds it. An account
refusal (`REFUSAL_REASON_ACCOUNT`) carries its account reason, the time it
lifts by itself when it does (`GetResetsAt`, 0 when not), and the console
where the account will be managed (`GetConsoleUrl`, not live yet). The
relayer's own reasons, `RATE_LIMITED` say, are only on the
`*relayclient.Error`, with its `Status`, `Reason`, `Retry` and
`RetryAfter`. [When something goes wrong](#when-something-goes-wrong) says
what each account reason asks.

```go
func report(what string, err error) {
	if r, ok := placement.RefusalOf(err); ok {
		if r.GetReason() == layoutv1.RefusalReason_REFUSAL_REASON_ACCOUNT {
			fmt.Printf("%s: account refusal %s (retry %v)", what, r.GetAccountReason(), r.GetRetry())
			if at := r.GetResetsAt(); at != 0 {
				fmt.Printf(", lifts at %s", time.Unix(at, 0).UTC())
			}
			fmt.Println()
			return
		}
		fmt.Printf("%s: refused %s (retry %v): %v\n", what, r.GetReason(), r.GetRetry(), err)
		return
	}
	var re *relayclient.Error
	if errors.As(err, &re) {
		fmt.Printf("%s: relayer %d %s (transient %v, retry after %s): %s\n", what, re.Status, re.Reason, re.Transient(), re.RetryAfter, re.Message)
		return
	}
	fmt.Printf("%s: %v\n", what, err)
}

func fatal(what string, err error) {
	report(what, err)
	os.Exit(1)
}

// loadKey reads a key file as register.WriteKeyFile and client register save
// it: "0x" and 64 hex digits.
func loadKey(path string) (*ecdsa.PrivateKey, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return crypto.HexToECDSA(strings.TrimPrefix(strings.TrimSpace(string(b)), "0x"))
}

func must(name string) string {
	v := os.Getenv(name)
	if v == "" {
		log.Fatalf("set %s", name)
	}
	return v
}
```

### The direct path

`transfer.DialLayout` dials the layout service and checks it against its
on-chain identity, `Options.LayoutServiceAddress` (the testnet table's
[Layout service identity](#testnet)). With
`Options.UserKey`, the key in hex, the connection is bound to the key, as
uploads, listing, standing and deletes need. A direct upload sends every chunk
to each of the R nodes from your machine. The direct calls name the user by
the key's address, and `transfer.GetPrices` reads the prices, as
`relayclient`'s `Prices` does through a relayer. As a function of the same program, for `main` to call with an open
file and its size:

```go
// direct uploads f, size bytes long, on the direct path and reads the prices.
func direct(ctx context.Context, key *ecdsa.PrivateKey, f *os.File, size int64) error {
	hexKey := hex.EncodeToString(crypto.FromECDSA(key)) // Options.UserKey: the key in hex
	opts := transfer.Options{UserKey: hexKey, LayoutServiceAddress: "0x829827341a449f9B23356fC5627747C756C20616"}
	conn, err := transfer.DialLayout("galileo-storage-v2-layout.0g.ai", opts)
	if err != nil {
		return err
	}
	defer conn.Close()
	c, err := transfer.NewClient(conn, opts)
	if err != nil {
		return err
	}
	defer c.Close()
	user := crypto.PubkeyToAddress(key.PublicKey).Hex()
	fileID, m, err := c.UploadFile(ctx, user, f, size)
	if err != nil {
		return err
	}
	fmt.Printf("uploaded file %d, data hash %s, directly\n", fileID, m.DataHash)
	prices, err := transfer.GetPrices(ctx, conn, opts)
	if err != nil {
		return err
	}
	fmt.Printf("storage %d micro-USD per TiB-hour per copy, %d copies; hot %d micro-USD per GiB\n",
		prices.StorageMicrosPerTiBHour, prices.Replicas, prices.HotMicrosPerGiB)
	return nil
}
```

`transfer.ListFiles`, `GetStanding` and `DeleteFile` take the same
connection and user; `transfer.DownloadByHash` needs no key.
