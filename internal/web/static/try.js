// The page /try: an ML-DSA-44 key made in the browser, the account it controls,
// and two operations of that account. mldsa44.js makes keys and signatures,
// /rpc sponsors and sends, the REST API says where an operation stands.
// The key stays in this page and in the file the visitor saves.
// all, get, num, say, load, state and drawSignature are those of site.js.

const at = (id) => document.getElementById(id);
const sleep = (ms) => new Promise((done) => setTimeout(done, ms));
const calm = matchMedia("(prefers-reduced-motion: reduce)"), phone = matchMedia("(max-width: 767px)");
const verifier = "0xdc1ccdcebaff06356563a85489f329dda01be18c";
const nothing = { create: "The account was not created.", replace: "The key was not replaced." };

// ---- What the page knows

let address = "", exists = false;
let number = 1;       // of the key in use, counted from the first
let file = null;      // the key file of that key, null without it
let hash = "";        // of the same key, as the account stores it
let busy = "";        // the operation at work: create or replace
let retry = null;     // what "Try again" does
let notice = "";      // stands in place of the line about the key
let wrong = false;    // the notice is about a mistake
const held = new Map();  // every key of this page by its hash: a replacement can be included after its reply was lost
const saved = new Set(); // hashes of the keys that are in a file

const cards = Object.fromEntries(all("[data-card]").map((el) => [el.dataset.card, {
  el,
  text: el.querySelector(".says").textContent,
  steps: Object.fromEntries(all("[data-step]", el).map((li) => [li.dataset.step, { li, name: li.querySelector("b").textContent, hint: li.querySelector("span").textContent }])),
}]));

function clear(card) {
  Object.assign(card, { says: "", failed: false, badge: "", hash: "", op: null, sent: null, next: null, began: 0 });
  for (const step of Object.values(card.steps)) Object.assign(step, { state: "wait", value: "", time: "", since: 0 });
}

// ---- What stands on it. show writes only what changed, each in its place.

const sign = (name) => at("signs").content.querySelector(`[data-name="${name}"]`).firstElementChild.cloneNode(true);

function element(tag, text, properties) {
  return Object.assign(document.createElement(tag), { textContent: text }, properties);
}
const quiet = (text) => element("span", text, { className: "dim" });
const link = (href, text, name = "lk") => element("a", text, { href, className: name, target: "_blank" });
const short = (s) => s.slice(0, 6) + "…" + s.slice(-4);

function hashText(value) {
  const span = element("span", short(value), { className: "mono" });
  span.dataset.tip = value;
  return span;
}

function put(el, value) {
  if (el.shown === value) return;
  el.shown = value;
  el.replaceChildren(...[value].flat());
}

// once keeps the nodes made for a value, so that put sees them as the same.
function once(el, key, make) {
  if (el.key === key) return;
  el.key = key;
  put(el, make());
}

const copyOf = (what, value) => {
  const button = sign("copy " + what);
  button.dataset.copy = value;
  return button;
};

function time(ms) {
  if (ms < 95) return Math.max(1, Math.round(ms)) + " ms";
  return ms < 9950 ? (ms / 1000).toFixed(1) + " s" : Math.round(ms / 1000) + " s";
}

function show() {
  put(at("address"), address || "New account");
  at("address").classList.toggle("addr", !!address);
  once(at("about"), address, () => address ? copyOf("address", address) : "No wallet or balance needed");
  put(at("number"), "Key " + number);
  once(at("key"), hash, () => hash ? [hashText(hash), copyOf("key", hash)] : "1,312 bytes");
  at("key").classList.toggle("dim", !hash);
  const kept = exists && saved.has(hash);
  once(at("where"), notice || kept, () => notice || (kept
    ? ["The key is only in this page and in the key file. ", link("/developers", "Use in code")]
    : "The key is only in this page and in the key file you save."));
  at("where").classList.toggle("bad", wrong);
  once(at("file"), !file ? "" : saved.has(hash) ? "saved" : "save",
    () => !file ? "Open key file" : saved.has(hash) ? [sign("saved"), "Key file saved"] : "Save key file");
  put(at("next"), retry && !busy ? "Try again" : exists && file || busy == "replace" ? "Replace key" : "Create account");
  const unsaved = exists && !!file && !kept && !busy; // the next step is to save the key
  at("file").classList.toggle("main", unsaved);
  at("next").classList.toggle("main", !unsaved);
  at("next").setAttribute("aria-disabled", !!busy);
  at("file").setAttribute("aria-disabled", !file && !!busy);
  Object.values(cards).forEach(showCard);
}

