// The page /try: an ML-DSA-44 key made in the browser, the account it controls,
// and three operations of that account. mldsa44.js makes keys and signatures,
// /rpc sponsors and sends, the REST API says where an operation stands.
// The private key stays in this page and in the file the visitor saves.
// all, get, num, say, load, state and drawSignature are those of site.js.

const at = (id) => document.getElementById(id);
const sleep = (ms) => new Promise((done) => setTimeout(done, ms));
const calm = matchMedia("(prefers-reduced-motion: reduce)"), phone = matchMedia("(max-width: 767px)");
const replaceKeys = "0xb67c23c3"; // the function of the account
const sponsors = ["0xfb18d10d985d634d2a539144eab7348ed030843e", "0xd9591c3d386ee885a1589b69731f80e72f02a8ee"]; // each a SponsorPaymaster
const nothing = { create: "The account was not created.", call: "The call was not made.", replace: "The key was not replaced." };

// What the page knows

let address = "", exists = false;
let called = false;   // the account has made a call
let number = 1;       // of the key in use, counted from the first
let file = null;      // the key file of that key, null without it
let hash = "";        // of the same key, as the account stores it
let busy = "";        // the operation at work: create, call or replace, or read while an account is
let notice = "";      // stands in place of the line about the key
let wrong = false;    // the notice is about a mistake
const held = new Map();  // every key of this page by its hash: a replacement can be included after its reply was lost
const saved = new Set(); // hashes of the keys that are in a file
const made = new Set();  // hashes of the keys this page made
const seen = new Set();  // hashes of the next keys whose file the visitor has found

const cards = Object.fromEntries(all("[data-card]").map((el) => [el.dataset.card, {
  el,
  text: el.querySelector(".says").textContent,
  median: [...get(`[data-fig=${el.dataset.card}]`).childNodes],
  gas: get(`[data-fig=${el.dataset.card}] + svg rect`).getAttribute("width"),
  steps: Object.fromEntries(all("[data-step]", el).map((li) => [li.dataset.step, { li, name: li.querySelector("b").textContent, hint: li.querySelector("span").textContent }])),
}]));

function clear(card) {
  Object.assign(card, { says: "", failed: false, badge: "", hash: "", op: null, sent: null, next: null, began: 0, retry: null, press: "" });
  for (const step of Object.values(card.steps)) Object.assign(step, { state: "wait", value: "", time: "", since: 0 });
  wipe(drawing(card));
}

// What stands on it. show writes only what changed, each in its place.

const words = { run: "In progress", ok: "Done", bad: "Failed" }; // what the mark of a state says, unseen
function sign(name) {
  const el = at("signs").content.querySelector(`[data-name="${name}"]`).firstElementChild.cloneNode(true);
  if (words[name]) {
    el.setAttribute("role", "img");
    el.setAttribute("aria-label", words[name]);
  }
  return el;
}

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
    ? ["The private key is only in this page and in the key file. ", link("/developers#start", "Use in code")]
    : "The private key is only in this page and in the key file you save."));
  at("where").classList.toggle("bad", wrong);
  once(at("file"), !file ? "" : saved.has(hash) ? "saved" : "save",
    () => !file ? "Open key file" : saved.has(hash) ? [sign("saved"), "Key file saved"] : "Save key file");
  const ready = exists && !!file, { create, call, replace } = cards;
  put(at("next"), (ready ? call : create).retry && !busy ? "Try again" : !ready ? "Create account" : called ? "Call again" : "Make a call");
  // One button is filled, the next step: to save the key or open its file, to
  // call, to replace the first key once it has signed a call, and to call with
  // the new one.
  const main = !busy && replace.press ? "replace" : address && !(file && saved.has(hash)) && !(create.retry && !busy) ? "file"
    : busy ? (busy == "replace" ? busy : "next") : ready && (replace.retry || number == 1 && call.op && !call.retry) ? "replace" : "next";
  put(at("replace"), !busy && replace.press || "Replace key");
  for (const id of ["file", "next", "replace"]) at(id).classList.toggle("main", id == main);
  at("next").setAttribute("aria-disabled", !!busy);
  at("replace").setAttribute("aria-disabled", !!busy || !ready);
  at("file").setAttribute("aria-disabled", !file && !!busy);
  if (!call.began && !call.op) label("call");
  if (!replace.began && !replace.op) label("replace");
  Object.values(cards).forEach(showCard);
}

