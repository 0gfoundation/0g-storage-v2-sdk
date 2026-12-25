// K1's record format: the magic and version a record starts with, its fixed
// header, and the bounds every record keeps (testdata/conformance/limits.json
// holds the numbers Go, Rust and TS share). Constants, never configuration.
export const KV_MAGIC = "ZGKV";
export const KV_VERSION = 1;
export const KV_HEADER_SIZE = 76;
export const KV_MIN_RECORD = 76;
export const KV_MAX_RECORD = 67108864;
export const KV_MAX_ENTRIES = 65536;
export const KV_MAX_KEY_SIZE = 1024;
export const KV_MAX_NAME_SIZE = 256;

// KV_BLIND is the snapshot of a record that read nothing (K5).
export const KV_BLIND = 2n ** 64n - 1n;

// KV_WHOLE_RECORD is the entry index of an error no single entry causes.
export const KV_WHOLE_RECORD = 0xffffffff;

// The codes a record carries: a write's kind, an op's code and the rights a
// grant or a revoke names (a bit set).
export const KV_WRITE = { put: 1, delete: 2 } as const;
export const KV_OP = { create: 1, grant: 2, revoke: 3, setPublic: 4, drop: 5 } as const;
export const KV_RIGHTS = { read: 1, write: 2, admin: 4 } as const;

// The node API's wire bounds: the most value bytes one Write data part or
// Get part carries, the most keys one Scan page returns, and the Deletable
// page the client asks for.
export const KV_MAX_PART_SIZE = 1 << 20;
export const KV_MAX_SCAN_LIMIT = 1000;
export const KV_DELETABLE_PAGE = 1000;
