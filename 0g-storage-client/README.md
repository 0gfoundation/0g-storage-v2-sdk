# 0G Storage client

`client` uploads files to a 0G Storage v2 network, downloads them back, and
deletes them.
Every file is chunked, written to R storage nodes, and identified by its
**data hash**, a Merkle root over its chunks that `upload` prints and every
other command accepts. Downloads check each chunk against that hash, so a bad
copy is skipped, never returned.

Uploads are paid in USD by the account your key is registered in, at the
0G account service. Downloads are read from hot nodes through a relayer,
for a price per GiB billed to the file's account: a key reads its own
account's files, and anyone reads the files an account publishes or shares
([Share and publish](#share-and-publish)), billed to that account, unless it
published them for each reader to pay.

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
(Apple silicon). Each holds `client` and `kvload`, the KV store's shell
tool ([its README](../0g-storage-kv/README.md#kvload)).

```bash
v=v0.7.0 p=linux-amd64
curl -fLO https://github.com/0gfoundation/0g-storage-v2-sdk/releases/download/$v/0g-storage-$v-$p.tar.gz
curl -fLO https://github.com/0gfoundation/0g-storage-v2-sdk/releases/download/$v/SHA256SUMS
grep "$p.tar.gz" SHA256SUMS | sha256sum -c      # macOS: | shasum -a 256 -c
tar -xzf 0g-storage-$v-$p.tar.gz && cd 0g-storage-$v-$p
```

On macOS, a binary downloaded with a browser rather than `curl` is
quarantined: `xattr -d com.apple.quarantine client` lets it run.

Or build it from source, with Go 1.25 or newer:

```bash
git clone --branch v0.7.0 https://github.com/0gfoundation/0g-storage-v2-sdk
cd 0g-storage-v2-sdk/0g-storage-client
go build -o client ./cmd/client
```

`./client version` prints the release a downloaded binary is from; a binary
built from source prints `dev`.

To use the client library in your own Go module: `transfer` uploads and
downloads, `relayclient` goes through the relayer, and `register` registers
your storage key and writes its key file:

```bash
go get github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer@v0.7.0
go get github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/relayclient@v0.7.0
go get github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/register@v0.7.0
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

A user made by a wallet sign-in has no email. It needs none, but the account
service warns only by email before an unpaid account's files are erased, so
`register` says it once:

```bash
# client: register: no email is bound: no warning comes before unpaid files are erased (client balance shows from when); bind one with client bind-email -wallet-key wallet.key -email <address>
```

`client bind-email` binds one: it signs in with the wallet, as
`register -wallet-key` does, and the account service mails a code to the
address. An email sign-in with a new address cannot do it: it makes a new
user.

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
`no_such_login`, and a user's last login that signs in `last_login`. Once an
account's last email goes, nobody is warned any more, until one is bound.

## 2. Fund your account

The account pays in USD. On the testnet, 0G funds the account: send your
0G contact the account id `register` printed.
There is no self-serve top-up yet. Before it holds data it needs a balance
that covers the runway of what it would then hold (`runway`,
[Costs](#costs)); with no funds left (`no_funds`), it takes nothing new and
deletes nothing until it is topped up, and its files may be erased after a
grace period. `balance` prints your key's standing, signed with your key:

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
- **`stopped (<reason>)`**: it takes nothing new and deletes nothing, for
  that reason, with `, until <time>` (UTC) when the stop lifts by itself, as
  a budget's does at its period's end. A stop for `no_funds` adds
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
- **`unpaid since <time>: its files may be erased from <time> on`** (UTC):
  the balance that pays for the account is below zero. A top-up to zero or
  above before then keeps the files. Every key of the account sees this line.
- **`no email is bound: …`**: the account service emails an account's owners
  and billing managers when it goes unpaid and again before its files may be
  erased, but only those with an email login. Here none has one.
- **`prices: …`**: the prices in effect ([Costs](#costs)), from the relayer
  or, on the direct path (`-relayer ""`), the layout.

## 3. Upload

```bash
./client upload -user-key user.key -file photo.jpg
# client: upload: fileId=12 available: chunks=3 dataHash=<hash>
```

Keep the `dataHash`. The upload also writes `photo.jpg.manifest.json` (or the
path in `-manifest`), which holds the file's size, data hash and chunk
hashes. You don't need it: `download -hash` finds the file by itself.

Uploading content that is already stored in your key's account writes
nothing and reports `dedup`. An interrupted upload resumes where it stopped when you
run the same command again.

## 4. Check a file

```bash
./client file-status -user-key user.key -hash <hash>
./client file-status -user-key user.key -file 12     # by fileId
```

It answers your account's own files only: by hash, your file holding an
available copy; by id, also an upload that has not finished (`PENDING`), and
when the upload began and finished (`submittedAt`, `availableAt`, in UTC; `availableAt=-` while it is
pending).

`./client hash -file photo.jpg` prints a file's data hash without uploading
it.

## 5. Download

```bash
./client download -user-key user.key -hash <hash> -out photo.jpg
./client download -user-key user.key -object <id> -out disk.img
./client download -grant <grant> -hash <hash> -out photo.jpg            # a share link's grant
./client download -owner <account id> -hash <hash> -out photo.jpg       # a public file its account pays for
```

`-out` appears only once the whole file is downloaded and checked. A file
is read by one of three readers:

- **a key** (`-user-key`): its own account's files, whichever of its keys
  uploaded them, and public files;
- **a grant** (`-grant`): the file or object it was shared for, until it
  expires: the `grant=` that [`share`](#share-and-publish) prints, which a
  share link carries as `?grant=`;
- **neither**: a public file [its account pays for](#share-and-publish).
  One whose readers pay needs `-user-key`, whose account it is charged to.

`-owner`, the account a public link names as `?owner=`, reads that account's
public copy when several published the same bytes.

Without `-user-key` the download is anonymous: grants, and public files an
account pays for, only. Any other file is `not found, or not readable with
this key or grant`.

A download reads from hot nodes, caches run by storage providers, through
the relayer: fast, and billed to the file's account per GiB served, at the
network's hot price ([Costs](#costs)), whoever reads, or to your own for a
public file whose readers pay. Each file, an
object's pieces included, takes a ticket the relayer answers for the hot
node to read it from, asked with your key's signature or unsigned. If that
node fails, the download moves to the next one and carries on from the
byte it reached, trying at most three. The whole file is checked against
its hash, as any download is. A first ticket answered `NO_HOT_NODE`, as
from a restarted layout, is asked again: the download waits up to 3
minutes for a live hot node. A node's `429`, a reader already running 8
downloads on it, is waited out for its `Retry-After` on the same ticket,
as long; `HOT_BUSY`, too many outside readers of the file's owner being
admitted, or the owner not admissible just now, is retried.

Each ticket reads at most its file's size times the layout's `[hot]
ticket_reads` (2 on the testnet), over every download on it; past that the
node refuses it `416 TICKET_EXHAUSTED`. The download then asks a new ticket
for the same node when the spent one had brought bytes, which does not count
among the three, and moves to the next node when not. A ticket counts toward
the paying account's budgets and balance at its cap from when it is
issued, so a budget that covers one read of the file but not two refuses
it; the bill counts only the bytes served.

A download is refused while your account takes nothing new
(`402 ACCOUNT <reason>`, followed by a line saying what to do, as
[below](#when-something-goes-wrong)), when a file's owner, or the account
paying for its downloads, cannot pay for a reader from outside the file's
account (`402 OWNER_CANNOT_PAY`), or when no hot node can serve it
(`503 NO_HOT_NODE`). The download then stops and says so: there is no other
path to read the file by.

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
./client download -user-key user.key -object <id> -out disk.img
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
`delete -object` reads the list from a hot node, billed as a download, so
it needs what a download needs: a key with `read` off is refused
`limit_read`, and nothing is deleted. Then it deletes every piece, then the
list.
One interrupted leaves the list, and running it again finishes it.

## 7. List files

```bash
./client list -user-key user.key -limit 2
# client: list: fileId=14 dataHash=<hash> size=1024 availableAt=2026-11-07T08:00:00Z visibility=private
# client: list: fileId=12 dataHash=<hash> size=2048 availableAt=2026-11-06T09:30:00Z visibility=public paidBy=readers
# client: list: more: -before 12
```

It lists your account's available files, whichever of its keys uploaded
them, newest first, a page at a time (100 by default, `-limit` up to 1000);
pass the `-before` it prints for the next page. The listing is private: the
key proves itself, signing the relayer's request or binding the direct
connection, and lists its own account's files only. Uploads still in
progress and deleted files are not listed. Each line ends with the file's
visibility: `visibility=private`, `visibility=public`, or
`visibility=object`, public as an object, its pieces too. A public one says
who pays for its downloads too: `paidBy=<account id>`, or `paidBy=readers`
when each reader does.

## Share and publish

Your account's files are private. Two ways let others read one: a share
link, whose downloads your account pays for, and a publish, which says who
pays:

```bash
./client share -user-key user.key -hash <hash>                 # -expires 1h; 24h by default, at most 168h
# grant=<grant>
# link=https://galileo-storage-v2-relayer.0g.ai/v1/files/<hash>?grant=<grant>
# expiresAt=2026-12-18T10:00:00Z
./client end-links -user-key user.key -hash <hash>
# client: end-links: 0x<hash>: links signed at or before 2026-12-17T10:05:00Z no longer open it (file 12)

./client publish -user-key user.key -hash <hash>
# client: publish: 0x<hash> is public (file 12, account <account id>): each reader pays for its own downloads
# client: publish: a reader runs client download -hash <hash> -owner <account id> -user-key <its key>
./client publish -user-key user.key -hash <hash> -paid-by owner
# client: publish: 0x<hash> is public (file 12, account <account id>): the account pays for its downloads
# link=https://galileo-storage-v2-relayer.0g.ai/v1/files/<hash>?owner=<account id>
./client publish -user-key user.key -object -hash <id>
./client unpublish -user-key user.key -hash <hash>
# client: unpublish: 0x<hash> is private (file 12)
./client upload -user-key user.key -file photo.jpg -public -paid-by owner
```

- **`share`** signs a read grant with your key, on your machine, and prints
  it and its link: whoever holds either downloads that one file
  (`download -grant`, or the link in a browser) until it expires. With
  `-object` it shares an object, its pieces too. Share an object only if
  you built it: an app sharing what its users uploaded uses `share`, never
  `share -object`, since a crafted piece list's last piece can name, and
  bill your account for, any one of its files. A link is a bearer: keep it
  as you would the file.
- **`end-links`** ends every link of the file signed so far, by any key of
  the account. Tickets already handed out serve until they expire, within
  an hour. Through a relayer the cutoff is your clock's: if it is behind
  the deployment's, `client: end-links: warning: …` says by how much, and
  links signed in that gap still open the file.
- **`publish`** makes the file downloadable by anyone, by its hash
  (`download -owner`). Each reader pays for its own downloads, so each needs
  a key of an account that can pay: without one the download is refused
  `READER_PAYS`, so the file has no link. With **`-paid-by owner`** your
  account pays for them all, a reader needs no key, and through a relayer it
  prints the link; so may [another account](#another-account-pays). Publish
  again to change who pays. `-object` publishes an
  object, its pieces too. `unpublish` makes it private again: no new reader
  gets a ticket. `upload -public` publishes what it stored, and takes
  `-paid-by owner` too; a publish that fails leaves the file stored and
  private (`… is stored and private: publish: …`), and the same upload run
  again publishes it.
- A link opened in a browser redirects to a hot node, and the bytes it
  gets are unverified; `client download` checks every byte.

Publishing, sharing and ending links need your key's `read` and `publish`
flags (`storage.publish`): turning `publish` off is the only thing that
keeps a key from spending the account's money on outside readers. The
account pays for those of what it shares, and of what it publishes with
`-paid-by owner`, with no cap, in no member's budget; they show in its
usage as one line whose member is the account's own id. Only the account
budget, its funds or making the file private stop scripted downloads, and
reaching the budget stops the account's own downloads and uploads too: set
an account budget, publish what outsiders may hammer from an account of its
own, and keep private what they should not download. The budget and free
balance must cover the caps of 2 hours of outside tickets, twice the file's
size each, or readers are refused `OWNER_CANNOT_PAY` early: a 1 GiB file
opened by 1,000 viewers an hour holds about 4 TiB of caps.

### Another account pays

An account pays for another's public file once one of its keys has signed
that it does:

```bash
# The paying account, once the file is stored:
./client pay-for -user-key payer.key -hash <hash> -owner <account id>
# client: pay-for: account <payer's id> pays for the downloads of 0x<hash> of account <account id> once that account publishes it with this agreement, within 15 minutes:
# agreement=<agreement>

# The file's account:
./client publish -user-key user.key -hash <hash> -paid-by <agreement>
# client: publish: 0x<hash> is public (file 12, account <account id>): account <payer's id> pays for its downloads
# link=https://galileo-storage-v2-relayer.0g.ai/v1/files/<hash>?owner=<account id>

# The paying account, whenever it likes:
./client stop-paying -user-key payer.key -hash <hash> -owner <account id>
# client: stop-paying: 0x<hash>: your account pays for its downloads no more: each reader pays for its own
```

- **An agreement** is for one file of one account, or with `-object` for one
  object and its pieces, and is used once, within 15 minutes. A publish whose
  agreement does not hold is refused `PAYER_SIGNATURE_INVALID` and changes
  nothing: run `pay-for` again. `upload -public` takes none: publish the file
  once it is stored.
- **It sets no limit.** The paying account pays for every download, as an
  owner does with `-paid-by owner`, until it runs `stop-paying`, or the file
  is published again or made private. An agreement not used yet can't be
  taken back: it works until 15 minutes after it was signed. Nothing lists
  the files the account pays for: keep what you sign.
- Both of its commands need a key with the `read` and `publish` flags on.

## Labels and upload grants

```bash
./client upload -user-key user.key -file report.pdf -label inbox
./client file-status -user-key user.key -hash <hash> -label inbox
./client delete -user-key user.key -hash <hash> -label inbox -expect-file-id 12

./client grant -user-key user.key -grantee <account id> -label inbox -daily-cap 1073741824
# client: grant: <account id> may upload label="inbox" for this key's account, at most 1073741824 bytes a UTC day (granted at 2026-12-24T09:00:00Z)
./client grants -user-key user.key
./client upload -user-key writer.key -file report.pdf -owner <account id> -label inbox
./client revoke -user-key user.key -grantee <account id> -label inbox
./client uploads -user-key user.key -label inbox

./client grant-log-reader -user-key user.key -reader <account id> -label zg-kv
# client: grant-log-reader: <account id> may list, settle and read this key's account's uploads label="zg-kv", billed to it (granted at 2026-12-24T09:00:00Z)
./client log-readers -user-key user.key
./client revoke-log-reader -user-key user.key -reader <account id> -label zg-kv
```

- **`-label`** gives a file a label, text of at most 32 bytes. The same
  content under another label, or none, is a file of its own. `file-status`
  and `delete` take the label of the file they name by hash;
  `-expect-file-id` deletes that file alone. Every other verb that names a
  file by hash (`download`, `share`, `publish`, `unpublish`, `end-links`,
  objects) and `list` see unlabelled files only: `uploads` lists a label's
  files.
- **`grant`** lets the `-grantee` account's keys upload, under `-label`
  (unlabelled uploads without it), files your account owns and pays for, at
  most `-daily-cap` bytes a UTC day (0, the default: uncapped). Granted
  again, the cap is replaced. Only a key of an owner or admin of the
  account manages its grants: `grant`, `revoke` and `grants`. `revoke`
  stops new uploads; what the grantee uploaded stays yours. `grants`
  prints each grant, its cap and the bytes admitted under it today.
- **`upload -owner <account id>`** uploads for that account under its grant:
  the file is the owner's, on its bill; its keys and its log readers of the
  label list it, and only its keys delete it. Without a grant for the label it is refused `NO_UPLOAD_GRANT`; past
  the day's cap, `UPLOAD_GRANT_CAP` until 00:00 UTC. A refusal of the
  owner's account reaches you worded for the owner: tell them.
- **`uploads -label`** prints a page of your account's uploads under the
  label in position order, unfinished ones included, each with its file
  id, status, size, data hash and uploader; its last line says where the
  next page starts (`-from`), the account's state and the registry id.
- **`grant-log-reader`** makes the `-reader` account your account's log
  reader of `-label` (never empty): the reader's keys, each with
  `storage.read`, list your account's uploads of the label, settle them and
  download them through hot nodes, billed to your account, with no cap but
  your account's budgets and funds. A KV node's account is one: grant it
  `zg-kv` for the node to replay your KV streams. Only a key of an owner or
  admin of the account manages its log readers. `revoke-log-reader` ends
  it: from then on the reader's keys list, settle and get tickets for none
  of the label's uploads. `log-readers` prints each reader, label and when
  it was granted. A reader's key lists the owner's uploads directly, with
  the library's `transfer.Client.ListUploads` naming the owner; without
  the grant it is refused `NOT_A_LOG_READER`.

## Through a relayer

On the testnet, `upload`, `download`, `delete`, `list`, `balance`,
`share`, `publish`, `unpublish`, `end-links`, `grant`, `revoke`, `grants`,
`grant-log-reader`, `log-readers`, `revoke-log-reader` and `uploads` go
through the testnet's
relayer by default, over HTTPS: `https://galileo-storage-v2-relayer.0g.ai`.
`-relayer <url>` names another; `-relayer ""` takes the direct path, which
`download` and `delete -object` have not, as they read through a relayer,
nor `share`, whose link names one. A direct `publish` prints no link. With `-layout` given at all, even the
testnet's, any other verb goes direct unless `-relayer` names a relayer.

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

- **Files are private to their account.** Only its keys download them,
  unless it publishes or shares them, and the storage nodes serve a read
  only on a ticket the layout mints. Storage
  providers and hot node operators hold the bytes in plaintext, and a hot
  provider sees every file that is downloaded: encrypt before uploading what
  they must not see.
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
| `email_required` | This deployment requires an email before an account holds data (off by default, on the testnet too): an owner or billing manager binds an email login. A user `client register -wallet-key` made runs `client bind-email -wallet-key wallet.key -email <address>` ([above](#1-register-a-key)). Otherwise it is bound at the account service, from their own session, sent as `Authorization: Bearer <session>`: `POST /v1/me/logins/email/start` with `{"address"}` mails a code, then `POST /v1/me/logins` with `{"kind": "email", "address", "code"}`. |
| `account_budget`, `principal_budget`, `key_budget` | That budget is spent, until the time the line names if it resets. At the account service, an owner or billing manager raises `account_budget` or `principal_budget`; the key's own principal, an owner or admin raises `key_budget`. |
| `sponsor_ending` | The sponsorship paying for the account is handing back, and funding the account lifts nothing until it ends: an owner or billing manager leaves it at the account service (`POST /v1/sponsorships/{id}/leave`). |
| `sponsor_cap` | The sponsor's cap for the account is spent, until the time the line names. |
| `limit_<name>` | The flag `<name>` (`upload`, `delete`, `hot` or `read`) is off for the account, the principal or the key: an owner or admin turns it on at the account service. |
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
| `not found, or not readable with this key or grant: pass -user-key with a key of the account that uploaded it, or -grant with a grant shared for it` (from `download`) | No file with that hash that your key's account holds, that the grant was shared for, or that is public. Check `-hash`, `-user-key` and `-grant`. |
| `OWNER_CANNOT_PAY`, then `the file's owner, or the account paying for its downloads, cannot pay now (its funds, a budget, its storage.hot or its standing): only that account can change it` (from `download`) | You read from outside the file's account, and its owner, or who pays for it, is stopped. Try later, or ask the owner. |
| `PAYER_SIGNATURE_INVALID` (from `publish`) | The `-paid-by` agreement does not hold: the message says why. The paying account runs `client pay-for` again, for this file, your account, and `-object` if you publish with it. |
| `READER_PAYS`, then `each reader pays for this file's downloads: pass -user-key with a key of your account, which the download is charged to` (from `download`) | You read a public file without a key, and its readers pay for it. |
| `READ_GRANT_INVALID` or `READ_GRANT_EXPIRED`, then `the -grant does not open this file: check it was shared for this -hash or -object and has not expired` (from `download`) | Ask for a new link. |
| `HOT_BUSY` (from `download`) | Too many outside readers of the file's owner were being admitted, or the owner could not be admitted just then, or who pays for the file was changing; the client retried it for a minute. Run it again. |
| `no hot download … 402 ACCOUNT …` (from `download`) | Your account takes nothing new; the next line says why and what to do, [above](#when-something-goes-wrong). |
| `no hot download … NO_HOT_NODE`, or `hot nodes tried: 3` | No hot node can serve the file now. Run it again later. |
| `501 Unimplemented` (from `download`) | The deployment runs no hot storage, so it serves no downloads. |
| `416 TICKET_EXHAUSTED` (from `download`) | The hot download's ticket has read all the bytes it allows. The client renews it for the same node itself, so a download only fails on it when a node refuses a fresh ticket so, in `hot nodes tried: 3`: run it again. |
| `piece N of M … is not stored` (from `download -object`) | The object's upload has not finished, or its delete has begun. Run the upload again to finish it. |
| `the relayer names another signing domain` | `-chain-id` or `-payouts` is not the chain or StoragePayouts of the deployment the relayer serves; the message names both. Nothing was signed: set them to that deployment's. |
| `relayclient: 401 AUTHORIZATION_…` | The relayer or the layout refused your signature: your clock is more than 15 minutes off, or the relayer and the layout disagree on the signing domain, which its operator must fix. |
| `authtls: server binding is … want …` | The server at `-layout` is not the expected layout service; check `-layout`, or pass the deployment's `-service-address`. |

## Other flags

| Flag | Commands | |
|---|---|---|
| `-layout <address>` | upload, hash, file-status, delete, list, balance | the layout service, for a deployment other than the testnet: `host`, `host:port`, `https://host` or `https://host:port`, the port 443 when absent |
| `-service-address <0x…>` | upload, hash, file-status, delete, list, balance | the layout service's on-chain identity, `StoragePayouts.layoutServiceSigner()`, for a deployment other than the testnet |
| `-insecure-transport` | upload, hash, file-status, delete, list, balance | plaintext, no identity check: local development only |
| `-object` | upload | store the file as an object, whatever its size ([above](#objects-bigger-than-one-file)) |
| `-public` | upload | publish what it stored ([above](#share-and-publish)) |
| `-paid-by owner` | publish, upload with `-public` | your account pays for the file's downloads, not each reader ([above](#share-and-publish)) |
| `-owner <account id>`, `-label <text>` | upload | upload for another account under its grant, and under a label ([above](#labels-and-upload-grants)) |
| `-label <text>` | file-status, delete, grant, revoke, grant-log-reader, revoke-log-reader, uploads | the label of the file named by hash, of the grant, or of the uploads listed |
| `-expect-file-id <id>` | delete | delete that file alone |
| `-grantee <account id>`, `-daily-cap <bytes>` | grant, revoke | the account granted, and the most bytes a UTC day (grant only; 0 is uncapped) |
| `-reader <account id>` | grant-log-reader, revoke-log-reader | the account made, or no longer, a log reader |
| `-from <position>`, `-limit <n>` | uploads | where the page starts, and the most uploads it lists |
| `-grant <grant>`, `-owner <account id>` | download | read with a share link's grant, or a public file named by its account ([above](#5-download)) |
| `-object` | share, publish | share or publish the object with id `-hash`, its pieces too |
| `-expires <duration>` | share | how long the grant lasts: 24h by default, at most 168h |
| `-object <id>` | download, delete | the object to download or delete, in place of `-hash` |
| `-relayer <url>` | upload, download, delete, list, balance, share, publish, unpublish, end-links, grant, revoke, grants, grant-log-reader, log-readers, revoke-log-reader, uploads | go through a relayer ([above](#through-a-relayer)): the testnet's by default; empty is the direct path, which `download`, `delete -object` and `share` have not |
| `-chain-id <id>`, `-payouts <0x…>` | upload, download, delete, list, balance, share, publish, unpublish, end-links, grant, revoke, grants, grant-log-reader, log-readers, revoke-log-reader, uploads | the chain id and StoragePayouts relayed requests are signed under, for a deployment other than the testnet |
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
| `-rpc-timeout <duration>` | upload | deadline of each chunk transfer |
| `-min-transfer-rate <B/s>` | upload | the slowest link a chunk is given time for |

`./client <command> -h` lists every flag of a command.

## Go library

The CLI is built on three packages a Go app can use as well:
[Install](#install) has the `go get` lines. A Node.js app uses the
[TS SDK](../0g-storage-v2-ts-sdk/README.md).

- `register` makes and registers a storage key, as `client register` does.
- `relayclient` goes through a relayer: upload, hot download, list,
  standing, delete, share and publish.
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
open calls alone: `Info` and `Prices`.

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
| `Hot()` | with a key | A `transfer.FileReader` over hot nodes, billed per GiB ([below](#hot-downloads-from-go)); a client without a key reads anonymously. |
| `HotWith(relayclient.Access{Grant, Owner, FileID})` | with a key | `Hot()` with a read grant or an owner sent on every ticket ask, and a file id: one file of the owner's, as its keys and its log readers read a labelled file. |
| `ListFiles(ctx, limit, before)` | yes | The account's available files, newest first; pass `Next` back until it is 0. |
| `Standing(ctx)` | yes | `serve` or `stop` with a `Reason` and `ResetsAt`, and `AllowanceMicros`, what the budgets and a sponsor's cap leave (nil when none is set), never the balance; `UnpaidSince` and `ReclaimAt`, while the account is unpaid, since when and from when its files may be erased (zero times otherwise); `EmailBound`, whether anyone is warned by email before that; `Payer`, the paying account's live balance, daily cost and runway, for an owner of an account that pays for itself alone (nil for anyone else). |
| `Delete(ctx, dataHash)` | yes | Deletes the account's file; a missing one wraps `transfer.ErrNoSuchFile`. |
| `UploadFileAs(ctx, r, size, transfer.As{Owner, Label})` | yes | `UploadFile` for another account under its grant (`Owner`, empty for the key's own) and under a label. |
| `DeleteFile(ctx, label, dataHash, expectedFileID)` | yes | `Delete` of the file under a label, and with `expectedFileID` that file alone. |
| `GrantUpload(ctx, grantee, label, dailyByteCap)` | yes | Grants the grantee uploads under the label for the account; an owner's or admin's key. |
| `RevokeUpload(ctx, grantee, label)` | yes | Revokes it; answers whether there was one. |
| `ListUploadGrants(ctx)` | yes | Every grant the account made, with the bytes admitted today. |
| `ListUploads(ctx, label, from, limit)` | yes | A page of the account's uploads under the label in position order, unfinished ones included. |
| `GrantLogReader(ctx, reader, label)` | yes | Makes the reader account the account's log reader of the label; an owner's or admin's key. |
| `RevokeLogReader(ctx, reader, label)` | yes | Revokes it; answers whether there was one. |
| `ListLogReaders(ctx)` | yes | Every log reader the account made. |
| `SetPublic(ctx, dataHash, public, payer...)` | yes | Publishes the account's file, or makes it private. Each reader pays for its own downloads, with `transfer.OwnerPays` the account for them all, or with another account's agreement that account. Answers a `Published`: its visibility, the account that pays (`PaidBy`, empty for each reader) and, while an account pays, its `Link`, `?owner=` the account. |
| `PublishObject(ctx, objectID, payer...)` | yes | Publishes an object, its pieces too; pays and answers as `SetPublic`. |
| `PayForDownloads(ctx, owner, dataHash, object)` | yes, locally | Agrees that the key's account pays for the downloads of `owner`'s file, or object: the payer `SetPublic` or `PublishObject` takes, within 15 minutes. Its `String` passes it on as text, which `relayauth.ParsePayer` reads. |
| `StopPaying(ctx, owner, dataHash)` | yes | The key's account pays for that file no more; answers whether it was paying. |
| `EndLinks(ctx, dataHash)` | yes | Ends every link of the file signed so far; answers the cutoff. A clock behind the deployment's is warned of through `Options.Warn`. |
| `Share(ctx, dataHash, expiresIn)` | yes, locally | Signs a read grant and answers a `Link`: `Grant`, `URL` (`?grant=`), `ExpiresAt`. `expiresIn` 0 is `Options.ShareExpiry` (24 hours by default); past 7 days it is `relayclient.ErrShareExpiry`, nothing signed. |
| `ShareObject(ctx, objectID, expiresIn)` | yes, locally | `Share` for an object, its pieces too: only for objects you built. |
| `Prices(ctx)` | no | The prices in effect, a `transfer.Prices`: storage per TiB-hour per copy, the copies, and hot downloads per GiB ([Costs](#costs)). |

`*relayclient.Client` is a `transfer.Files`, so `transfer.UploadObject` and
`DeleteObject` store and delete objects bigger than one file through it, and
`Hot()` is the `transfer.FileReader` that `DownloadObject` reads an object's
list and pieces through, and `DeleteObject` its list. Calls wait out a busy
relayer, a `429` or a `503`, for `Options.Wait`, a minute by default.

### Hot downloads from Go

`Hot().Open` asks the relayer for a ticket, signed with the key, and reads
from the hot node it names, billed per GiB to the key's account for its own
files and for a public file whose readers pay, else to the file's account. A
client made without a key asks anonymously, for links and the public files
an account pays for only. `HotWith` sends a read grant
or an owner (`?owner=` of a public link) with each ask, and an object's
pieces are asked for with its list. A node that fails is left for the next,
at most `Options.HotProviders` (3) failures. A node that gives no answer and
is named again, as the layout does for a reader from outside the file's
account, is waited out uncounted, and a node's `429` is waited out on the
same ticket, each for `Options.HotWait` (3 minutes); so is a first ticket
answered `NO_HOT_NODE`, as from a restarted layout. A ticket
reads at most its file's size times the layout's `[hot] ticket_reads`, over
every download on it, re-reads of the opened file included: a ticket spent
(`416 TICKET_EXHAUSTED`) after it brought bytes is renewed for the same node,
not counted as failing, and a fresh one refused so leaves the node. A ticket
counts toward the budgets at its cap from when it is issued. A hot read is
the only download: a refused ticket (the account's standing, or no hot node)
or every node failing is `relayclient.ErrHotUnavailable`, which a later run
may get past, and a deployment that runs no hot storage, which serves no
downloads, is `relayclient.ErrNoDownloads`. An owner who cannot pay for
a reader from outside its account is `relayclient.ErrOwnerCannotPay`, a
public file its readers pay for, read without a key, a `*relayclient.Error`
whose `Reason` is `READER_PAYS`, and a file the key, grant or owner may not
read `transfer.ErrNoSuchFile`. A `ReadRange` of the whole
file is checked against its data hash; one of part of it trusts the hot
node, which checked each chunk when it filled its cache.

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
		report("hot download", err) // a later run may read it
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
connection and user. There is no direct download: every read, and an
object delete's read of its list, goes through a relayer's `Hot()`.