// label names the key an operation brings or uses, and who signs. The next key
// signs too, in the call data of its replacement.
function label(kind, by = number) {
  const { key, sign } = cards[kind].steps, next = kind == "replace" && by + 1;
  key.name = "Key " + (next || by);
  sign.hint = next ? `By keys ${by} and ${next}` : "By key " + by;
  sign.bytes = next ? ["2 × 2,420 bytes", quiet(", both keys")] : ["2,420 bytes", quiet(", by key " + by)];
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

// Where there is room for one operation only, it is that at work or the chosen one.
function open(kind) {
  for (const [k, card] of Object.entries(cards)) {
    card.el.classList.toggle("on", k == kind);
    get(`[data-tab=${k}]`).setAttribute("aria-pressed", k == kind);
  }
}

// Bytes. Before there are any, each has a point.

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

// Refusals. The bundler's own words stand only where there are no better ones.

function refusal(error) {
  if (error.word) return error;
  const no = (word, says, again = false) => ({ word, says, again });
  if (/another recovery key/.test(error.message)) return no("Not replaced", "The chain names another recovery key than the key file.");
  let code, text = "";
  for (let e = error; e; e = e.cause) if (e.code < -1000) [code, text] = [e.code, e.details || e.message];
  const most = text.match(/at most (\d+)/)?.[1];
  if (!code) return no("No response", "No response from the network.", true);
  if (/too many requests/.test(text)) return { ...no("Too many requests", "Too many requests. Try again in a minute.", true), last: true };
  if (/deposit too low/.test(text)) return no("Not available", "Sponsorship is not available right now.");
  if (/busy|pool is full|operations in the pool$/.test(text)) return no("Busy", "The bundler is busy.", true);
  if (/does not respond|temporarily unavailable/.test(text)) return no("No response", "The bundler does not respond.", true);
  if (/no blocks/.test(text)) return no("No new blocks", "QMS Testnet is not producing blocks right now.");
  if (/paused/.test(text)) return no("Paused", "The bundler is paused.");
  if (/used up/.test(text)) return no("Used up", "Today's sponsorship budget is used up. More is available within 24 hours.");
  if (/new accounts a day/.test(text)) return no(`Limit of ${most}`, `Limit of ${most} new accounts a day per IP address reached. More are possible within 24 hours.`);
  if (/operations a day/.test(text)) return no(`Limit of ${most}`, `Limit of ${most} sponsored operations a day per IP address reached. More are possible within 24 hours.`);
  if (/operations for today/.test(text)) return no("Daily limit", `This account has used its ${text.match(/its (\d+)/)?.[1]} sponsored operations for today. More are possible within 24 hours.`);
  if (/above what is sponsored/.test(text)) return no("Fees too high", "Network fees are above the sponsored limit.");
  if (code == -32601) return no("Not available", "Sponsorship is not available right now.");
  return no("Rejected", `Rejected: ${text}.`);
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
      say(`${no.says} Trying again.`);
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

// The next key is in a file before it is in use. No browser tells a page whether
// it stored a file, so the visitor looks for it, and only then presses Continue.
function hand(next) {
  const card = cards.replace, n = number + 1, name = element("a", fileName(n, next), { href: "#", className: "lk" });
  name.addEventListener("click", (e) => {
    e.preventDefault();
    save(next, n);
  });
  save(next, n);
  const says = element("span", `Key ${n} downloads as `);
  says.append(name, ". If it is in your downloads, press Continue. If not, press its name.");
  let last = Date.now();
  const retry = () => {
    const soon = Date.now() - last < 1000; // a double click or a held key is still the press before
    last = Date.now();
    if (soon) return;
    seen.add(next);
    run("replace");
  };
  Object.assign(card.steps.key, { state: "wait", time: "" });
  Object.assign(card, { says, press: "Continue", retry });
  busy = "";
  show();
  say(says.textContent);
}

// The account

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

const scheme = get(".held-key .tag"), verifier = scheme.getAttribute("href");
function use(id, by = verifier) {
  const key = held.get(id) || null;
  if (id != hash) {
    if (key) kit.then((m) => write(at("public"), m.fromSeed(toBytes(key.mldsaSeed)).publicKey));
    else wipe(at("public"));
  }
  hash = id;
  file = key;
  scheme.href = by;
}

// look asks the chain for the account: signer() and epoch(), which each new key raises.
async function look() {
  await start();
  const [signer, epoch] = await Promise.all([view(address, "0x238ac933"), view(address, "0x900cf0cf")]);
  exists = signer.length > 2;
  if (!exists) return;
  number = Number(epoch) + 1;
  use("0x" + signer.slice(130, 194), "/address/0x" + signer.slice(26, 66));
  await funds();
}

async function name(value) {
  [address, called] = [value, false];
  balance(0, [0n, 0n]);
  cards.call.text = firstCall;
  history.replaceState(null, "", "#" + address);
  show();
  const { body } = await load("/try?part=mark&q=" + address.toLowerCase());
  if (address != value) return;
  body.firstElementChild.id = "mark";
  at("mark").replaceWith(body.firstElementChild);
}

// The call: the account claims kUSDC and swaps some for kUSDT. The next
// call swaps back, the one after that swaps again.

const kUSDC = "0x5c903c36e3fa2620c3ac55da38a9e794a5acab67", kUSDT = "0x5ca17ea8209c1c3c391e2a9f190d91e37f56f47c";
const faucet = "0xd46c4d6bfd8116dd3d34fe1085145de19f4f26db"; // gives 25 of each token to an account every six hours
const router = "0xb425a4454917be86c8799daa4101afa53a5fd237"; // UniswapV2Router02
const unit = 10n ** 18n, lot = 10n * unit; // a call swaps one lot at most
const identity = "0x0000000000000000000000000000000000000004", message = "Signed with an ML-DSA-44 key";
const firstCall = cards.call.text;

const encode = (selector, ...words) => selector + words.map((w) => BigInt(w).toString(16).padStart(64, "0")).join("");
const view = (to, data) => chain.request({ method: "eth_call", params: [{ to, data }, "latest"] });
const amount = (v) => (Number(v) / 1e18).toLocaleString("en-US", { notation: "compact", maximumSignificantDigits: 3 });

function balance(wei, [usdc, usdt]) {
  put(get("[data-fig=balance]"), [(Number(wei) / 1e18).toLocaleString("en-US", { maximumSignificantDigits: 4 }), element("small", "QMS")]);
  put(at("tokens"), usdc || usdt ? [element("span", amount(usdc) + " kUSDC"), element("span", amount(usdt) + " kUSDT")] : "");
}

// funds shows what the account holds, and returns its tokens.
async function funds() {
  const of = address, balanceOf = encode("0x70a08231", of);
  const [wei, ...tokens] = await Promise.all([
    chain.request({ method: "eth_getBalance", params: [of, "latest"] }), view(kUSDC, balanceOf), view(kUSDT, balanceOf)]);
  const held = tokens.map(BigInt);
  if (address == of) balance(wei, held);
  return held;
}

async function swap() {
  const [usdc, usdt] = await funds(), back = usdt >= unit;
  const path = back ? [kUSDT, kUSDC] : [kUSDC, kUSDT], sum = back && usdt < lot ? usdt : lot;
  const out = await view(router, encode("0xd06ca61f", sum, 64, 2, ...path)); // getAmountsOut
  const least = BigInt("0x" + out.slice(-64)) * 98n / 100n, until = Math.floor(Date.now() / 1000) + 86400; // the sponsorship ends long before
  const calls = [
    { to: path[0], data: encode("0x095ea7b3", router, sum) }, // approve
    { to: router, data: encode("0x38ed1739", sum, least, 160, address, until, 2, ...path) }, // swapExactTokensForTokens
  ];
  if (!back && usdc < sum) calls.unshift({ to: faucet, data: encode("0x1e83409a", kUSDC) }); // claim
  return calls;
}

// Where the faucet or the pool would refuse, the call carries a message.
const note = () => [{ to: identity, data: "0x" + [...new TextEncoder().encode(message)].map((b) => b.toString(16)).join("") }];

function reverted(error) {
  for (let e = error; e; e = e.cause) if (e.code == 3 || e.code == -32521) return true; // of the chain, of the bundler
  return false;
}

// deed says what a call does, from its data.
function deed(data) {
  const [, sum, from] = data.match(/38ed1739(\w{64})\w{344}(\w{40})/) || [];
  if (!sum) return data.includes(note()[0].data.slice(2)) ? `Sends the message “${message}”.` : "A call from this account.";
  const swaps = `${amount("0x" + sum)} ${"0x" + from == kUSDC ? "kUSDC for kUSDT" : "kUSDT for kUSDC"}.`;
  return (data.includes(faucet.slice(2)) ? "Claims 25 kUSDC and swaps " : "Swaps ") + swaps;
}

// An operation

async function run(kind) {
  const card = cards[kind];
  clear(card);
  if (kind == "call") card.text = called ? "Swaps between kUSDC and kUSDT." : firstCall; // until its data says more
  card.began = Date.now();
  card.by = hash;
  label(kind);
  [busy, notice, wrong] = [kind, "", false];
  open(kind);
  if (phone.matches) get(".mine").scrollIntoView({ block: "start", behavior: calm.matches ? "auto" : "smooth" });
  let id = "key";
  try {
    const m = await ask(card, id, start);
    let ms = performance.now();
    // A replacement that failed has left the next key in this page: that key is
    // used again. One from a file is not, since anyone can write a file.
    const left = kind == "replace" && [...held].find(([id, of]) => made.has(id) && of.account == address && of.epoch == number);
    const key = left ? m.fromSeed(toBytes(left[1].mldsaSeed)) : kind == "call" || kind == "create" && file ? null : m.generate();
    const own = key && m.keyFile({ key });
    card.next = !key ? file : kind == "create" ? own : { ...file, epoch: number, mldsaSeed: own.mldsaSeed };
    const next = key ? hold(m, key, card.next) : hash;
    if (key) made.add(next);
    ms = performance.now() - ms;
    if (kind == "replace" && !seen.has(next)) return hand(next);
    if (file && await ask(card, id, () => went(kind))) return await resume();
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
      const account = await m.toAccount(chain, file), prepare = (calls) => bundler.prepareUserOperation({ account, calls });
      if (kind != "call") return prepare(calls);
      try {
        return await prepare(await swap());
      } catch (error) {
        if (reverted(error)) return prepare(note());
        throw error;
      }
    });
    if (kind == "call") card.text = deed(request.callData);
    done(card, id, link("/address/" + request.paymaster.toLowerCase(), "SponsorPaymaster"));

    id = "sign";
    const { account, ...op } = request;
    ms = performance.now();
    op.signature = await account.signUserOperation(request);
    ms = performance.now() - ms;
    card.sent = { ...op, entryPointAddress: account.entryPoint.address };
    done(card, id, card.steps.sign.bytes, ms);
    write(drawing(card), toBytes(op.signature.slice(2)));
  } catch (error) {
    card.retry = () => run(kind);
    return stop(kind, id, refusal(error));
  }
  await send(kind);
}

