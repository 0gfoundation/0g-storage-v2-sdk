# 0G Storage v2 SDK

The SDKs and the command-line client of 0G Storage v2: Go and TypeScript
libraries that register a storage key, upload, download, list, share,
publish and delete files, a Go SDK and a TypeScript client of the
transactional key-value store, and the `client`, `kvload` and `zg_kv`
binaries on the
[Releases page](https://github.com/0gfoundation/0g-storage-v2-sdk/releases).

| Directory | Holds |
|---|---|
| [`0g-storage-client`](0g-storage-client/README.md) | the `client` CLI and the Go client library: `transfer`, `relayclient` and `register` |
| [`0g-storage-kv`](0g-storage-kv/README.md) | the Go SDK of the transactional KV store, `sdk`, and `kvload` |
| [`0g-storage-kv/instance`](0g-storage-kv/instance/README.md) | the reference of `zg_kv`, the KV instance: its configuration, with every key in `kv.example.toml`, sizing and metrics (docs only: the instance ships as a binary) |
| `0g-storage-common` | the Go packages both share: the wire types and gRPC stubs, the layout and placement, signing |
| [`0g-storage-v2-ts-sdk`](0g-storage-v2-ts-sdk/README.md) | the TypeScript SDK for Node.js, with a client of a KV instance, on npm as `@0glabs/0g-storage-v2-ts-sdk` |

`go.work` ties the three Go modules together for a build in a clone of
this repository; `go get` and `go install` ignore it and take the modules
by their tags.

Each release of 0G Storage v2 copies these from its source repository as
one commit here, so this repository has no history of its own and a change
made here is overwritten by the next release: report problems as issues.

## Install

Go, 1.25 or newer:

```bash
go get github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/transfer@latest
go get github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/relayclient@latest
go get github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-client/register@latest
go get github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk@latest   # the KV SDK
```

TypeScript, Node.js 22.12 or newer:

```bash
npm i @0glabs/0g-storage-v2-ts-sdk
```

Releases are numbered vMAJOR.MINOR.PATCH, the same for every part: the Go
modules are tagged `0g-storage-common/vX.Y.Z`, `0g-storage-kv/vX.Y.Z` and
`0g-storage-client/vX.Y.Z`, and the npm package is `X.Y.Z`. Under 0.x a
minor release may break the CLI, the SDKs or what they speak to, and a patch
release does not, so pin the release you build against (`@vX.Y.Z` for Go,
`@X.Y.Z` for npm).

## Binaries

Each release on the
[Releases page](https://github.com/0gfoundation/0g-storage-v2-sdk/releases)
has one archive per platform, `0g-storage-vX.Y.Z-OS-ARCH.tar.gz`, and
`SHA256SUMS`, the archives' SHA-256 hashes:

| Archive | Holds |
|---|---|
| `linux-amd64` | `client`, `kvload`, `zg_kv` (the KV instance), `LICENSE` |
| `linux-arm64` | `client`, `kvload`, `LICENSE` |
| `darwin-amd64` (Intel Mac) | `client`, `kvload`, `LICENSE` |
| `darwin-arm64` (Apple silicon) | `client`, `kvload`, `LICENSE` |

The client README's [Install](0g-storage-client/README.md#install) downloads
one and checks it, or builds `client` from source.

## Guides

- [The client](0g-storage-client/README.md): register a key, fund the
  account, upload, download, share, publish and delete with the CLI, and
  the Go library.
- [The KV store](0g-storage-kv/README.md): run your own `zg_kv` instance on
  the testnet and use it from Go; [`zg_kv`'s reference](0g-storage-kv/instance/README.md)
  has every configuration key, sizing and metrics.
- [The TS SDK](0g-storage-v2-ts-sdk/README.md): the same from Node.js,
  [a client of a KV instance](0g-storage-v2-ts-sdk/README.md#kv-a-client-of-a-kv-instance),
  and the relayer's HTTP API for a browser or any other language.

## License

MIT: see [LICENSE](LICENSE).
