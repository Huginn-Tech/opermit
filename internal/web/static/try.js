// The page /try: an ML-DSA-44 key made in the browser, the account it controls,
// and three operations of that account. mldsa44.js makes keys and signatures,
// /rpc sponsors and sends, the REST API says where an operation stands.
// The private key stays in this page and in the file the visitor saves. A wallet
// can hold the second key of a new account; then each operation needs both.
// all, get, num, say, load, poll, root, state, drawSignature are from site.js.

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
const saved = new Map(); // how each key was kept, "saved" or "copied", by its hash
const made = new Set();  // hashes of the keys this page made
const used = new Set();  // hashes of the keys an operation was sent with

let wallet = null;   // { name, icon, rdns, provider, address }: chosen on this page, or found for an opened account
let second = "";     // the wallet's address in the account on the page, "" for one key
let joined = "";     // stands in place of the note about the wallet
let waiting = null;  // { since, cancel } while a wallet has a request of this page
let pressed = 0;     // when the visitor last pressed or approved, 0 after a countdown
const wallets = [];             // of this browser, as they announced themselves
const reselect = new Set();     // providers that have to ask for the address again
const given = new Map();        // signatures of wallets, by address and hash
const asked = new Map();        // their requests without an answer, by the same
const fresh = 25 * 60000;       // how long a sponsorship is used
const fine = matchMedia("(pointer: fine)");
// A browser inside another app, such as X, downloads nothing: a link to a file does
// nothing there, or opens the file in place of this page. The key file goes to the
// share sheet instead, which can save it, or to the clipboard where there is none.
// Most of them name no browser version, or write their own name behind that of Safari.
// Telegram calls itself Safari on iOS, where the message handlers give it away, and
// Chrome on Android, where the engine of an app has no Web Share: it adds share
// functions itself, which save nothing.
const agent = navigator.userAgent;
let shares = false;
try { shares = "canShare" in Navigator.prototype && navigator.canShare({ files: [keyFile("{}", "key.json")] }); } catch {}
const inApp = /; wv\)|Gecko\) Mobile|AppleWebKit\/(?!.*Safari\/)|iP(hone|ad|od).*Safari\/[\d.]+[^\d.]/.test(agent) || shares && !!window.webkit?.messageHandlers || /Android/.test(agent) && !("share" in Navigator.prototype);
const copies = () => inApp && !shares;
const seen = new Set();  // hashes of the next keys whose file the visitor has found

const cards = Object.fromEntries(all("[data-card]").map((el) => [el.dataset.card, {
  el,
  text: el.querySelector(".says").textContent,
  first: el.querySelector(".says").textContent,
  median: [...get(`[data-fig=${el.dataset.card}]`).childNodes],
  gas: get(`[data-fig=${el.dataset.card}] + svg rect`).getAttribute("width"),
  steps: Object.fromEntries(all("[data-step]", el).map((li) => [li.dataset.step, { li, name: li.querySelector("b").textContent, hint: li.querySelector("span").textContent }])),
}]));

function clear(card) {
  Object.assign(card, { says: "", failed: false, badge: "", hash: "", op: null, sent: null, next: null, began: 0, retry: null, press: "", kept: null, asks: null, shown: "", before: {}, other: false, hands: "" });
  for (const step of Object.values(card.steps)) Object.assign(step, { state: "wait", value: "", time: "", since: 0 });
  wipe(drawing(card));
}

// What stands on it. show writes only what changed, each in its place.

const words = { run: "In progress", ok: "Done", bad: "Failed" }; // what the mark of a state says, unseen
const works = { create: "Creating", call: "Calling", replace: "Replacing" }; // on the button of an operation, and in the title
const title = document.title;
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
// In a sentence a short hash does not break, nor a figure and its unit.
const whole = (s) => s.replaceAll("…", "\u2060…\u2060").replace(/(\d|\bkeys?|\bA) (?=kUS|m?s\b|\d|paymaster)/gi, "$1\u00a0");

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
  once(at("about"), address || !!wallet, () => address ? copyOf("address", address) : wallet ? "No balance needed" : "No wallet or balance needed");
  put(at("number"), "Key " + number);
  once(at("key"), hash, () => hash ? [hashText(hash), copyOf("key", hash)] : "1,312 bytes");
  at("key").classList.toggle("dim", !hash);
  const ready = exists && !!file, how = saved.get(hash), copy = copies(), own = offers().length > 0;
  // The clipboard has room for one key file. While the next key takes over, that is its
  // file: the one before does not go over it. While an approval waits, or without a
  // reply, the one before can be copied but is not the next step.
  const { press, hands, lost: unsure, steps: { accept } } = cards.replace, runs = copy && busy == "replace";
  const handing = runs || copy && (!!hands || press == "Approve" || unsure && accept.state == "bad");
  once(at("where"), notice || [hash, number, ready, how, second, copy, handing, !file, own].join(), () => whole(notice) || (copy && !file ? `This browser cannot save files. ${own ? "The key file is copied as text instead." : "Open this page in Chrome or Safari to keep a key file."}`
    : !copy && !ready ? "The private key is only in this page and in the key file you save."
    : !how ? handing ? "" : `The private key is only in this page. ${copy ? "Copy" : "Save"} the key file to come back to this account.`
    : second && how == "copied" ? "Save the copied text as a .json file. If it or the wallet is lost, so is the account."
    : second ? ["If the key file or the wallet is lost, nobody can restore the account. ", link("https://github.com/Huginn-Tech/opermit#javascript", "Use in code")]
    : [how == "copied" ? "To come back to this account, save the copied text as a .json file. " : made.has(hash) ? `To come back, open ${fileName(number, hash)} here. ` : "To come back to this account, open its key file here. ", link("/developers#start", "Use in code")]));
  at("where").classList.toggle("bad", wrong);
  once(at("file"), !file ? "" : how || "save" + copy,
    () => !file ? "Open key file" : how ? [sign("saved"), "Key file " + how] : copy ? "Copy key file" : "Save key file");
  const { create, call, replace } = cards, mine = ready ? call : create;
  const asking = waiting && cards[busy] && (busy == "replace" ? busy : "next"); // the button of the operation a wallet is asked for
  const work = !asking && works[busy];
  put(get("title"), work ? work + " · Opermit" : title); // seen from another tab
  put(at("next"), asking == "next" ? "Cancel" : busy != "replace" && work || !busy && mine.press || (mine.retry && !busy ? "Try again" : !ready ? "Create account" : called ? "Call again" : "Make a call"));
  // One button is filled, the next step: to save the key or open its file, to
  // call, to replace the first key once it has signed a call, and to call with
  // the new one. While a wallet has a request the next step is there.
  const main = waiting ? "" : lost() && !busy ? "wallet" : !busy && ready && replace.hands ? "replace" : !busy && mine.press ? "next" : !busy && ready && replace.press ? "replace" : address && !(file && how) && !handing && !(create.retry && !busy) ? "file"
    : busy ? (busy == "replace" ? busy : "next") : ready && (replace.retry || number == 1 && call.op && !call.retry) ? "replace" : "next";
  put(at("replace"), asking == "replace" ? "Cancel" : busy == "replace" ? work : !busy && ready && (replace.press || second && replace.retry && "Try again") || "Replace key");
  showWallet();
  at("below").hidden = !!(address || wallet || busy) || !offers().length;
  for (const id of ["file", "next", "replace", "wallet"]) at(id).classList.toggle("main", id == main);
  at("next").setAttribute("aria-disabled", asking != "next" && (!!busy || lost()));
  at("replace").setAttribute("aria-disabled", asking != "replace" && (!!busy || !ready || lost()));
  at("file").setAttribute("aria-disabled", busy == "read" || !file && !!busy || runs);
  create.text = (file || create.op ? second : wallet && !wallet.silent) ? "Stores both keys and creates the account. The wallet approves once." : create.first;
  replace.text = hybrid() ? `The address and the wallet stay. A new key file is ${copy ? "copied" : inApp ? "saved" : "downloaded"}, and the wallet approves twice.` : replace.first;
  if (!create.began && !create.op) label("create", 1);
  if (!call.began && !call.op) label("call");
  if (!replace.began && !replace.op) label("replace");
  Object.values(cards).forEach(showCard);
}

