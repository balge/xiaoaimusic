// One QuickJS VM per job. Only serialized messages cross the WebAssembly boundary.
import { getQuickJS } from "quickjs-emscripten";
import readline from "node:readline";
import crypto from "node:crypto";
import zlib from "node:zlib";
const vm = (await getQuickJS()).newContext();
vm.runtime.setMemoryLimit(64 * 1024 * 1024);
vm.runtime.setMaxStackSize(1024 * 1024);
let deadline = Date.now() + 28000;
vm.runtime.setInterruptHandler(() => Date.now() > deadline);
function send(x) {
  process.stdout.write(JSON.stringify(x) + "\n");
}
function run(s) {
  const result = vm.evalCode(s);
  if (result.error) {
    result.error.dispose();
    send({ error: "script" });
    process.exit(1);
  }
  result.value.dispose();
  const jobs = vm.runtime.executePendingJobs();
  if (jobs.error) {
    jobs.error.dispose();
    process.exit(1);
  }
}
const bridge = vm.newFunction("bridge", (raw) => {
  const { kind, args: a } = JSON.parse(vm.getString(raw));
  let result;
  try {
    switch (kind) {
      case "request":
      case "ready":
      case "result":
      case "error":
        send({ [kind]: a });
        break;
      case "delay":
        setTimeout(
          () => run("trigger(" + Number(a[0]) + ")"),
          Math.min(12000, Math.max(1, Number(a[1]))),
        );
        break;
      case "bytes":
        result = Array.from(Buffer.from(a[0], a[1]));
        break;
      case "string":
        result = Buffer.from(a[0]).toString(a[1]);
        break;
      case "md5":
        result = crypto
          .createHash("md5")
          .update(Buffer.from(a[0]))
          .digest("hex");
        break;
      case "random":
        result = Array.from(crypto.randomBytes(Math.min(65536, a[0])));
        break;
      case "zlib":
        if (
          [
            "inflate",
            "inflateRaw",
            "deflate",
            "deflateRaw",
            "gzip",
            "gunzip",
          ].includes(a[0])
        )
          result = Array.from(
            zlib[a[0] + "Sync"](Buffer.from(a[1]), {
              maxOutputLength: 2097152,
            }),
          );
        break;
      case "aes": {
        const c = crypto.createCipheriv(
          a[1],
          Buffer.from(a[2]),
          a[3] ? Buffer.from(a[3]) : null,
        );
        result = Array.from(
          Buffer.concat([c.update(Buffer.from(a[0])), c.final()]),
        );
        break;
      }
      case "rsa":
        result = Array.from(
          crypto.publicEncrypt(
            {
              key: crypto.createPublicKey({ key: String(a[1]), format: "pem" }),
              padding: crypto.constants.RSA_PKCS1_PADDING,
            },
            Buffer.from(a[0]),
          ),
        );
        break;
    }
  } catch {
    result = null;
  }
  return vm.newString(JSON.stringify(result ?? null));
});
vm.setProp(vm.global, "bridge", bridge);
bridge.dispose();
function bootstrap() {
  const invoke = (kind, ...args) =>
    JSON.parse(bridge(JSON.stringify({ kind, args })));
  const arr = (x) => (typeof x === "string" ? x : Array.from(x || []));
  const buf = (x) => new Uint8Array(x);
  const buffer = {
    from: (v, enc) => buf(invoke("bytes", arr(v), enc)),
    bufToString: (v, enc) => invoke("string", arr(v), enc),
  };
  const crypto = {
    md5: (v) => invoke("md5", arr(v)),
    randomBytes: (n) => buf(invoke("random", n)),
    aesEncrypt: (data, mode, key, iv) =>
      buf(invoke("aes", arr(data), mode, arr(key), iv && arr(iv))),
    rsaEncrypt: (data, key) => buf(invoke("rsa", arr(data), key)),
  };
  const zlib = {};
  for (const k of [
    "inflate",
    "inflateRaw",
    "deflate",
    "deflateRaw",
    "gzip",
    "gunzip",
  ])
    zlib[k] = async (d) => buf(invoke("zlib", k, arr(d)));
  const cbs = new Map();
  let seq = 0,
    listener;
  globalThis.console = {
    log() {},
    warn() {},
    error() {},
    info() {},
    debug() {},
  };
  globalThis.setTimeout = (fn, ms, ...args) => {
    let n = ++seq;
    cbs.set(n, () => fn(...args));
    invoke("delay", n, ms);
    return n;
  };
  globalThis.clearTimeout = (n) => cbs.delete(n);
  globalThis.trigger = (n, ...args) => {
    const fn = cbs.get(n);
    cbs.delete(n);
    if (fn) fn(...args);
  };
  globalThis.lx = {
    version: "2.0.0",
    env: "desktop",
    currentScriptInfo: { name: "LX", version: "1.0.0" },
    EVENT_NAMES: {
      request: "request",
      inited: "inited",
      updateAlert: "updateAlert",
    },
    utils: { buffer, crypto, zlib },
    on: (event, fn) => {
      if (event === "request") listener = fn;
    },
    send: async (event, payload) => {
      if (event === "inited")
        invoke(
          "ready",
          payload?.status !== false,
          Object.keys(payload?.sources || {}),
        );
    },
    request: (url, options, cb) => {
      const n = ++seq;
      cbs.set(n, (err, res) =>
        cb(err ? new Error("network") : null, res, res?.body),
      );
      invoke("request", n, String(url), options);
      return () => cbs.delete(n);
    },
  };
  globalThis.resolveSong = async (data) => {
    try {
      let r = await listener(data);
      invoke("result", typeof r === "string" ? r : r?.url);
    } catch {
      invoke("error", "resolve");
    }
  };
}
run("(" + bootstrap.toString() + ")()");
for await (const line of readline.createInterface({ input: process.stdin })) {
  const job = JSON.parse(line);
  if (job.script) run(job.script);
  else if (job.song) {
    deadline = Date.now() + 12500;
    run("resolveSong(" + JSON.stringify(job.song) + ")");
  } else {
    deadline = Date.now() + 12500;
    run("trigger(..." + JSON.stringify(job.response) + ")");
  }
}