// went asks the chain whether an earlier operation did it: one whose reply was
// lost. A call leaves nothing behind but its nonce, which is used.
async function went(kind) {
  const { sent, by } = cards[kind];
  await look();
  if (kind == "create" ? exists : by != hash) return true;
  if (kind != "call" || !sent) return false;
  const account = await (await kit).toAccount(chain, file);
  return await account.getNonce({ key: sent.nonce >> 64n }) > sent.nonce;
}

// resume shows the account as the chain has it. Its key can be another one by
// now: replaced in another tab, it is not in this page.
async function resume(nonce) {
  if (!file) tell(`The key was replaced. Open the file of key ${number}.`);
  await recall(nonce);
}

async function send(kind, again = false) {
  const card = cards[kind];
  [busy, card.retry, card.says, card.failed] = [kind, null, "", false];
  try {
    if (again && await ask(card, "accept", () => went(kind))) return await resume(card.sent.nonce);
    card.hash = await ask(card, "accept", () => bundler.sendUserOperation(card.sent));
  } catch (error) {
    const no = refusal(error);
    card.retry = no.again ? () => send(kind, true) : () => run(kind);
    return stop(kind, "accept", no, no.word == "No response" ? "The operation can still be included." : undefined);
  }
  card.badge = "pending";
  done(card, "accept", operationLink(card.hash));
  begin(card, "include", quiet("In the mempool"));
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
      // A second creation is dropped when an earlier one has made the account.
      try { if (kind == "create" && await went(kind)) return await resume(); } catch {}
      if (card.hash != id) return;
      const life = found.pool.reason?.match(/^not included within \d+ minutes/);
      card.badge = "dropped";
      card.retry = () => run(kind);
      return stop(kind, "include", { word: "Dropped", says: life ? "N" + life[0].slice(1) + "." : "Dropped before inclusion." }, kind == "create" && exists ? "The account exists." : undefined);
    } else if (found.pool?.state == "sent" && !card.op) {
      card.steps.include.value = quiet("Sent in a bundle");
    }
    if (card.op && op?.finalized) {
      done(card, "final", upTo(op));
      const [usdc, usdt] = kind == "call" && op.call?.to?.includes(router) ? await funds().catch(() => []) : [];
      if (card.hash != id) return;
      if (!card.began) { // sent before this page was opened
        card.steps.final.time = "";
        return show();
      }
      card.says = `Finalized after ${time(Date.now() - card.began)}. ` +
        { create: "The account exists. A paymaster paid the fee.", call: `${usdc >= 0n ? `The account holds ${amount(usdc)} kUSDC and ${amount(usdt)} kUSDT` : card.steps.key.name + " signed"}. Validation took ${num(op.validationGas)} gas.`, replace: `Key ${number - 1} no longer signs for this account.` }[kind];
      show();
      return say(card.says);
    }
    if (op) {
      const left = op.blockNumber - state.finalized > 1 ? 2 : 1; // the state of the page is some seconds old
      card.steps.final.value = quiet(left + (left > 1 ? " blocks" : " block") + " to go");
    }
    show();
  }
}