// lost: the account needs a wallet that is not connected. hybrid: it has a
// wallet, or the next one will.
const lost = () => !!file && !!second && !wallet;
const hybrid = () => !!second || !!wallet && !file && !exists;

// The row of the wallet. A name that a wallet gave itself is text and nothing else.
function showWallet() {
  const one = (file || exists) && !second, reading = busy == "read" && !file && !exists, by = second || wallet?.address;
  const [is, note] = reading ? ["", ""] : one ? ["None", "This account has one key. A wallet can be added only to a new account."]
    : busy == "connect" ? ["name", `Approve the connection in ${named()}.`]
    : wallet ? ["name " + by, second ? "Second key of this account. Hybrid signature: each operation needs both keys." : "Second key of the new account, visible on chain. Keep both, the wallet and the key file."]
    : [second && "of " + by || "Optional", joined || (second ? "Second key of this account. Connect it to sign." : "Your own wallet as a second key. It signs the hash of each operation and pays no gas.")];
  once(at("own"), is + (wallet?.name || ""), () => [
    ...(/^name/.test(is) ? [face(wallet), element("span", wallet.name, { className: "cut" })] : []),
    ...(/0x/.test(is) ? [hashText(by), copyOf("address", by)] : /^name/.test(is) ? [] : [quiet(is)]),
  ]);
  once(at("joined"), note, () => note.endsWith(" new account.")
    ? [whole(note.slice(0, -12)), element("a", "new account", { href: "/try", className: "lk" }), "."] : whole(note));
  put(at("wallet"), busy == "connect" ? "Cancel" : wallet && !one ? "Disconnect" : "Connect wallet");
  at("wallet").setAttribute("aria-disabled", busy != "connect" && (!!busy || one));
}

// label names the key an operation brings or uses, and who signs. The next key
// signs too, in the call data of its replacement, and the wallet signs with both.
function label(kind, by = number) {
  const { key, sign } = cards[kind].steps, next = kind == "replace" && by + 1, two = hybrid();
  key.name = "Key " + (next || by);
  sign.hint = (next ? `By keys ${by}${two ? "," : " and"} ${next}` : "By key " + by) + (two ? " and wallet" : "");
  sign.bytes = two ? [next ? "2 × 2,485 bytes" : "2,420 + 65 bytes", quiet(", with wallet")]
    : next ? ["2 × 2,420 bytes", quiet(", both keys")] : ["2,420 bytes", quiet(", by key " + by)];
}

function showCard(card) {
  const { el, steps } = card, states = Object.values(steps).map((s) => s.state);
  // Once it is in a block its page says more. A long reason has the room alone.
  const line = el.querySelector(".says"), says = typeof card.says == "string" ? whole(card.says || card.text) : card.says;
  once(line, card.op && says.length < 120 && card.hash, () => {
    const all = element("span", "");
    all.append(element("span", ""), ...(line.key ? [" ", link("/op/" + card.hash, "Operation page")] : []));
    return all;
  });
  put(line.firstChild.firstChild, says);
  line.classList.toggle("bad", card.failed);
  once(el.querySelector(".acts"), card.badge, () => card.badge ? sign(card.badge) : "");
  const mark = states.includes("bad") ? "bad" : steps.include.state == "ok" ? "ok" : busy == el.dataset.card || states.includes("run") ? "run" : "";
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
  showAsks(card);
}