function showCard(card) {
  const { el, steps } = card, states = Object.values(steps).map((s) => s.state);
  put(el.querySelector(".says"), card.says || card.text);
  el.querySelector(".says").classList.toggle("bad", card.failed);
  once(el.querySelector(".acts"), card.badge, () => card.badge ? sign(card.badge) : "");
  const mark = states.includes("bad") ? "bad" : steps.include.state == "ok" ? "ok" : states.some((s) => s != "wait") ? "run" : "";
  once(get(`[data-tab=${el.dataset.card}] i`), mark, () => mark ? sign(mark) : "");
  for (const step of Object.values(steps)) {
    const { li } = step, [, name, value, took] = li.children;
    if (li.dataset.state != step.state) {
      li.dataset.state = step.state;
      li.firstElementChild.replaceWith(sign(step.state));
    }
    put(name, step.name);
    put(value, step.value || step.hint);
    value.className = step.value ? "" : "dim";
    const waited = Date.now() - step.since;
    put(took, step.time || (step.state == "run" && waited >= 1000 ? Math.floor(waited / 1000) + " s" : ""));
  }
}

function begin(card, id, value = "") {
  Object.assign(card.steps[id], { state: "run", value, time: "", since: Date.now() });
  show();
}

function done(card, id, value, ms = Date.now() - card.steps[id].since) {
  Object.assign(card.steps[id], { state: "ok", value, time: time(ms) });
  show();
}

// On a phone one of the two operations is shown: that at work, or the chosen one.
function open(kind) {
  for (const [k, card] of Object.entries(cards)) {
    card.el.classList.toggle("on", k == kind);
    get(`[data-tab=${k}]`).setAttribute("aria-pressed", k == kind);
  }
}

// ---- Bytes. Before there are any, each has a point.

const toBytes = (hex) => Uint8Array.from(hex.match(/[0-9a-f]{2}/gi), (b) => parseInt(b, 16));
const fill = (canvas, bytes) => { canvas.dataset.sig = btoa(String.fromCharCode(...bytes)); };

for (const canvas of all("canvas[data-bytes]")) fill(canvas, new Uint8Array(Number(canvas.dataset.bytes)));

// write draws bytes over those that are there, from the first to the last.
function write(canvas, bytes) {
  const from = Uint8Array.from(atob(canvas.dataset.sig), (c) => c.charCodeAt(0)), start = performance.now();
  canvas.bytes = bytes;
  (function next() {
    if (canvas.bytes != bytes) return;
    const n = calm.matches ? bytes.length : Math.min(bytes.length, Math.ceil(bytes.length * (performance.now() - start) / 700));
    from.set(bytes.subarray(0, n));
    fill(canvas, from);
    drawSignature(canvas);
    if (n < bytes.length) requestAnimationFrame(next);
  })();
}
const drawing = (card) => card.el.querySelector("canvas");
const wipe = (canvas) => write(canvas, new Uint8Array(Number(canvas.dataset.bytes)));

// ---- Refusals. The bundler's own words stand only where there are no better ones.

