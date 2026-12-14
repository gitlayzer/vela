const { PGlite } = require("@electric-sql/pglite");
(async () => {
  const db = new PGlite(process.argv[2] || undefined);
  await db.waitReady;
  let pending = Buffer.alloc(0),
    messages = [];
  for await (const chunk of process.stdin) {
    pending = Buffer.concat([pending, chunk]);
    while (pending.length >= 5) {
      let n = pending.readUInt32BE(1) + 1;
      if (pending.length < n) break;
      const msg = pending.subarray(0, n);
      pending = pending.subarray(n);
      const type = String.fromCharCode(msg[0]);
      if (type === "X") {
        await db.close();
        return;
      }
      messages.push(msg);
      // WASM consumes all frontend COPY messages synchronously in a single call.
      if (type === "Q" && msg.includes(Buffer.from(" FROM STDIN (FORMAT binary)"))) continue;
      if ("SQHFcf".includes(type)) {
        const data = Buffer.concat(messages);
        messages = [];
        const reply = await db.execProtocolRaw(data, { syncToFs: false });
        if (reply.length > 0) process.stdout.write(Buffer.from(reply));
      }
    }
  }
  await db.close();
})().catch((e) => {
  console.error(e.message);
  process.exit(1);
});
