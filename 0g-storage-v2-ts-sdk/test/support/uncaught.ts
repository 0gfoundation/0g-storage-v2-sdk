// uncaughtDuring runs run, waits settleMs more, and returns the exceptions
// nothing caught meanwhile: a Writable's late 'error' with no listener.
export async function uncaughtDuring(run: () => Promise<void>, settleMs = 300): Promise<string[]> {
  const uncaught: unknown[] = [];
  const spy = (e: unknown) => { uncaught.push(e); };
  const saved = process.listeners("uncaughtException");
  process.removeAllListeners("uncaughtException");
  process.on("uncaughtException", spy);
  try {
    await run();
    await new Promise((r) => setTimeout(r, settleMs));
  } finally {
    process.removeListener("uncaughtException", spy);
    for (const l of saved) process.on("uncaughtException", l);
  }
  return uncaught.map((e) => `${(e as NodeJS.ErrnoException).code ?? ""} ${(e as Error).message}`.trim());
}