function refusal(error) {
  if (error.word) return error;
  let code, text = "";
  for (let e = error; e; e = e.cause) if (e.code < -1000) [code, text] = [e.code, e.details || e.message];
  const no = (word, says, again = false) => ({ word, says, again }), most = text.match(/at most (\d+)/)?.[1];
  if (!code) return no("No answer", "No answer from the network.", true);
  if (/too many requests/.test(text)) return { ...no("Too many requests", "Too many requests. Try again in a minute.", true), last: true };
  if (/busy/.test(text)) return no("Busy", "The bundler is busy.", true);
  if (/used up/.test(text)) return no("Used up", "The sponsorship of the day is used up. More follows within 24 hours.");
  if (/new accounts a day/.test(text)) return no(`Limit of ${most}`, `${most} accounts were created from this connection in a day. The next one can follow within 24 hours.`);
  if (/operations a day|operations of the day/.test(text)) return no("Limit of the day", "All sponsored operations of the day are used. More follow within 24 hours.");
  if (/above what is sponsored/.test(text)) return no("Fees too high", "The fees of the network are above what is sponsored.");
  if (code == -32601) return no("Not available", "The bundler sponsors no operations at present.");
  return no("Refused", `Refused: ${text}.`);
}

// ask repeats a request that found the bundler busy or got no answer. Sent
// again, an operation is the same operation: the bundler knows it by its hash.
async function ask(card, id, request) {
  for (let n = 1; ; n++) {
    begin(card, id);
    try {
      return await request();
    } catch (error) {
      const no = refusal(error);
      if (!no.again || no.last || n == 3) throw no;
      for (let s = 3 * n; s; s--) {
        Object.assign(card.steps[id], { value: no.word, since: Date.now() });
        card.says = `${no.says} Next attempt in ${s} s.`;
        show();
        await sleep(1000);
      }
      card.says = "";
    }
  }
}

function stop(kind, id, no, then = nothing[kind]) {
  const card = cards[kind];
  Object.assign(card.steps[id], { state: "bad", value: no.word, time: "" });
  Object.assign(card, { failed: true, says: `${no.says} ${then}` });
  busy = "";
  show();
  say(card.says);
}

// ---- The account

const kit = import(get("[data-kit]").dataset.kit);
kit.catch(() => {}); // told when it is needed
let chain, bundler;
async function start() {
  const m = await kit;
  chain ||= m.createClient({ chain: m.qms, transport: m.http() });
  bundler ||= m.createBundlerClient({
    client: chain,
    transport: m.http(location.origin + "/rpc", { retryCount: 0, timeout: 30000 }),
    paymaster: true,
    userOperation: { estimateFeesPerGas: m.sponsoredFees },
  });
  return m;
}

// hold remembers a key and returns its hash, which stands in the data that
// creates an account with it.
function hold(m, key, of) {
  const id = "0x" + m.keyFile({ key, factory: of.factory }).factoryData.slice(74, 138);
  held.set(id, of);
  root.dataset.busy = ""; // site.js does not reload a page that holds a key
  return id;
}

function use(id) {
  const key = held.get(id) || null;
  if (id != hash) {
    if (key) kit.then((m) => write(at("public"), m.fromSeed(toBytes(key.mldsaSeed)).publicKey));
    else wipe(at("public"));
  }
  hash = id;
  file = key;
}

// look asks the chain for the account: signer() and epoch(), which each new key raises.
async function look() {
  await start();
  const read = (data) => chain.request({ method: "eth_call", params: [{ to: address, data }, "latest"] });
  const [signer, epoch] = await Promise.all([read("0x238ac933"), read("0x900cf0cf")]);
  exists = signer.length > 2;
  if (!exists) return;
  number = Number(epoch) + 1;
  use("0x" + signer.slice(130, 194));
  const wei = await chain.request({ method: "eth_getBalance", params: [address, "latest"] });
  put(get("[data-fig=balance]"), [(Number(wei) / 1e18).toLocaleString("en-US", { maximumSignificantDigits: 4 }), element("small", "QMS")]);
}

async function name(value) {
  address = value;
  history.replaceState(null, "", "#" + address);
  const { body } = await load("/try?part=mark&q=" + address.toLowerCase());
  if (address != value) return;
  body.firstElementChild.id = "mark";
  at("mark").replaceWith(body.firstElementChild);
}