// What the wallet is asked to approve, in the place of the signature.
function showAsks({ el, asks, shown }) {
  const list = el.querySelector(".asks");
  list.hidden = !asks;
  once(list, asks && shown + asks, () => !asks ? "" : [...asks, ["Hash", ""]].flatMap(([name, text]) => {
    const dd = element("dd", "");
    if (text) dd.append(...text.split(/(0x\w{4}…\w{4})/).map((part, i) => i % 2 ? element("span", part, { className: "mono" }) : part));
    else {
      dd.append(element("span", "", { className: "hash" }));
      dd.firstChild.append(element("b", shown.slice(0, 6)), shown.slice(6, -4), element("b", shown.slice(-4)));
    }
    return [element("dt", name), dd];
  }));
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

// bring scrolls to where the visitor goes on, on a phone: its window is shorter than the page.
function bring(el, block) {
  if (phone.matches) el.scrollIntoView({ block, behavior: calm.matches ? "auto" : "smooth" });
}

// Bytes. Before there are any, each has a point.

const toBytes = (hex) => Uint8Array.from(hex.match(/[0-9a-f]{2}/gi), (b) => parseInt(b, 16));
const fill = (canvas, bytes) => { canvas.dataset.sig = btoa(String.fromCharCode(...bytes)); };

for (const canvas of all("canvas[data-bytes]")) fill(canvas, new Uint8Array(Number(canvas.dataset.bytes)));

// write draws bytes over those that are there, from the first to the last.
function write(canvas, bytes) {
  const from = new Uint8Array(bytes.length), start = performance.now();
  from.set(Uint8Array.from(atob(canvas.dataset.sig), (c) => c.charCodeAt(0)).subarray(0, bytes.length));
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
function draw(card, signature) {
  const bytes = toBytes(signature.slice(2));
  drawing(card).setAttribute("aria-label", `Signature, ${num(bytes.length)} bytes`);
  write(drawing(card), bytes);
}

// Refusals. The bundler's own words stand only where there are no better ones.

class Refusal {
  constructor(word, says, again = false, more = {}) { Object.assign(this, { word, says, again }, more); }
}

function refusal(error) {
  if (error instanceof Refusal) return error;
  const no = (...of) => new Refusal(...of);
  if (/^Not an ECDSA signature/.test(error.message)) return no("Not supported", `${named(true)} returned no ECDSA signature. Contract wallets are not supported.`, false, { wrong: true });
  const [by, not] = /^Signed by another address/.test(error.message) ? error.message.match(/0x\w{40}/g) : [];
  if (by) return no("Another address", `${named(true)} signed with ${short(by)}, not with ${short(not)}.`, false, { wrong: true });
  if (/another recovery key/.test(error.message)) return no("Not replaced", "The chain names another recovery key than the key file.");
  let code, text = "";
  for (let e = error; e; e = e.cause) if (e.code < -1000) [code, text] = [e.code, e.details || e.message];
  const most = text.match(/at most (\d+)/)?.[1];
  if (!code) return no("No response", "No response from the network.", true);
  if (/too many requests/.test(text)) return no("Too many requests", "Too many requests. Try again in a minute.", true, { last: true });
  if (/deposit too low/.test(text)) return no("Not available", "Sponsorship is not available right now.");
  if (/busy|pool is full|operations in the pool$/.test(text)) return no("Busy", "The bundler is busy.", true);
  if (/does not respond|temporarily unavailable/.test(text)) return no("No response", "The bundler does not respond.", true);
  if (/maxFeePerGas must|must have maxPriorityFeePerGas/.test(text)) return no("Fees rose", "Network fees rose in the meantime.");
  if (/no blocks/.test(text)) return no("No new blocks", "No new blocks right now.");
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
      if (error instanceof Halt) throw error;
      const no = refusal(error);
      if (no.word == "No response") card.lost = true; // it can have arrived
      if (!no.again || no.last || n == 3) throw no;
      say(`${no.says} Trying again.`);
      pressed = 0; // no wallet opens by itself after the countdown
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
  Object.assign(card, { failed: true, asks: null, says: `${no.says} ${then}` });
  busy = "";
  show();
  say(card.says);
}

// rest is a stop that is no failure: nothing was sent, and the next press goes on from here.
function rest(kind, id, { says, press, value, retry = () => run(kind) }) {
  const card = cards[kind];
  Object.assign(card.steps[id], { state: "wait", value, time: "" });
  Object.assign(card, { says, press, retry });
  if (press == "Approve") turn(kind == "replace" ? "replace" : "next"); // a double tap is not meant for what the button says now
  busy = "";
  show();
  say(says.textContent ?? says);
}

// The next key is kept somewhere before it is in use. No browser tells a page
// whether it stored a file, a share sheet can copy as well, and a copied text is gone
// with the next copy: so the visitor looks for it, and only then presses Continue.
// A share sheet and the clipboard open only right after a press.
function hand(next, kept = !inApp) {
  const card = cards.replace, n = number + 1;
  const ready = (press, says, retry) => {
    Object.assign(card.steps.key, { state: "wait", time: "" });
    Object.assign(card, { says, press, retry, hands: next });
    busy = "";
    show();
    say(says.textContent ?? says);
  };
  const keep = async () => {
    const { retry } = card;
    if (await save(next, n) && inApp && !busy && !lost() && card.retry == retry) hand(next, true); // else something happened in the meantime
  };
  if (!kept) {
    saved.delete(next);
    const what = `${copies() ? "Copy" : "Save"} key ${n}`;
    turn("replace"); // a double tap is not meant for what the button says now
    return ready(what, `${what} first. Then it replaces key ${number}.`, keep);
  }
  if (!inApp) save(next, n);
  const copied = saved.get(next) == "copied";
  const again = element("a", !inApp ? fileName(n, next) : copied ? "Copy it again" : "Save it again", { href: "#", className: "lk" });
  again.addEventListener("click", (e) => {
    e.preventDefault();
    keep();
  });
  const says = element("span", !inApp ? `Key ${n} downloads as ` : `Key ${n} is ${copied ? "copied. It is a private key: paste it into a note or a file" : "saved. Check that the file is there"}, then press Continue. `);
  says.append(again, inApp ? "" : ". If it is in your downloads, press Continue. If not, press its name.");
  const shown = Date.now();
  let last = 0;
  ready("Continue", says, () => {
    const soon = Date.now() - shown < 1000 || Date.now() - last < 600; // a double click or a held key is still the press before
    last = Date.now();
    if (soon) return;
    if (!saved.has(next)) return hand(next); // another key was copied since
    seen.add(next);
    run("replace");
  });
}

// The wallet. It is asked for addresses and for signatures of hashes, and only
// after a press. What it answers is not trusted: mldsa44.js checks each signature.

// Halt is a stop that is no failure. Whatever a wallet throws becomes one.
class Halt {
  constructor(says, press = "Try again", value = press == "Approve" ? "Ready to approve" : "Not approved", retry) { Object.assign(this, { says, press, value, retry }); }
}

const plain = (v, most) => typeof v == "string" ? [...v.slice(0, 200).replace(/[\p{C}\p{Zl}\p{Zp}\p{M}]/gu, "").trim()].slice(0, most).join("") : "";
function picture(v) {
  const text = typeof v == "string" && v.length <= 65536 ? v.trim() : "";
  return /^data:image\/(png|svg\+xml|webp|jpeg|gif)[;,]/i.test(text) ? text : "";
}

addEventListener("eip6963:announceProvider", (e) => {
  try { // each field is read once, and whatever throws is no wallet
    const { info, provider } = e.detail, { uuid, name, icon, rdns } = info, by = plain(rdns, 40);
    if (typeof uuid != "string" || typeof provider.request != "function" || wallets.length == 20 || wallets.some((w) => w.provider == provider)) return;
    wallets.push({ name: plain(name, 24) || by || "Wallet", icon: picture(icon), rdns: by, provider });
  } catch {}
});
dispatchEvent(new Event("eip6963:requestProvider"));

function offers() {
  if (wallets.length) return wallets;
  try {
    if (typeof window.ethereum.request == "function") return [{ name: "Browser wallet", unnamed: true, provider: window.ethereum }];
  } catch {}
  return [];
}

// named is the wallet in a sentence, or at its start. In a step there is less room.
const named = (start) => !wallet?.unnamed ? wallet?.name || "The wallet" : start ? "Your wallet" : "your wallet";
const inStep = () => named().length > 14 ? "your wallet" : named();

function face({ name, icon }) {
  const letter = element("span", [...name][0].toUpperCase(), { className: "face", ariaHidden: "true" });
  if (!icon) return letter;
  const img = element("img", "", { className: "face", alt: "" });
  img.addEventListener("error", () => img.replaceWith(letter));
  img.src = icon;
  return img;
}

// wait is the only place where the page waits for a wallet. A press on Cancel
// ends it; an answer that comes later goes on with nothing.
function wait(answer, limit) {
  const off = new Promise((_, no) => { waiting = { since: Date.now(), cancel: () => no(new Halt("Cancelled.")) }; });
  show();
  return Promise.race([answer, off, ...(limit ? [sleep(limit)] : [])]).finally(() => {
    waiting = null;
    show();
  });
}

// The second press of a double click is not meant for what the button says after
// the first: turned is when a button last changed what it does.
const turned = {}, turn = (id) => { turned[id] = Date.now(); }, twice = (id) => Date.now() - turned[id] < 600;
function cancel(id) {
  if (!waiting || Date.now() - waiting.since < 600) return;
  turn(id);
  waiting.cancel();
}

const request = async (method, ...params) => wallet.provider.request({ method, params });
const addresses = (list) => Array.isArray(list) ? list.filter((a) => typeof a == "string" && /^0x[0-9a-f]{40}$/i.test(a) && BigInt(a)) : [];
const holds = (list, address) => list.some((a) => a.toLowerCase() == address.toLowerCase());

function codeOf(error) {
  try { return Number(error.code) || 0; } catch { return 0; }
}

// accounts are the addresses the wallet shares, need among them if it can be.
// Asked again, after another address or Disconnect, it shows its choice.
async function accounts(need, locked = () => {}, choose = () => {}) {
  const now = async () => {
    try { return addresses(await wait(request("eth_accounts"), 3000)); } catch (error) {
      if (error instanceof Halt) throw error;
      return [];
    }
  };
  const again = reselect.has(wallet.provider), list = need || again ? await now() : [];
  if (need && holds(list, need)) return list;
  if (again) {
    if (need) choose();
    try {
      await wait(request("wallet_requestPermissions", { eth_accounts: {} }));
      return await now();
    } catch (error) {
      if (error instanceof Halt || [4001, -32002].includes(codeOf(error))) throw error;
    }
  } else if (need && !list.length) locked();
  return addresses(await wait(request("eth_requestAccounts")));
}

// connect takes the wallet that has the second key of the account on the page. For a
// new account it takes any.
async function connect(to) {
  [busy, wallet, joined] = ["connect", { ...to, address: "" }, ""];
  root.dataset.busy = ""; // site.js does not reload a page with a wallet
  show();
  say(`Approve the connection in ${named()}.`);
  watch(to);
  try {
    const { getAddress } = await wait(kit.catch(() => { throw new Halt("The page did not load completely. Reload it."); })), need = second, list = await accounts(need), mine = need ? holds(list, need) && need : list[0];
    if (!mine) {
      reselect.add(to.provider);
      throw new Halt(need ? `${short(need)} is not connected in ${named()}. Select it ${!file ? "or start a new account" : offers().length > 1 ? "or choose another wallet" : "there"}.` : `${named(true)} shared no address.`);
    }
    reselect.delete(to.provider);
    wallet = { ...to, address: getAddress(mine) };
  } catch (error) {
    const code = codeOf(error);
    joined = error instanceof Halt ? (error.says == "Cancelled." ? "" : error.says) : code == 4001 ? `Not approved in ${named()}.`
      : code == -32002 || code == -32001 ? `A request is already open in ${named()}. Answer it there.` : `${named(true)} did not connect.`;
    wallet = null;
    idle();
  }
  busy = "";
  turn("wallet");
  anew();
  show();
  if (wallet) bring(get(".mine .acts"), "nearest"); // the next step
  say(joined || (wallet ? wallet.name + " connected" : "Cancelled"));
}

// watch follows the wallet when another address is selected there: to the one the
// account needs, or to any as long as no key names the one before.
let unwatch = () => {};
function watch(to) {
  unwatch();
  const moved = async (list) => {
    const all = addresses(list), { getAddress } = await kit;
    if (busy || !all.length || (second ? wallet || !holds(all, second) : !wallet || file || exists)) return;
    [wallet, joined] = [{ ...to, address: second || getAddress(all[0]) }, ""];
    root.dataset.busy = "";
    show();
  };
  try { to.provider.on("accountsChanged", moved); } catch {}
  unwatch = () => { try { to.provider.removeListener("accountsChanged", moved); } catch {} };
}

function disconnect() {
  reselect.add(wallet.provider); // else the same address comes back without a question
  unwatch();
  wallet = null;
  given.clear();
  for (const card of Object.values(cards)) if (card.press && !card.hands) clear(card); // it waited for that wallet
  for (const id of seen) if (id != hash) seen.delete(id); // the next key is handed over again
  if (file && second && !exists && !used.has(hash)) forget();
  idle();
  show();
  say("Wallet disconnected");
}
const idle = () => { if (!held.size && !wallet) delete root.dataset.busy; };

// seek finds the wallet of an opened account among those that already share its
// address with this page. No wallet shows anything for that.
async function seek() {
  const need = second;
  if (!need || wallet?.address == need) return;
  wallet = null;
  show();
  const has = await Promise.all(offers().map(async (w) => {
    try { return holds(addresses(await Promise.race([w.provider.request({ method: "eth_accounts" }), sleep(3000)])), need) && w; } catch {}
  }));
  const to = has.find(Boolean);
  if (wallet || second != need) return;
  if (!to) return bring(at("wallet"), "center"); // the next step, and it says why the others are off
  [wallet, joined] = [{ ...to, address: need, silent: true }, ""];
  root.dataset.busy = "";
  show();
}

// signature is the wallet's for a hash. A window that was left open can still
// answer it; an answer that comes after Cancel is kept for the next press.
function signature(id, hash, address) {
  if (given.has(id)) return given.get(id);
  const by = wallet, older = asked.get(id) || [], mine = request("personal_sign", hash, address).then((s) => {
    const text = given.get(id) ?? (typeof s == "string" ? s : "0x");
    if (wallet == by) given.set(id, text); // not after Disconnect
    return text;
  });
  const gone = () => asked.set(id, asked.get(id).filter((p) => p != mine));
  asked.set(id, [...older, mine]);
  mine.then(gone, gone);
  return Promise.race([
    mine.catch((error) => {
      if (codeOf(error) == -32002 && older.length) return older.at(-1);
      throw error;
    }),
    ...older.map((p) => p.catch(() => new Promise(() => {}))),
  ]);
}

// both is a key together with the wallet, as mldsa44.js takes it.
const both = (key, address) => ({ ...key, ecdsa: { address, signMessage: (of) => approve(of, address) } });
const signers = (m) => file.ecdsa ? both(m.fromSeed(toBytes(file.mldsaSeed)), file.ecdsa) : undefined;

// approve gets the signature of a hash that mldsa44.js made, together with what
// it stands for. That is on the page before the wallet opens. The wallet opens by
// itself only right after a press, and not on a phone or if the press was for
// something else: then the next press opens it.
async function approve({ message: { raw: hash }, ...of }, address) {
  const kind = busy, card = cards[kind], id = address.toLowerCase() + hash, part = of.operation ? "sign" : "key";
  card.asked = id;
  if (given.has(id)) return given.get(id);
  const [says, ...rows] = about(kind, of, address), seen = card.shown == hash, before = card.before[part];
  Object.assign(card, { asks: rows, shown: hash });
  card.before[part] = String(rows);
  if (Date.now() - pressed >= 10000 || !seen && (!fine.matches || card.other || before && before != String(rows)))
    throw new Halt(`${says} Press Approve to open ${named()}.${card.other ? "" : ` The message there is the hash ${short(hash)}.`}`, "Approve");
  const tell = (value, text) => {
    [card.steps[part].value, card.says] = [value, text];
    show();
    say(text);
  };
  const wants = () => tell("Approve in " + inStep(), of.operation ? `The message in ${named()} is the operation hash, ${short(hash)}. The operation is sent after you approve.`
    : `The message in ${named()} is the hash for the new key, ${short(hash)}. The operation follows with a second approval.`);
  try {
    const list = await accounts(address, () => tell("Open " + inStep(), named(true) + " is locked or not connected. Open it, then approve the message."),
      () => tell("Approve in " + inStep(), `Select ${short(address)} in ${named()}. The message to approve comes next.`));
    if (!holds(list, address)) {
      reselect.add(wallet.provider);
      throw new Halt(`${short(address)} is not connected in ${named()}. Select it there, then try again.`);
    }
    reselect.delete(wallet.provider);
    wants();
    const s = await wait(signature(id, hash, address));
    pressed = card.began = Date.now();
    [card.steps[part].value, card.says] = ["", ""];
    show();
    return s;
  } catch (error) {
    if (error instanceof Halt) throw error.says == "Cancelled." ? new Halt("Cancelled. " + nothing[kind]) : error;
    const code = codeOf(error);
    throw new Halt(code == -32002 ? `A request is already open in ${named()}. Answer it there, then try again.`
      : code == 4100 ? named(true) + " did not open the request. Wait a minute, then try again."
      : code == 4001 ? `Not approved in ${named()}. ${nothing[kind]}`
      : [4200, -32601, -32004].includes(code) ? `${named(true)} does not sign messages. Disconnect it and use another wallet. ${nothing[kind]}`
      : `${named(true)} did not sign. ${nothing[kind]}`);
  }
}

// about says what a hash stands for, a sentence and two rows, from the very
// object that was hashed. If that is not what the page prepared, no wallet opens.
function about(kind, { operation, next, account, recovery }, address) {
  const { calls, data, next: id } = cards[kind].asking, keys = (n) => `Key ${n} and wallet ${short(address)}`;
  const is = (yes) => { if (!yes) throw new Refusal("Does not match", "The operation does not match this page. Reload the page."); };
  if (!operation) {
    is(kind == "replace" && account == file.account && next?.keyHash == id && next.ecdsa.toLowerCase() == address.toLowerCase() && !BigInt(recovery));
    return ["Approval 1 of 2, for the new key.", ["Approval", "1 of 2, new key " + short(id)], ["Then", "2 of 2, the operation"]];
  }
  is(operation.sender == file.account && operation.callData == data);
  if (kind == "create") {
    const { factory, factoryData = "" } = operation; // createAccountWithKey(code, ecdsa, recovery, salt)
    is(factory == file.factory && "0x" + factoryData.slice(98, 138) == address.toLowerCase() && !BigInt("0x" + factoryData.slice(138, 202)));
    return [`Creates account ${short(file.account)}.`, ["Operation", "Create account " + short(file.account)], ["Keys", keys(1)]];
  }
  if (kind == "replace") return ["Approval 2 of 2, for the operation.", ["Approval", `2 of 2, key ${number + 1} replaces key ${number}`], ["Keys", keys(number + 1)]];
  const [{ to, data: words }] = calls.slice(-1), word = (n) => "0x" + words.slice(10 + 64 * n, 74 + 64 * n);
  if (to != router) return [cards.call.other ? "The swap is not available now. This call sends a message instead." : `Sends the message “${message}”.`, ["Operation", "Send a message"], ["Text", message]];
  is(BigInt(word(3)) == BigInt(file.account)); // who receives
  const [from, into] = BigInt(word(6)) == BigInt(kUSDC) ? ["kUSDC", "kUSDT"] : ["kUSDT", "kUSDC"], sum = amount(word(0)), least = `${amount(word(1), "floor")} ${into}`;
  return calls.length > 2 ? [`Claims 25 ${from}, swaps ${sum} for at least ${least}.`, ["Operation", `Claim 25 ${from}, swap ${sum} for ${into}`], ["Receives", "At least " + least]]
    : [`Swaps ${sum} ${from} for at least ${least}.`, ["Operation", `Swap ${sum} ${from} for ${into}`], ["Receives", "At least " + least]];
}

// The account

const kit = import(get("[data-kit]").dataset.kit);
kit.catch(() => {}); // told when it is needed
let chain, bundler;
async function start() {
  const m = await kit.catch(() => { throw new Refusal("Not loaded", "The page did not load completely. Reload it."); });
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
  if (id != hash || key && !file) {
    if (key) kit.then((m) => write(at("public"), m.fromSeed(toBytes(key.mldsaSeed)).publicKey));
    else wipe(at("public"));
  }
  hash = id;
  file = key;
  scheme.href = by;
}

// look asks the chain for the account: signer() and epoch(), which each new key raises.
async function look() {
  const { getAddress } = await start();
  const [signer, epoch] = await Promise.all([view(address, "0x238ac933"), view(address, "0x900cf0cf")]);
  if (exists && (signer.length == 2 || Number(epoch) + 1 < number)) throw new Refusal("Not up to date", "The chain data is not up to date.", true);
  exists = signer.length > 2;
  if (!exists) return;
  number = Number(epoch) + 1;
  second = signer.length == 258 && BigInt("0x" + signer.slice(218)) ? getAddress("0x" + signer.slice(218)) : "";
  if (wallet && wallet.address != second) wallet = null; // it is of no use to this account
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
const amount = (v, roundingMode = "halfExpand") => (Number(v) / 1e18).toLocaleString("en-US", { notation: "compact", maximumSignificantDigits: 3, roundingMode });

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

// Where the faucet or the pool would refuse, the call can carry a message. That
// is for the visitor to choose. With a wallet, its approval is the choice.
function choose() {
  turn("next"); // a double click is not meant for the message
  const again = element("a", "try the swap again", { href: "#", className: "lk" });
  again.addEventListener("click", (e) => {
    e.preventDefault();
    if (!busy) run("call");
  });
  const says = element("span", "The swap is not available now. Send a message instead, or ");
  says.append(again, ".");
  return new Halt(says, "Send a message", "Swap not available", () => run("call", true));
}
const note = () => [{ to: identity, data: "0x" + [...new TextEncoder().encode(message)].map((b) => b.toString(16)).join("") }];

function reverted(error) {
  for (let e = error; e; e = e.cause) if (e.code == 3 || e.code == -32521) return true; // of the chain, of the bundler
  return false;
}

// deed says what a call does, from its data.
function deed(data) {
  const [, sum, from] = data.match(/38ed1739(\w{64})\w{344}(\w{40})/) || [];
  if (!sum) return data.includes(note()[0].data.slice(2)) ? `Sends the message “${message}”.` : "A call from this account.";
  if (data.includes(faucet.slice(2))) return `Claims 25 kUSDC and swaps ${amount("0x" + sum)} for kUSDT, in one operation.`;
  return `Swaps ${amount("0x" + sum)} ${"0x" + from == kUSDC ? "kUSDC for kUSDT" : "kUSDT for kUSDC"}.`;
}

// An operation

async function run(kind, plainly = false) {
  const card = cards[kind], by = file ? file.ecdsa : wallet?.address;
  // An operation that waits for its approval stays as it is, so that the hash in
  // the wallet stays the same.
  const kept = card.kept?.of == hash && card.kept.number == number && (kind != "replace" || saved.has(card.kept.next)) ? card.kept : null;
  let request = kept && Date.now() - kept.at < fresh ? kept.request : null;
  if (kept) Object.assign(card, { says: "", failed: false, retry: null, press: "", hands: "" });
  else clear(card);
  if (kind == "call" && !request) card.text = called ? "Swaps between kUSDC and kUSDT." : firstCall; // until its data says more
  card.began = Date.now();
  card.by = hash;
  label(kind);
  [busy, notice, wrong] = [kind, "", false];
  open(kind);
  if (kind == "call" && cards.replace.hands) clear(cards.replace); // its file is handed over again
  bring(get(".mine .acts"), "start");
  let id = request ? "sign" : "key", key = null, next = hash;
  try {
    const m = await ask(card, id, start);
    let ms = performance.now();
    if (!request) {
      // A replacement that failed has left the next key in this page: that key is
      // used again. One from a file is not, since anyone can write a file.
      const left = kind == "replace" && [...held].find(([id, of]) => made.has(id) && of.account == address && of.epoch == number);
      key = left ? m.fromSeed(toBytes(left[1].mldsaSeed)) : kind == "call" || kind == "create" && file ? null : m.generate();
      if (key && by) key = both(key, by);
      const own = key && m.keyFile({ key });
      card.next = !key ? file : kind == "create" ? own : { ...file, epoch: number, mldsaSeed: own.mldsaSeed };
      next = key ? hold(m, key, card.next) : hash;
      if (key) made.add(next);
      ms = performance.now() - ms;
      if (kind == "replace" && !seen.has(next)) return hand(next);
    }
    if (file && await ask(card, id, () => went(kind))) return await resume();
    if (!request) {
      if (kind == "create" && key) {
        use(next);
        second = by || "";
        name(card.next.account).catch(() => {});
      }
      let calls = [{ to: file.account }];
      const replacement = async () => {
        ({ file: card.next, calls } = await m.replaceKey(chain, file, key));
        held.set(next, card.next);
      };
      if (by) {
        card.kept = { of: hash, number, next };
        if (kind == "replace") { // the wallet approves the new key before anything is sponsored
          card.asking = { next };
          await ask(card, id, replacement);
        }
      }
      done(card, id, hashText(next), ms);

      id = "pay";
      card.other = false;
      const from = Date.now();
      request = await ask(card, id, async () => {
        if (!by && kind == "replace") await replacement();
        const account = await m.toAccount(chain, file, signers(m)), prepare = (of) => bundler.prepareUserOperation({ account, calls: calls = of });
        if (kind != "call") return prepare(calls);
        if (plainly) return prepare(note());
        try {
          return await prepare(await swap());
        } catch (error) {
          if (!reverted(error)) throw error;
          if (!by) throw choose();
          card.other = true; // not what the page announced
          return prepare(note());
        }
      });
      if (kind == "call") card.text = deed(request.callData);
      done(card, id, link("/address/" + request.paymaster.toLowerCase(), "SponsorPaymaster"));
      if (by) {
        card.asking = { calls, data: await request.account.encodeCalls(calls) };
        Object.assign(card.kept, { request, at: from });
      }
    }

    id = "sign";
    const { account, ...op } = request;
    ms = performance.now();
    op.signature = await (by ? ask(card, id, () => account.signUserOperation(request)) : account.signUserOperation(request));
    if (by && Date.now() - card.kept.at >= fresh) throw new Halt("The sponsorship ran out in the meantime. " + nothing[kind], "Try again", "Approved too late");
    ms = performance.now() - ms;
    card.sent = { ...op, entryPointAddress: account.entryPoint.address };
    Object.assign(card, { kept: null, asks: null });
    done(card, id, card.steps.sign.bytes, ms);
    draw(card, op.signature);
  } catch (error) {
    card.retry = () => run(kind, plainly);
    if (error instanceof Halt) return rest(kind, id, error);
    const no = refusal(error);
    if (no.wrong) given.delete(card.asked);
    return stop(kind, id, no);
  }
  used.add(hash);
  await send(kind);
}

// went asks the chain whether an earlier operation did it: one whose reply was
// lost. A call leaves nothing behind but its nonce, which is used.
async function went(kind) {
  const { sent, by } = cards[kind];
  await look();
  if (kind == "create" ? exists : by != hash) return true;
  if (kind != "call" || !sent) return false;
  const m = await kit, account = await m.toAccount(chain, file, signers(m));
  return await account.getNonce({ key: sent.nonce >> 64n }) > sent.nonce;
}

// resume shows the account as the chain has it. Its key can be another one by
// now: replaced in another tab, it is not in this page.
async function resume(nonce) {
  if (!file) tell(`The key was replaced. Open the file of key ${number}.`);
  await recall(nonce).catch(() => { for (const card of Object.values(cards)) if (!card.op) clear(card); });
  busy = "";
  show();
}

async function send(kind, again = false) {
  const card = cards[kind];
  [busy, card.retry, card.says, card.failed] = [kind, null, "", false];
  if (!again) card.lost = false;
  if (kind == "call" && cards.replace.hands) clear(cards.replace);
  try {
    if (again && await ask(card, "accept", () => went(kind))) return await resume(card.sent.nonce);
    card.hash = await ask(card, "accept", () => bundler.sendUserOperation(card.sent));
  } catch (error) {
    const no = refusal(error), next = kind == "replace" && [...held].find(([, of]) => of == card.next)[0];
    // If another key was copied since, this one is handed over again first. An
    // operation that can have arrived is only sent again.
    card.retry = () => no.again && (!next || saved.has(next) || card.lost) ? send(kind, true) : run(kind);
    return stop(kind, "accept", no, card.lost ? "The operation can still be included." : undefined);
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
  let looked = Date.now();
  while (card.hash == id) {
    await sleep(card.op ? 3000 : 1500);
    let found;
    try { found = await api("operations/" + id); } catch { continue; } // asked again
    if (card.hash != id) return;
    if (Date.now() - looked > 15000) card.began = 0; // asleep or without an answer: nobody saw how long it took
    looked = Date.now();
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
      const took = Date.now() - card.began, held = await holdings(op);
      if (card.hash != id) return;
      if (!card.began) { // sent before this page was opened, or not watched
        card.steps.final.time = "";
        return show();
      }
      card.says = ended(kind, "Finalized", took, held);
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

// holdings are the tokens of the account after a swap.
const holdings = async (op) => op.call?.to?.includes(router) ? funds().catch(() => []) : [];

// ended says what an operation has done, once it is in a block and once it is final.
function ended(kind, word, ms, [usdc, usdt]) {
  return `${word} ${second ? time(ms) + " after the approval" : "after " + time(ms)}. ` + {
    create: `Account ${short(address)} exists. A paymaster paid the fee.`,
    call: usdc >= 0n ? `The account holds ${amount(usdc)} kUSDC and ${amount(usdt)} kUSDT.` : `The ${cards.call.text.startsWith("Sends") ? "message" : "call"} is on chain, signed by ${cards.call.steps.key.name.toLowerCase()}.`,
    replace: second && saved.has(hash) ? `Key ${number - 1} no longer signs. Key ${number} is in ${saved.get(hash) == "copied" ? "the text you copied" : fileName(number, hash)}.` : `Key ${number - 1} no longer signs for this account.`,
  }[kind];
}

const inBlock = (op) => ["Block ", link("/block/" + op.blockNumber, num(op.blockNumber))];
// the last final block, as far as this page knows
const upTo = (op) => "Up to block " + num(Math.max(state.finalized, op.blockNumber));

function included(kind, op) {
  const card = cards[kind], took = Date.now() - card.began;
  card.badge = "success";
  exists = true;
  if (kind == "replace") {
    number++;
    use([...held].find(([, of]) => of == card.next)[0]);
    if (cards.call.retry) clear(cards.call); // signed by the key before
  }
  measure(kind, op.actualGasUsed);
  if (kind == "call") called = true;
  holdings(op).then((held) => { // and again when it is final
    if (!card.began || card.op != op || card.steps.final.state == "ok") return;
    card.says = ended(kind, "Included", took, held);
    show();
  });
  if (op.blockNumber > state.head) poll(); // so that the latest block is not an earlier one
  busy = "";
  done(card, "include", inBlock(op));
  if (!card.began) card.steps.include.time = "";
  begin(card, "final");
  say(`${{ create: "Account created", call: "Call included", replace: "Key replaced" }[kind]} in block ${num(op.blockNumber)}`);
}

function refused(kind, op) {
  const card = cards[kind];
  card.badge = op.outcome == "failed" ? "failed" : "reverted";
  card.retry = () => run(kind);
  const took = Date.now() - card.steps.include.since;
  stop(kind, "include", { word: "", says: `${op.outcome == "failed" ? "Failed" : "Bundle reverted"}${op.reason ? ": " + op.reason : ""}.` }, kind == "call" ? "The call had no effect." : undefined);
  Object.assign(card.steps.include, { value: inBlock(op), time: card.began ? time(took) : "" });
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
  if (wallet?.silent || wallet?.address != second) wallet = null; // it stays only if it is the second key here
  [exists, number, hash, second, joined] = [false, 1, "", "", ""];
  open("create");
  for (const [kind, card] of Object.entries(cards)) {
    clear(card);
    measure(kind, card.gas, card.median);
  }
}

// forget goes back to the first view: nothing was sent with the key it drops.
const blank = at("mark").cloneNode(true);
function forget() {
  held.delete(hash);
  wipe(at("public"));
  leave();
  [address, file, called, notice, wrong] = ["", null, false, "", false];
  balance(0, [0n, 0n]);
  cards.call.text = firstCall;
  history.replaceState(null, "", location.pathname);
  at("mark").replaceWith(blank.cloneNode(true));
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
  if (by < 1) throw new Error("the node is behind"); // it does not know the last replacement yet
  for (const last of Object.values(latest)) last.o = (await api("operations/" + last.o.userOpHash)).operations[0];
  for (const card of Object.values(cards)) if (!card.op) clear(card); // not before all of it is here
  for (const [kind, { o, by }] of Object.entries(latest)) present(kind, o, by);
  open(operations.length ? kindOf(operations[0]) : "create");
  show();
}

function present(kind, op, by) {
  const card = cards[kind], { steps } = card, since = card.hash == op.userOpHash && steps.final.since; // it is followed already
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
  draw(card, op.userOperation.signature);
  measure(kind, op.actualGasUsed);
  if (op.finalized) steps.final.value = upTo(op);
  else {
    begin(card, "final");
    if (since) steps.final.since = since;
    else follow(kind);
  }
}

// Key files

// With a piece of the key's hash no two keys have files of one name.
const fileName = (n, id) => `opermit-${address.slice(0, 10)}-key-${n}-${id.slice(2, 6)}.json`;
function keyFile(text, name) { return new File([text], name, { type: "application/json" }); }
let sheet = 0, closed = 0; // since when the share sheet is open, and how often in a row it was closed for nothing
async function save(id = hash, n = number) {
  if (sheet && Date.now() - sheet < 2000) return false; // it is about to open
  if (sheet) shares = false; // it would cover the page: whoever can press has none
  const text = JSON.stringify(held.get(id), null, 2) + "\n", chosen = keyFile(text, fileName(n, id)), copy = copies(), before = others;
  try {
    if (copy) await clip(text);
    else if (inApp) {
      sheet = Date.now();
      try { await navigator.share({ files: [chosen] }); } finally { sheet = 0; }
    } else {
      const url = URL.createObjectURL(chosen);
      element("a", "", { href: url, download: chosen.name }).click();
      setTimeout(() => URL.revokeObjectURL(url), 60000);
    }
  } catch (error) {
    if (copy) tell("This browser cannot save or copy the key file. Open this page in Chrome or Safari.", true);
    else if (error.name != "AbortError" || ++closed > 1) shares = false; // the next press copies
    anew();
    show();
    say("Key file not saved");
    return false;
  }
  if (copy) gone(id);
  if (!copy || others == before) saved.set(id, copy ? "copied" : saved.get(id) || "saved"); // else another text is in its place already
  closed = 0;
  anew();
  if (inApp && wrong) [notice, wrong] = ["", false];
  show();
  if (saved.has(id)) say("Key file " + saved.get(id));
  return saved.has(id);
}

// anew asks again for a next key that is not kept, or no longer: the button may say something else now.
function anew() {
  const { hands } = cards.replace;
  if (inApp && hands && !saved.has(hands) && !busy) hand(hands);
}

// The clipboard holds one text: a key that is only there is gone with the next
// copy, of an address as well. After Continue it is somewhere else too, but the file
// of another key (by) would be taken for it: then it is handed over again.
function gone(by) {
  for (const [id, how] of saved) if (how == "copied" && (by ? id != by : !seen.has(id))) {
    saved.delete(id);
    seen.delete(id);
  }
}
let others = 0; // copies of other texts
for (const type of ["click", "copy", "cut"]) addEventListener(type, (e) => {
  if (type == "click" && !e.target.closest("[data-copy]")) return;
  others++;
  if (![...saved.values()].includes("copied")) return;
  gone();
  anew();
  show();
});

// clip copies a text, the old way where an app allows no other.
async function clip(text) {
  try { return await navigator.clipboard.writeText(text); } catch {}
  const area = element("textarea", "", { value: text, readOnly: true, className: "vh" });
  area.addEventListener("copy", (e) => e.stopPropagation());
  document.body.append(area);
  area.select();
  const done = document.execCommand("copy");
  area.remove();
  if (!done) throw new Error("not copied");
}

function tell(text, bad = false) {
  [notice, wrong] = [text, bad];
  show();
  say(text);
}

async function read(chosen) {
  let why = "The page did not load completely. Reload it.", id;
  const before = new Set(held.keys());
  joined = "";
  busy = "read"; // a call made now would be lost under the earlier ones
  if (wrong) [notice, wrong] = ["", false];
  show();
  try {
    const m = await start();
    why = "This is not a key file for an account on QMS Testnet.";
    const of = m.readKeyFile(chosen.size > 8192 ? "" : await chosen.text());
    if (of.chainId != m.qms.id || of.ecdsa && m.getAddress(of.factory) != m.accountFactory) throw new Error();
    why = "This file holds no private key. Use mldsa44.mjs with its signer.";
    id = hold(m, m.fromSeed(toBytes(of.mldsaSeed)), of);
    why = "No response from the network. Open the file again.";
    saved.set(id, "saved");
    if (address != of.account) {
      leave();
      await name(of.account);
    }
    await visit();
    if (!exists && of.factoryData?.slice(74, 138).toLowerCase() != id.slice(2)) { // the first key creates the account
      held.delete(id);
      return tell("This account does not exist yet. Open the file of key 1 to create it.", true);
    }
    if (!exists) { // it was saved before the account was created
      use(id);
      second = of.ecdsa ? m.getAddress(of.ecdsa) : "";
    } else if (hash == id && (of.ecdsa || second)) {
      const other = (of.ecdsa || "").toLowerCase() != second.toLowerCase();
      if (other || BigInt(await view(address, "0xddceafa9"))) { // recovery()
        held.delete(id);
        use(id);
        return tell(other ? `The key file names ${of.ecdsa ? "wallet " + short(of.ecdsa) : "no wallet"}, the chain names ${second ? short(second) : "none"}.`
          : "Accounts with a wallet and a recovery key cannot be opened here.", true);
      }
    } else if (hash != id && !file) return of.epoch == number ? tell(`Key ${number + 1} is not in use yet. Open the file of key ${number}, or this one after the replacement.`)
      : tell(`This file holds another key. ${chosen.name.includes(`-key-${number}-`) ? `Key ${number} is in ${fileName(number, hash)}.` : `Open the file of key ${number}.`}`, true);
    tell("");
    say(`Account ${short(address)}, key ${number} opened`);
    seek();
  } catch (error) {
    file = null; // so that it can be opened again
    tell(/ECDSA/.test(error.message) ? "This file holds an ECDSA key as well. Use opermit-account." : why, true);
  } finally {
    if (!file && !before.has(id)) held.delete(id); // a page that keeps no key follows the chain
    idle();
    busy = "";
    show();
  }
}

// visit shows the account of the address with what the chain and the index know.
async function visit() {
  await look();
  if (exists) await recall();
}

// come shows it on a page that has no key of it.
let ops = 0; // how many operations the chain had then
async function come(named) {
  busy = "read";
  try {
    await named;
    ops = state.ops;
    await visit();
    tell(exists ? `The private key is not in this page. Open the file of key ${number}.` : "This account does not exist yet. Open its key file to create it.");
  } finally {
    busy = "";
    show();
  }
}

// news does so again when the account has an operation that is not on the page: sent
// before a reload, or from another tab. A page that holds a key is left alone.
const looks = () => address && !busy && !held.size && !wallet;
async function news() {
  ops = state.ops;
  const { operations: [last] } = await api(`operations?sender=${address.toLowerCase()}&outcome=success&limit=1`);
  if (last && looks() && !Object.values(cards).some((card) => card.hash == last.userOpHash)) await come();
  if (last && !exists) throw new Error("the node is behind");
}

// The buttons

at("next").addEventListener("click", () => {
  if (cards[busy] && busy != "replace") cancel("next");
  if (busy || lost() || twice("next")) return;
  pressed = Date.now();
  const kind = exists && file ? "call" : "create";
  if (exists && !file) leave(); // an account without its key stays as it is; this is a new one
  if (cards[kind].retry) return cards[kind].retry();
  run(kind);
});
at("replace").addEventListener("click", () => {
  if (busy == "replace") cancel("replace");
  if (busy || !exists || !file || lost() || twice("replace")) return;
  pressed = Date.now();
  if (cards.replace.retry) return cards.replace.retry();
  run("replace");
});
at("file").addEventListener("click", () => {
  if (at("file").ariaDisabled == "true" || twice("file")) return;
  turn("file");
  if (file) save();
  else at("pick").click();
});
at("below").addEventListener("click", (e) => { // on a phone the wallet has its card under the steps
  e.preventDefault();
  bring(at("wallet"), "center");
  at("wallet").focus({ preventScroll: true });
});
// The wallets of this browser, in a list under the button if there are several.
const list = at("wallets");
function shut(back) {
  list.hidden = true;
  at("wallet").removeAttribute("aria-expanded");
  if (back) at("wallet").focus();
}
at("wallet").addEventListener("click", () => {
  if (busy == "connect") return cancel("wallet");
  if (busy || (file || exists) && !second || twice("wallet")) return;
  turn("wallet");
  if (wallet) return disconnect();
  if (!list.hidden) return shut(true);
  const all = offers();
  if (all.length == 1) return connect(all[0]);
  if (!all.length) {
    joined = "No wallet found in this browser." + (second ? " This account cannot sign without its wallet." : " The account works without one.");
    show();
    return say(joined);
  }
  list.replaceChildren(...all.map((w) => {
    const button = element("button", "", { type: "button", tabIndex: -1, role: "menuitem" });
    button.append(face(w), element("span", w.name, { className: "cut" }));
    if (all.some((v) => v != w && v.name == w.name)) button.append(element("span", w.rdns, { className: "m cut" }));
    button.addEventListener("click", (e) => {
      shut(!e.detail); // by keyboard the focus goes back to the button
      connect(w);
    });
    return button;
  }));
  list.hidden = false;
  at("wallet").setAttribute("aria-expanded", true);
  list.firstChild.focus();
});
list.addEventListener("keydown", (e) => {
  const all = [...list.children], n = all.indexOf(document.activeElement);
  const to = { ArrowDown: n + 1, ArrowUp: n + all.length - 1, Home: 0, End: all.length - 1 }[e.key];
  if (to >= 0) {
    e.preventDefault();
    all[to % all.length].focus();
  } else if (e.key == "Escape" || e.key == "Tab") shut(e.key == "Escape");
});
list.addEventListener("focusout", (e) => { if (!list.parentElement.contains(e.relatedTarget)) shut(); });
list.parentElement.addEventListener("mousedown", (e) => e.preventDefault()); // a press there moves no focus, which would close the list first
at("pick").addEventListener("change", async (e) => {
  const [chosen] = e.target.files;
  e.target.value = "";
  while (busy == "read") await sleep(100); // the account has news just now
  if (chosen && !file && !busy) read(chosen);
});
addEventListener("keydown", (e) => { // a held key is one press
  if (e.repeat && e.key == "Enter" && e.target.matches?.("button")) e.preventDefault();
});
all("[data-tab]").forEach((tab) => tab.addEventListener("click", () => open(tab.dataset.tab)));
addEventListener("beforeunload", (e) => {
  if ([...held].some(([id, of]) => !saved.has(id) && (of.epoch || 0) + 1 >= number)) e.preventDefault(); // not for a key that was replaced
});
// A link or a bookmark of an account, opened in this tab, changes only the address.
addEventListener("hashchange", () => {
  if (/^#0x[0-9a-f]{40}$/i.test(location.hash)) location.reload();
  else if (address) history.replaceState(null, "", "#" + address); // after Skip to content
});

Object.values(cards).forEach(clear);
setInterval(() => {
  if (document.hidden) return;
  if (state.ops != ops && looks()) news().catch(() => setTimeout(() => { ops = 0; }, 10000)); // asked again
  if (busy != "read") show(); // meanwhile the buttons stay as they are
}, 1000);
if (/^#0x[0-9a-f]{40}$/i.test(location.hash)) come(name(location.hash.slice(1))).catch(() => tell("No response from the network. Reload the page.", true));
show();