const inBlock = (op) => ["Block ", link("/block/" + op.blockNumber, num(op.blockNumber))];
// the last final block, as far as this page knows
const upTo = (op) => "Up to block " + num(Math.max(state.finalized, op.blockNumber));

function included(kind, op) {
  const card = cards[kind];
  card.badge = "success";
  exists = true;
  if (kind == "replace") {
    number++;
    use([...held].find(([, of]) => of == card.next)[0]);
    if (cards.call.retry) clear(cards.call); // signed by the key before
  }
  measure(kind, op.actualGasUsed);
  if (kind == "call") {
    called = true;
    funds().catch(() => {}); // read again when it is final
  }
  if (op.blockNumber > state.head) poll(); // so that the latest block is not an earlier one
  busy = "";
  done(card, "include", inBlock(op));
  begin(card, "final");
  say(`${{ create: "Account created", call: "Call included", replace: "Key replaced" }[kind]} in block ${num(op.blockNumber)}`);
}

function refused(kind, op) {
  const card = cards[kind];
  card.badge = op.outcome == "failed" ? "failed" : "reverted";
  card.retry = () => run(kind);
  const took = Date.now() - card.steps.include.since;
  stop(kind, "include", { word: "", says: `${op.outcome == "failed" ? "Failed" : "Bundle reverted"}${op.reason ? ": " + op.reason : ""}.` });
  Object.assign(card.steps.include, { value: inBlock(op), time: time(took) });
  show();
}