// ---- An operation

async function run(kind) {
  const card = cards[kind];
  clear(card);
  wipe(drawing(card));
  card.began = Date.now();
  if (kind == "replace") {
    card.steps.key.name = "Key " + (number + 1);
    card.steps.sign.hint = "2,420 bytes, by key " + number;
  }
  [busy, retry, notice, wrong] = [kind, null, "", false];
  open(kind);
  if (phone.matches) get(".mine").scrollIntoView({ block: "start", behavior: calm.matches ? "auto" : "smooth" });
  let id = "key";
  try {
    const m = await ask(card, id, start);
    if (file && await ask(card, id, () => went(kind))) return await recall();
    let ms = performance.now();
    const key = kind == "create" && file ? null : m.generate();
    card.next = key && kind == "create" ? m.keyFile({ key }) : file;
    const next = key ? hold(m, key, card.next) : hash;
    ms = performance.now() - ms;
    if (kind == "create" && key) {
      use(next);
      name(card.next.account).catch(() => {});
    }
    done(card, id, hashText(next), ms);

    id = "pay";
    const request = await ask(card, id, async () => {
      let calls = [{ to: file.account }];
      if (kind == "replace") {
        ({ file: card.next, calls } = await m.replaceKey(chain, file, key));
        held.set(next, card.next);
      }
      return bundler.prepareUserOperation({ account: await m.toAccount(chain, file), calls });
    });
    done(card, id, link("/address/" + request.paymaster.toLowerCase(), "SponsorPaymaster"));

    id = "sign";
    const { account, ...op } = request;
    ms = performance.now();
    op.signature = await account.signUserOperation(request);
    ms = performance.now() - ms;
    card.sent = { ...op, entryPointAddress: account.entryPoint.address };
    done(card, id, signed(kind), ms);
    write(drawing(card), toBytes(op.signature.slice(2)));
    // The file of the next key comes before the operation that puts it in use.
    if (kind == "replace" && saved.has(hash)) save(next, number + 1);
  } catch (error) {
    retry = () => run(kind);
    return stop(kind, id, refusal(error));
  }
  await send(kind);
}

const signed = (kind) => kind == "create" ? "2,420 bytes" : ["2,420 bytes", quiet(`, by key ${number}`)];

// went asks the chain whether an earlier operation did it: one whose reply was lost.
async function went(kind) {
  const known = hash;
  await look();
  return known != hash || kind == "create" && exists;
}

async function send(kind, again = false) {
  const card = cards[kind];
  [busy, retry, card.says, card.failed] = [kind, null, "", false];
  try {
    if (again && await ask(card, "accept", () => went(kind))) return await recall();
    card.hash = await ask(card, "accept", () => bundler.sendUserOperation(card.sent));
  } catch (error) {
    const no = refusal(error);
    retry = no.again ? () => send(kind, true) : () => run(kind);
    return stop(kind, "accept", no, no.word == "No answer" ? "The operation can still be included." : undefined);
  }
  card.badge = "pending";
  done(card, "accept", operationLink(card.hash));
  begin(card, "include", quiet("Waiting for a block"));
  say("Operation accepted");
  follow(kind);
}

function operationLink(id) {
  const a = link("/op/" + id, short(id), "lk mono");
  a.dataset.tip = id;
  return a;
}

async function api(path) {
  const response = await fetch("/api/v1/" + path, { signal: AbortSignal.timeout(10000) });
  if (!response.ok && response.status != 404) throw new Error(response.status);
  return response.json();
}

