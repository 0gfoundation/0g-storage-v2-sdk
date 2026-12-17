// A counter in a KV stream, through a guarded instance. Build the package,
// then run the script against it:
//   npm run build
//   ZG_KV_ADDRESS=kv.example.com:7600 ZG_KV_INSTANCE=0x<operator> ZG_USER_KEY=user.key node --experimental-strip-types examples/kv.ts
// The key file holds a storage key of the instance's account whose level
// allows creating streams (manage); a write-level key may run the counter
// on a stream that exists. ZG_KV_CA, when set, is the PEM file of a private
// CA's roots.
import { Code, KvAbortError, KvClient, KvLevelError, RefusedError, StorageError, streamId } from "@0glabs/0g-storage-v2-ts-sdk";

const address = process.env.ZG_KV_ADDRESS;
const instanceAddress = process.env.ZG_KV_INSTANCE;
const userKey = process.env.ZG_USER_KEY;
const ca = process.env.ZG_KV_CA;
if (!address || !instanceAddress || !userKey) throw new Error("set ZG_KV_ADDRESS, ZG_KV_INSTANCE and ZG_USER_KEY");

// One client per process, reused by every call; it connects on the first.
const kv = await KvClient.dial({ address, instanceAddress, userKey, ...(ca && { ca }) });
try {
  const stream = streamId(instanceAddress, "counters");
  try {
    await kv.getStream(stream);
  } catch (e) {
    if (!(e instanceof StorageError && e.code === Code.NotFound)) throw e;
    try {
      // The creator is the stream's admin, not a writer: it makes itself one.
      const info = await kv.createStream("counters");
      await kv.grantWriter(stream, info.creatorPrincipal);
    } catch (c) {
      if (c instanceof KvLevelError) console.log(`this key's level is ${c.level}; creating a stream needs ${c.needs}`);
      throw c;
    }
  }
  // runTxn runs the function again on a conflict, at a snapshot that holds
  // the commit it conflicted with.
  const commit = await kv.runTxn(async (t) => {
    const v = await t.get(stream, "hits");
    const n = v.found ? Number(new TextDecoder().decode(v.value)) : 0;
    t.put(stream, "hits", String(n + 1));
  });
  const hits = new TextDecoder().decode((await kv.get(stream, "hits", { at: commit })).value);
  console.log(`hits ${hits} at commit ${commit}`);
  for await (const e of kv.scan(stream, { prefix: "hit", at: commit })) {
    console.log(new TextDecoder().decode(e.key), e.inline ? new TextDecoder().decode(e.value) : `${e.size} bytes`);
  }
} catch (e) {
  if (e instanceof KvAbortError && e.outcome === "REFUSED") console.log(`the layout refused the commit: ${e.refusal?.reason}`);
  if (e instanceof RefusedError) console.log(`the layout refused the call: ${e.reason}`);
  throw e;
} finally {
  kv.close();
}