// measure puts the gas of the visitor's own operation in place of the median,
// or the median back.
function measure(kind, gas, median) {
  const el = get(`[data-fig=${kind}]`);
  el.classList.toggle("all", !!median);
  put(el, median || num(gas));
  el.nextElementSibling.firstElementChild.setAttribute("width", gas);
}

// leave takes the account off the page, before another one stands on it.
function leave() {
  [exists, number, hash] = [false, 1, ""];
  open("create");
  for (const [kind, card] of Object.entries(cards)) {
    clear(card);
    measure(kind, card.gas, card.median);
  }
}

// An account that was there before the page: from the index, without the
// times that only the page that sent its operations has.

async function recall(nonce) {
  let operations;
  for (let n = 0; n < 5; n++) { // the index can be some seconds behind the chain
    ({ operations } = await api(`operations?sender=${address.toLowerCase()}&outcome=success&limit=100`));
    if (!nonce || operations.some((o) => o.nonce == nonce)) break;
    await sleep(3000);
  }
  const kindOf = (o) => o.factory ? "create" : o.call?.selector == replaceKeys ? "replace" : "call";
  let by = number; // the key that signed, from the newest operation back
  const latest = {};
  for (const o of operations) {
    const kind = kindOf(o);
    if (kind == "replace") by--;
    latest[kind] ||= { o, by: kind == "create" ? 1 : by }; // a recovery replaces the key as well, and is not in this list
  }
  for (const last of Object.values(latest)) last.o = (await api("operations/" + last.o.userOpHash)).operations[0];
  for (const card of Object.values(cards)) if (!card.op) clear(card); // not before all of it is here
  for (const [kind, { o, by }] of Object.entries(latest)) present(kind, o, by);
  open(operations.length ? kindOf(operations[0]) : "create");
  busy = "";
  show();
}