// follow asks for an operation until it is final or given up.
async function follow(kind) {
  const card = cards[kind], id = card.hash;
  while (card.hash == id) {
    await sleep(card.op ? 3000 : 1500);
    let found = {};
    try { found = await api("operations/" + id); } catch {} // asked again
    if (card.hash != id) return;
    const op = found.operations?.[0], gone = /dropped|failed/.test(found.pool?.state);
    if (op && !card.op) {
      card.op = op;
      if (op.outcome != "success") return refused(kind, op);
      included(kind, op);
    } else if (gone) {
      const life = found.pool.reason?.match(/^not included within \d+ minutes/);
      card.badge = "dropped";
      retry = () => run(kind);
      return stop(kind, "include", { word: "Dropped", says: life ? "N" + life[0].slice(1) + "." : "Dropped before inclusion." });
    } else if (found.pool?.state == "sent" && !card.op) {
      card.steps.include.value = quiet("Sent in a bundle");
    }
    if (card.op && op?.finalized) {
      done(card, "final", "Two blocks later");
      if (!card.began) { // sent before this page was opened
        card.steps.final.time = "";
        return show();
      }
      card.says = `Finalized after ${time(Date.now() - card.began)}. ` +
        (kind == "create" ? "The account exists. A paymaster paid the fee." : `Key ${number - 1} no longer signs for this account.`);
      show();
      return say(card.says);
    }
    if (op && !outdated) { // an outdated page no longer hears what is finalized
      const left = op.blockNumber - state.finalized > 1 ? 2 : 1; // the state of the page is some seconds old
      card.steps.final.value = quiet(left + (left > 1 ? " blocks" : " block") + " to go");
    }
    show();
  }
}

const inBlock = (op) => ["Block ", link("/block/" + op.blockNumber, num(op.blockNumber))];
const checked = (kind, by) => [kind == "create" ? "2,420 bytes" : "2,420 bytes, by key " + by, link("/address/" + verifier, "MLDSA44Verifier", "by")];

function included(kind, op) {
  const card = cards[kind];
  card.badge = "success";
  card.steps.sign.value = checked(kind, number);
  exists = true;
  if (kind == "replace") {
    number++;
    use([...held].find(([, of]) => of == card.next)[0]);
  }
  measure(kind, op);
  if (op.blockNumber > state.head) poll(); // so that the latest block is not an earlier one
  busy = "";
  done(card, "include", inBlock(op));
  begin(card, "final");
  say(`${card.el.ariaLabel} included in block ${num(op.blockNumber)}`);
}

function refused(kind, op) {
  const card = cards[kind];
  card.badge = op.outcome == "failed" ? "failed" : "reverted";
  retry = () => run(kind);
  const took = Date.now() - card.steps.include.since;
  stop(kind, "include", { word: "", says: `${op.outcome == "failed" ? "Failed" : "Reverted"}${op.reason ? ": " + op.reason : ""}.` });
  Object.assign(card.steps.include, { value: inBlock(op), time: time(took) });
  show();
}

// measure puts the gas of the visitor's own operations in place of the medians.
function measure(kind, op) {
  if (!op.validationGas) return;
  const own = (name, gas) => {
    const el = get(`[data-fig=${name}]`);
    el.classList.remove("all");
    put(el, num(gas));
  };
  own(kind == "create" ? "setup" : "next", op.actualGasUsed - op.validationGas);
  own("check", op.validationGas);
}

// ---- An account that was there before the page: from the index, without the
// times that only the page that sent its operations has.

async function recall() {
  busy = "";
  show();
  const { operations } = await api(`operations?sender=${address.toLowerCase()}&outcome=success&limit=100`);
  const full = async (o) => (await api("operations/" + o.userOpHash)).operations[0];
  const first = operations.findLast((o) => o.factory);
  if (first) present("create", await full(first));
  if (number > 1) {
    for (const o of operations.filter((o) => !o.factory).slice(0, 5)) {
      const op = await full(o);
      if (!op.userOperation.callData.includes("b67c23c3")) continue; // replaceKeys
      present("replace", op);
      break;
    }
  }
  open(number > 1 ? "replace" : "create");
  show();
}

function present(kind, op) {
  const card = cards[kind], { steps } = card, inUse = kind == "replace" || number == 1;
  clear(card);
  Object.assign(card, { hash: op.userOpHash, op, badge: "success" });
  steps.key.name = "Key " + (kind == "create" ? 1 : number);
  steps.key.value = inUse ? hashText(hash) : quiet("Replaced");
  steps.pay.value = op.paymaster ? link("/address/" + op.paymaster, "SponsorPaymaster") : "Paid by the account";
  steps.sign.value = checked(kind, number - 1);
  steps.accept.value = operationLink(op.userOpHash);
  steps.include.value = inBlock(op);
  for (const step of Object.values(steps)) step.state = "ok";
  write(drawing(card), toBytes(op.userOperation.signature.slice(2)));
  measure(kind, op);
  if (op.finalized) steps.final.value = "Two blocks later";
  else {
    begin(card, "final");
    follow(kind);
  }
}

// ---- Key files

function save(id = hash, n = number) {
  const url = URL.createObjectURL(new Blob([JSON.stringify(held.get(id), null, 2) + "\n"], { type: "application/json" }));
  element("a", "", { href: url, download: `cupel-${address.slice(0, 10)}-key-${n}.json` }).click();
  setTimeout(() => URL.revokeObjectURL(url), 5000);
  saved.add(id);
  show();
  say("Key file saved");
}

function tell(text, bad = false) {
  [notice, wrong] = [text, bad];
  show();
  say(text);
}

async function read(chosen) {
  let of;
  try {
    const m = await start();
    if (chosen.size > 8192) throw new Error();
    of = m.readKeyFile(await chosen.text());
    if (of.chainId != m.qms.id) throw new Error();
    const id = hold(m, m.fromSeed(toBytes(of.mldsaSeed)), of);
    saved.add(id);
    if (address != of.account) await name(of.account);
    await visit();
    if (!exists) use(id); // it was saved before the account was created
    else if (hash != id) return tell(`This file does not hold the key in use, key ${number}.`, true);
    tell("");
  } catch (error) {
    tell(of ? "No answer from the network. Open the file again." : "This file is not a key file of an account on QMS Testnet.", true);
  }
}

// visit shows the account of the address with what the chain and the index know.
async function visit() {
  await look();
  if (exists) await recall();
}

// ---- The two buttons

at("next").addEventListener("click", () => {
  if (busy) return;
  if (retry) return retry();
  if (exists && file) return run("replace");
  if (exists) { // an account without its key stays as it is; this is a new one
    [exists, number, hash] = [false, 1, ""];
    clear(cards.replace);
    wipe(drawing(cards.replace));
  }
  run("create");
});
at("file").addEventListener("click", () => {
  if (file) save();
  else if (!busy) at("pick").click();
});
at("pick").addEventListener("change", (e) => {
  if (e.target.files[0]) read(e.target.files[0]);
  e.target.value = "";
});
all("[data-tab]").forEach((tab) => tab.addEventListener("click", () => open(tab.dataset.tab)));
addEventListener("beforeunload", (e) => {
  if ([...held.keys()].some((id) => !saved.has(id))) e.preventDefault();
});

Object.values(cards).forEach(clear);
// After a deploy site.js leaves the parts of a page as they are, and a page that
// holds a key is not reloaded: its latest block is asked for here.
let asked = "";
async function keepLatest() {
  const head = get("[data-head]").textContent;
  if (!outdated || head == asked) return;
  asked = head;
  try {
    offer(at("latest"), await load("/?part=latest"));
    release();
  } catch {} // the next block asks again
}
setInterval(() => {
  if (document.hidden) return;
  show();
  keepLatest();
}, 1000);
if (/^#0x[0-9a-f]{40}$/i.test(location.hash)) {
  name(location.hash.slice(1)).then(visit)
    .then(() => tell(exists ? "The key is no longer in this page. Open its key file to replace the key." : "This account does not exist yet. Open its key file to create it."))
    .catch(() => tell("No answer from the network.", true));
}
show();