function present(kind, op, by) {
  const card = cards[kind], { steps } = card;
  clear(card);
  Object.assign(card, { hash: op.userOpHash, op, badge: "success" });
  label(kind, by);
  if (kind == "call") [called, card.text] = [true, deed(op.userOperation.callData)];
  steps.key.value = steps.key.name == "Key " + number ? hashText(hash) : quiet("Replaced");
  steps.pay.value = op.paymaster ? link("/address/" + op.paymaster, sponsors.includes(op.paymaster) ? "SponsorPaymaster" : short(op.paymaster)) : "Paid by the account";
  steps.sign.value = steps.sign.bytes;
  steps.accept.value = operationLink(op.userOpHash);
  steps.include.value = inBlock(op);
  for (const step of Object.values(steps)) step.state = "ok";
  write(drawing(card), toBytes(op.userOperation.signature.slice(2)));
  measure(kind, op.actualGasUsed);
  if (op.finalized) steps.final.value = upTo(op);
  else {
    begin(card, "final");
    follow(kind);
  }
}

// Key files

// With a piece of the key's hash no two keys have files of one name.
const fileName = (n, id) => `opermit-${address.slice(0, 10)}-key-${n}-${id.slice(2, 6)}.json`;
function save(id = hash, n = number) {
  const url = URL.createObjectURL(new Blob([JSON.stringify(held.get(id), null, 2) + "\n"], { type: "application/json" }));
  element("a", "", { href: url, download: fileName(n, id) }).click();
  setTimeout(() => URL.revokeObjectURL(url), 60000);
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
  let why = "The page did not load completely. Reload it.";
  busy = "read"; // a call made now would be lost under the earlier ones
  if (wrong) [notice, wrong] = ["", false];
  show();
  try {
    const m = await start();
    why = "This is not a key file for an account on QMS Testnet.";
    const of = m.readKeyFile(chosen.size > 8192 ? "" : await chosen.text());
    if (of.chainId != m.qms.id) throw new Error();
    why = "This file holds no private key. Use mldsa44.mjs with its signer.";
    const id = hold(m, m.fromSeed(toBytes(of.mldsaSeed)), of);
    why = "No response from the network. Open the file again.";
    saved.add(id);
    if (address != of.account) {
      leave();
      await name(of.account);
    }
    await visit();
    if (!exists) use(id); // it was saved before the account was created
    else if (hash != id) return tell(`This file holds another key. Open the file of key ${number}.`, true);
    tell("");
    say(`Account ${short(address)}, key ${number} opened`);
  } catch (error) {
    tell(/ECDSA/.test(error.message) ? "This account has an ECDSA key as well. Use opermit-account." : why, true);
  } finally {
    busy = "";
    show();
  }
}

// visit shows the account of the address with what the chain and the index know.
async function visit() {
  await look();
  if (exists) await recall();
}

// The buttons

at("next").addEventListener("click", () => {
  if (busy) return;
  const kind = exists && file ? "call" : "create";
  if (exists && !file) leave(); // an account without its key stays as it is; this is a new one
  if (cards[kind].retry) return cards[kind].retry();
  run(kind);
});
at("replace").addEventListener("click", () => {
  if (busy || !exists || !file) return;
  if (cards.replace.retry) return cards.replace.retry();
  run("replace");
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
setInterval(() => {
  if (document.hidden) return;
  show();
}, 1000);
if (/^#0x[0-9a-f]{40}$/i.test(location.hash)) {
  busy = "read";
  name(location.hash.slice(1)).then(visit)
    .then(() => tell(exists ? `The private key is no longer in this page. Open the file of key ${number}.` : "This account does not exist yet. Open its key file to create it."))
    .catch(() => tell("No response from the network.", true))
    .finally(() => {
      busy = "";
      show();
    });
}
show();
