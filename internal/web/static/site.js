// The script of every page. A page is complete without it: the server renders
// all rows, numbers and links, and the script works by the attributes it finds.
"use strict";

const root = document.documentElement;
const get = (selector) => document.querySelector(selector);
const num = (n) => n.toLocaleString("en-US");
const say = (text) => { get("#say").textContent = text; };

// all returns what matches in an element, itself included.
const all = (selector, from = document) =>
  [...(from.matches?.(selector) ? [from] : []), ...from.querySelectorAll(selector)];

// Theme. Dark, unless the visitor chose light. The file is loaded in the
// head without defer, so this part runs before the first paint.

function readTheme() {
  let theme;
  try { theme = localStorage.theme; } catch {}
  showTheme(theme == "light");
}

function switchTheme() {
  const light = !root.dataset.theme;
  try { localStorage.theme = light ? "light" : ""; } catch {}
  showTheme(light);
}

function showTheme(light) {
  if (light) root.dataset.theme = "light";
  else delete root.dataset.theme;
  get("meta[name=theme-color]").content = light ? "#0b3b2b" : "#0c2a1f"; // --bar, for the browser's own
}

readTheme();
root.classList.add("js");
addEventListener("storage", readTheme);

// Ages count on by the server's clock: that of the visitor can be wrong.

let skew = 0; // the server's clock minus ours

// setClock takes a reading of the server's clock that arrived at our time at.
// A reading is late by its way here, so the highest is the best one; only when
// our own clock was changed does a lower one count.
function setClock(server, at = Date.now()) {
  if (server - at > skew || server - at < skew - 2000) skew = server - at;
}

function age(ms) {
  const s = Math.max(0, Math.floor(ms / 1000)), h = Math.floor(s / 3600);
  const two = (n) => String(n).padStart(2, "0");
  if (s < 60) return s + "s";
  if (s < 600) return Math.floor(s / 60) + "m " + two(s % 60 - s % 5) + "s";
  if (s < 3600) return Math.floor(s / 60) + "m";
  if (h < 24) return h + "h " + two(Math.floor(s % 3600 / 60)) + "m";
  return Math.floor(h / 24) + "d" + (h < 240 ? " " + h % 24 + "h" : "");
}

function setAges(from) {
  for (const time of all("time[datetime]", from)) {
    const text = age(Date.now() + skew - Date.parse(time.dateTime)) + (time.dataset.tail || "");
    if (time.textContent != text) time.textContent = text;
  }
}

// Tooltips: the text of data-tip, one line each.

// said is that text. A dot of the activity chart has only what is its own: the
// ends of the hash, the time, the bytes of the signature, the validation gas
// and what went wrong.
function said(el) {
  const text = el.dataset.tip;
  if (!el.matches(".stack a")) return text;
  const [, from, to, time, bytes, gas, wrong] = text.match(/^(.{4})(.{4}) (\S+) (\d+) (\d+) ?(.*)/);
  return `0x${from}…${to}, ${el.closest("[data-day]").dataset.day}, ${time} UTC\n${wrong || "Success"}\n${num(+bytes)}-byte signature\n` +
    (gas > 0 ? num(+gas) + " validation gas" : "Validation gas not measured");
}

let tip, tipOf, tipTimer, tipLeft, tipHidden = 0, touch = false;

function showTip(el, text, x) {
  clearTimeout(tipTimer);
  if (!tip) {
    tip = document.createElement("div");
    tip.className = "tip";
    tip.id = "tip";
    tip.setAttribute("role", "tooltip");
    document.body.append(tip);
  }
  tip.replaceChildren(...text.split("\n").map((line) => {
    const div = document.createElement("div");
    div.textContent = line;
    return div;
  }));
  tip.hidden = false;
  tip.style.left = "0"; // as wide as its text, not as the room beside its last place
  tipOf = el;
  const box = el.getBoundingClientRect(), chart = el.closest("[data-tips]");
  const above = (chart || el).getBoundingClientRect().top - tip.offsetHeight - 8, below = box.bottom + 6;
  const under = above < 8 || el.closest("tbody") && below + tip.offsetHeight < innerHeight;
  tip.style.top = (under ? below : above) + "px";
  tip.style.left = Math.max(8, Math.min(x ?? box.left, root.clientWidth - tip.offsetWidth - 8)) + "px";
  // The pointer can move onto it, unless it lies on something else to press or in the way to the next row.
  tip.style.pointerEvents = chart || el.closest("tbody") || covers(tip.getBoundingClientRect()) ? "none" : "auto";
}

function covers(box) {
  return all("a, button, input, select, textarea, label, summary, tr[data-go], .figs > div:has(.fig > a), [data-tip]").some((el) => {
    const { left, right, top, bottom } = el.getBoundingClientRect();
    return !el.contains(tipOf) && left < box.right && right > box.left && top < box.bottom && bottom > box.top;
  });
}

function hideTip() {
  clearTimeout(tipTimer);
  clearTimeout(tipLeft);
  tipLeft = 0;
  if (!tipOf) return;
  if (tip && !tip.hidden) tipHidden = Date.now();
  if (tipOf.getAttribute("aria-describedby") == "tip") tipOf.removeAttribute("aria-describedby");
  if (tip) tip.hidden = true;
  tipOf = null;
}

document.addEventListener("pointerover", (e) => {
  const el = e.target.closest("[data-tip]"), over = tip?.contains(e.target);
  if (e.pointerType == "touch") return;
  if (!el && !over && tip?.hidden === false && tip.style.pointerEvents == "auto") { // perhaps on its way there
    tipLeft ||= setTimeout(hideTip, 200);
    return;
  }
  clearTimeout(tipLeft);
  tipLeft = 0;
  if (over || el == tipOf) return;
  if (tipOf?.matches(".done") && tipOf.contains(e.target)) return; // it says "Copied"
  hideTip();
  if (!el) return;
  tipOf = el;
  const wait = el.closest("[data-tips]") || Date.now() - tipHidden < 400 ? 0 : 350;
  tipTimer = setTimeout(() => el.isConnected && showTip(el, said(el), el.closest("[data-tips]") ? undefined : e.clientX), wait);
});
root.addEventListener("pointerleave", hideTip);
let beside = false; // a finger has no Escape: a press beside the open menu or search only closes them
document.addEventListener("pointerdown", (e) => {
  touch = e.pointerType == "touch";
  beside = touch && !!get(".top.menu, .seek, #sug:not([hidden])") && !e.target.closest(".top, .find");
});
document.addEventListener("pointercancel", () => { beside = false; }); // the finger moved the page
document.addEventListener("click", (e) => {
  if (!beside) return;
  beside = false;
  e.preventDefault();
  e.stopPropagation();
  openMenu(false);
  if (list) closeSearch();
}, true);
document.addEventListener("focusin", (e) => {
  const el = e.target.closest("[data-tip]");
  if (!el || !e.target.matches(":focus-visible")) return;
  hideTip();
  showTip(el, el.dataset.tip);
  el.setAttribute("aria-describedby", "tip");
});
document.addEventListener("focusout", hideTip);

// reach lets the keyboard stop at headings and column names with a tooltip. In
// a narrow window CSS clips the column names and the schemes of some tables:
// those are out of sight, and it passes over them and their links.
function reach(from) {
  const clipped = (box) => box && getComputedStyle(box).clipPath != "none";
  for (const el of all("h2[data-tip], th [data-tip], th a, .by a", from)) {
    if (!el.matches("a") && (el.closest("a") || el.querySelector("a"))) continue;
    el.tabIndex = ["th", "thead", ".by"].some((box) => clipped(el.closest(box))) ? -1 : 0;
  }
}
addEventListener("resize", () => reach(document));
document.addEventListener("scroll", (e) => {
  if (tipOf?.getAttribute("aria-describedby") == "tip") showTip(tipOf, tipOf.dataset.tip); // scrolled by the focus itself
  else if (e.target != tipOf) hideTip(); // a field that is emptied scrolls back
}, { capture: true, passive: true });

// Copy

// guide is the text of the guide, for the account and in the language on the page.
async function guide(from) {
  const asks = new URLSearchParams(location.search);
  asks.set("language", get("[name=language]:checked").value);
  const reply = await fetch(from + "?" + asks);
  if (!reply.ok) throw new Error(reply.status);
  return new Blob([await reply.text()], { type: "text/plain" });
}

async function copy(button) {
  let done = true;
  const { copy: text, from } = button.dataset;
  try { // the text that is loaded goes in as a promise: Safari allows no copy a moment after the press
    await (from ? navigator.clipboard.write([new ClipboardItem({ "text/plain": guide(from) })]) : navigator.clipboard.writeText(text));
  } catch { done = false; }
  const sign = button.querySelector("use"), word = done ? "Copied" : "Not copied";
  hideTip();
  showTip(button, word);
  say(word);
  button.classList.toggle("done", done);
  if (done) sign?.setAttribute("href", "#i-ok");
  clearTimeout(button.timer);
  button.timer = setTimeout(() => {
    button.classList.remove("done");
    sign?.setAttribute("href", "#i-copy");
    say("");
    if (tipOf == button) hideTip();
  }, 1200);
}

// A private key stays in the browser: no field keeps a key file, whichever way it came.

const secret = /mldsaSeed|(private_?key|mnemonic)\W{0,3}[:=]/i;
for (const type of ["paste", "drop", "input"]) addEventListener(type, (e) => {
  const field = e.target;
  if (!field.matches?.("input:not([type=file]), textarea")) return;
  const text = type == "input" ? field.value : (e.clipboardData || e.dataTransfer)?.getData("text");
  if (!secret.test(text)) return;
  e.preventDefault();
  e.stopImmediatePropagation();
  if (type == "input") {
    field.value = "";
    field.dispatchEvent(new Event("input", { bubbles: true }));
    field.blur(); // what is still being typed goes nowhere
  }
  const why = "This text holds a private key. Nothing was sent.";
  hideTip();
  showTip(field, why);
  say(why);
}, true);

// Menu of a narrow window

function openMenu(open) {
  get(".top")?.classList.toggle("menu", open);
  get(".burger")?.setAttribute("aria-expanded", open);
}

// Search. The form works alone; the list shows matches while typing.

let form, field, list, asked, askTimer, marked = -1;

function showMatches(nodes) {
  list.replaceChildren(...nodes);
  list.hidden = !nodes.length;
  field.setAttribute("aria-expanded", !list.hidden);
  const options = all("[role=option]", list);
  options.forEach((a, i) => { a.id = "match-" + i; a.tabIndex = -1; });
  if (!list.hidden) say(options.length ? options.length + (options.length > 1 ? " matches" : " match") : list.innerText);
  mark(-1);
}

function mark(i) {
  marked = i;
  all("[role=option]", list).forEach((a, k) => a.setAttribute("aria-selected", k == i));
  if (i < 0) field.removeAttribute("aria-activedescendant");
  else field.setAttribute("aria-activedescendant", "match-" + i);
}

// started tells whether an input is too short to be found yet: a word takes
// three characters, a hash four or two after 0x, and a number the three digits
// after its comma or the whole word "bytes".
const started = (q) => /^(.{0,2}|0x.?|[\da-f]{3}|[\d,]+(,\d{0,2}|by?t?))$/i.test(q.replace(/[-_ #]/g, ""));

async function suggest() {
  asked?.abort();
  asked = new AbortController();
  const { signal } = asked, q = field.value.trim();
  let matches = [];
  try {
    if (q && !secret.test(q)) {
      const { body } = await load("/search?part=matches&q=" + encodeURIComponent(q), signal);
      if (!started(q) || body.querySelector("[role=option]")) matches = [...body.childNodes];
    }
  } catch {}
  if (!signal.aborted) showMatches(matches);
}

function closeSearch() {
  clearTimeout(askTimer);
  asked?.abort();
  if (!list.hidden) showMatches([]);
  document.body.classList.remove("seek");
}

// openSearch brings the field under the bar when the page is scrolled or has it
// only there.
function openSearch() {
  const box = form.getBoundingClientRect(), body = document.body;
  if ((get(".bare") || box.top < get(".top").offsetHeight) && !body.classList.contains("seek")) {
    body.style.setProperty("--fx", box.left + "px");
    body.style.setProperty("--fw", box.width + "px");
    body.classList.add("seek");
  }
  field.focus({ preventScroll: true });
}

function searchKey(e) {
  const options = all("[role=option]", list), n = options.length;
  if ((e.key == "ArrowDown" || e.key == "ArrowUp") && n) {
    e.preventDefault();
    mark(e.key == "ArrowDown" ? (marked + 1) % n : (Math.max(marked, 0) + n - 1) % n);
  } else if (e.key == "Enter" && options[marked]) {
    e.preventDefault();
    options[marked].click();
  } else if (e.key == "Escape") {
    if (list.hidden) field.value = "";
    // with the focus still in the field, the page would scroll to the field's place
    if (document.body.classList.contains("seek")) get(".look").focus({ preventScroll: true });
    closeSearch();
  }
}

function startSearch() {
  form = get(".find");
  field = form?.querySelector("input");
  list = form?.querySelector(".sug");
  if (!list) return;
  field.addEventListener("input", () => {
    clearTimeout(askTimer);
    askTimer = setTimeout(suggest, 120);
  });
  field.addEventListener("focus", () => { if (field.value) { field.select(); suggest(); } });
  field.addEventListener("keydown", searchKey);
  form.addEventListener("focusout", (e) => { if (e.relatedTarget && !form.contains(e.relatedTarget)) closeSearch(); });
  const scrolled = () => {
    document.body.classList.toggle("away", scrollY > 40);
    if (scrollY <= 6) document.body.classList.remove("seek");
  };
  addEventListener("scroll", scrolled, { passive: true });
  // Another width moves the place of the field. A keyboard on the screen changes only the height.
  let width = innerWidth;
  addEventListener("resize", () => {
    if (innerWidth != width) {
      document.body.classList.remove("seek");
      get("main").style.minHeight = ""; // see "Of the operation data"
    }
    width = innerWidth;
  });
  scrolled();
}

// Signatures: a quarter disc for each byte. Its low two bits turn it, the
// high two give the tone, and zero is a point. CSS gives the canvas its size.
// The 65 bytes of a wallet, after the 2,420 of ML-DSA-44, stand at the end of
// the last line, in the tones of text.

function drawSignature(canvas) {
  const width = canvas.clientWidth, height = canvas.clientHeight, most = Number(canvas.dataset.cell) || Infinity;
  const bytes = Uint8Array.from(atob(canvas.dataset.sig), (c) => c.charCodeAt(0)), n = bytes.length;
  if (!width || !height || !n) return;
  const lines = Math.max(1, Math.round(Math.sqrt(n * height / width)));
  const cell = Math.min(most, height / lines), columns = cell < most ? Math.ceil(n / lines) : Math.floor(width / cell);
  const pitch = width / columns, r = Math.min(cell, pitch) - Math.min(1, cell * .12);
  const scale = Math.max(2, devicePixelRatio), snap = (v) => Math.round(v * scale) / scale;
  const style = getComputedStyle(canvas), tones = [0, 1, 2, 3, 4, 5, 6, 7].map((i) => style.getPropertyValue("--b" + i).trim());
  const own = n == 2485 && columns >= 65 ? n - 65 : n;
  canvas.width = Math.round(width * scale);
  canvas.height = Math.round(height * scale);
  const g = canvas.getContext("2d");
  g.scale(scale, scale);
  bytes.forEach((b, i) => {
    const [column, line] = i < own ? [i % columns, Math.floor(i / columns)] : [columns - n + i, Math.ceil(n / columns) - 1];
    const x = snap(column * pitch), y = snap(line * cell), turn = b & 3;
    g.fillStyle = tones[!b ? 0 : i < own ? 1 + (b >> 6) : Math.min(7, 5 + (b >> 6))];
    if (!b) return g.fillRect(x + cell / 2 - 1, y + cell / 2 - 1, 1.5, 1.5);
    const cx = x + (turn == 1 || turn == 2 ? r : 0), cy = y + (turn > 1 ? r : 0);
    g.beginPath();
    g.moveTo(cx, cy);
    g.arc(cx, cy, r, turn * Math.PI / 2, (turn + 1) * Math.PI / 2);
    g.fill();
  });
}

const drawSignatures = () => all("canvas[data-sig]").forEach(drawSignature);
const sized = new ResizeObserver((entries) => entries.forEach((e) => drawSignature(e.target))); // the first time too
new MutationObserver(drawSignatures).observe(root, { attributeFilter: ["data-theme"] });

// Live. /live says where the chain and the index stand. When that differs
// from what the page was made from, the page is asked for again and its
// elements with data-live are replaced by id. The server is the one source of
// markup: nothing is built here.

const every = 4000;
let state;                 // what the page shows: the answer of /live it was made from
let timer, leave, asking = false, misses = 0, ticked = 0;
let outdated = false;      // the site was deployed anew: this page keeps its own parts
let touched = Date.now();  // when the visitor last did something here
let extending = false;     // rows of Show more are on their way
const given = new WeakMap(); // the markup of a live element as the server sent it
const waiting = new Map();   // live element -> its new version, not shown yet

// load fetches a page of the site, or a part of one, without running it.
async function load(url, signal = AbortSignal.timeout(10000)) {
  const response = await fetch(url, { signal });
  if (!response.ok && response.status != 404) throw new Error(response.status);
  const page = new DOMParser().parseFromString(await response.text(), "text/html");
  const from = page.body.dataset.state;
  if (from && JSON.parse(from).build != state?.build) throw new Error("another build");
  return page;
}

// stand is where an answer or a page stands, as /live reads it.
const stand = (at) => at.head + "." + at.finalized + "." + at.ops;

// turn changes every ten minutes, and so at midnight UTC: what is counted over
// a day changes without an operation too.
const turn = (at) => Math.floor(at.now / 600000);

// poll asks /live, which answers when something has happened, or after twenty
// seconds, and after a failure at once. Then it asks again.
async function poll() {
  clearTimeout(timer);
  if (asking || document.hidden) return;
  asking = true;
  leave = new AbortController();
  const { signal } = leave, from = Date.now(), limit = setTimeout(() => leave.abort("no answer"), 30000);
  let soon = false;
  try {
    const known = stand(state), response = await fetch(misses ? "/live" : "/live?after=" + known, { signal });
    if (!response.ok) throw new Error(response.status);
    const now = await response.json();
    setClock(now.now);
    await follow(now);
    connected(true, now.late);
    // Not when the server does not let us wait or its pages lag behind.
    soon = state.head >= now.head && state.ops >= now.ops && (Date.now() - from > 1000 || stand(now) != known);
  } catch {
    soon = signal.aborted && signal.reason != "no answer";
    if (!soon) connected(false);
  }
  clearTimeout(limit);
  asking = false;
  if (document.hidden) return;
  // After a failure ever later, and never all pages at the same moment.
  const wait = misses ? Math.min(20000, every * 2 ** misses) * (.5 + Math.random() / 2) : (soon ? 200 : every) * (.9 + Math.random() / 5);
  timer = setTimeout(poll, wait);
}

function connected(yes, late) {
  misses = yes ? 0 : misses + 1;
  const { classList } = document.body, lost = misses > 1;
  if (lost != classList.contains("lost")) say(lost ? "Connection lost" : "Connected");
  classList.toggle("lost", lost);
  if (!yes && !lost) return;
  classList.toggle("late", lost || late);
  get(".net").dataset.tip = lost ? "Connection lost" : late ? "No new blocks" : "Latest block";
}

// follow brings the page to the state of an answer. A page of another build
// takes only the parts that have an address of their own, until it is loaded
// anew.
async function follow(now) {
  outdated = now.build != state.build;
  if (outdated && resting() && spare()) return location.reload();
  const turned = turn(now) != turn(state);
  const changed = (key) => key > 0 ? now.finalized >= key && state.finalized < key : now[key] != state[key] || key == "ops" && turned;
  const live = all("[data-live]"), due = live.filter((el) => el.dataset.live.split(" ").some(changed) && (!outdated || el.dataset.src));
  if (due.some((el) => !el.dataset.src)) {
    await new Promise((done) => setTimeout(done, Math.random() * 400)); // a whole page: not all at the same moment
    const page = await load(location.href);
    const there = live.filter((el) => page.getElementById(el.id));
    if (there.length < live.length && !inUse()) return location.reload(); // it has become another page
    there.forEach((el) => offer(el, page));
    now = JSON.parse(page.body.dataset.state);
  } else {
    for (const el of due) offer(el, await load(el.dataset.src));
  }
  state = { ...now, build: state.build };
  for (const el of all("[data-head]")) {
    el.textContent = num(now.head);
    el.closest("a[href^='/block/']")?.setAttribute("href", "/block/" + now.head);
  }
  release();
}

// inUse tells whether the page holds something of the visitor's, which a reload
// would lose: a changed field, or what a script of the page marks with
// data-busy on the root element. Such a page is never reloaded from here.
function inUse() {
  const changed = (el) => {
    if (el.matches("select")) return el.selectedIndex != Math.max(0, [...el.options].findLastIndex((o) => o.defaultSelected));
    return el.matches("[type=radio], [type=checkbox]") ? el.checked != el.defaultChecked : el.value != el.defaultValue;
  };
  return "busy" in root.dataset || all("input, textarea, select").some(changed);
}

// resting tells whether the visitor has left the page alone for a minute.
const resting = () => Date.now() - touched > 60000 && !get(":focus-visible") && getSelection().isCollapsed;

// spare tells whether an outdated page can be loaded anew without a loss: not
// what was opened in it, nor the rows of Show more.
const spare = () => get("[data-live]") && !inUse() && !get("details[open]") && !all("[data-live]").some((el) => el.extended);

// markup is an element as text, without its ages.
const markup = (el) => el.outerHTML.replace(/(<time[^>]*>)[^<]*/g, "$1");

function offer(el, page) {
  const next = page.getElementById(el.id);
  if (!next) return;
  const text = markup(next);
  if (text == given.get(el)) return waiting.delete(el);
  given.set(next, text);
  waiting.set(el, next);
}

// held tells whether somebody is reading a list.
function held(area) {
  if (!area.matches("[data-hold]")) return false;
  const selection = getSelection();
  return area.getBoundingClientRect().top < 0 || area.querySelector(":focus-visible") ||
    area.matches(":hover") && matchMedia("(hover: hover)").matches ||
    !selection.isCollapsed && area.contains(selection.anchorNode);
}

// The rows and dots of operations. A dot is known by its link.
const marks = (el) => all("[data-id], .stack a", el);
const idOf = (e) => e.dataset.id || e.getAttribute("href");
const ids = (el) => marks(el).map(idOf);

// release shows what waits. Where rows would move under the reader it stays,
// and the button of the list says how many are new; asked is the list whose
// button was pressed.
function release(asked) {
  if (extending) return;
  const area = (el) => el.closest("[data-hold]") || el;
  for (const place of new Set([...waiting.keys()].map(area))) {
    const pairs = [...waiting].filter(([el]) => area(el) == place), button = place.querySelector("[data-new]");
    let fresh = 0, moves = false;
    for (const [el, next] of pairs) {
      keepRows(el, next);
      const old = ids(el), now = ids(next), had = new Set(old);
      fresh += now.filter((id) => !had.has(id)).length;
      moves ||= now.join() != old.join() || all("tr", next).length != all("tr", el).length; // rows of key changes have no id
    }
    const wait = moves && place != asked && held(place);
    if (!wait) pairs.forEach(([el, next]) => swap(el, next));
    else if (button) button.textContent = fresh ? num(fresh) + " new" : "Update";
    if (button) button.hidden = !wait;
  }
}

const count = (el) => Number(el.textContent.replace(/\D/g, ""));

function swap(el, next) {
  const had = new Set(ids(el)), counts = new Map(all("[data-n]", el).map((n) => [n.dataset.n, count(n)]));
  const active = el.contains(document.activeElement) && document.activeElement, left = el.querySelector(".tw")?.scrollLeft;
  for (const e of marks(next)) if (!had.has(idOf(e))) e.classList.add("fresh");
  for (const e of all("[data-n]", next)) if (count(e) > counts.get(e.dataset.n)) e.classList.add("grew");
  setAges(next);
  waiting.delete(el);
  el.replaceWith(next);
  reach(next);
  arrive(el, next);
  all("canvas[data-sig]", next).forEach((canvas) => sized.observe(canvas));
  if (left) next.querySelector(".tw").scrollLeft = left;
  if (active) {
    const links = all("a[href]", next), href = active.getAttribute("href");
    const same = href ? links.find((a) => a.getAttribute("href") == href)
      : all("[data-tip], [data-copy]", next).find((e) => e.textContent == active.textContent && e.ariaLabel == active.ariaLabel);
    (same || links[0])?.focus({ preventScroll: true });
  }
  if (tipOf && !tipOf.isConnected) hideTip();
}

// arrive moves the latest blocks on by those that are new. A block comes in
// above the line and goes down to it when it is final. After a longer absence
// they only stand there.
function arrive(el, next) {
  const blocks = all(".blocks a", next), high = new Map(all(".blocks a", el).map((a) => [a.href, a.matches(".open")]));
  const fresh = blocks.filter((a) => !high.has(a.href)).length;
  if (blocks.length < 2 || fresh > 3 || matchMedia("(prefers-reduced-motion: reduce)").matches) return;
  const by = fresh * (blocks[1].offsetLeft - blocks[0].offsetLeft), up = (yes) => yes ? -6 : 0;
  for (const a of blocks) {
    const from = up(high.get(a.href) ?? true), to = up(a.matches(".open"));
    if (!by && from == to) continue;
    const frames = { transform: [`translate(${by}px, ${from}px)`, `translate(0, ${to}px)`] };
    if (from < to) frames.backgroundColor = ["var(--wait)", getComputedStyle(a).backgroundColor];
    a.animate(frames, { duration: 600, easing: "cubic-bezier(.3, .6, .3, 1)" });
  }
}

// Show more: the rows of the next page, under those that are here.

async function showMore(link) {
  if (extending) return;
  extending = true;
  const el = link.closest("[data-live]"), keyboard = link.matches(":focus-visible"), text = link.textContent;
  link.style.width = link.offsetWidth + "px";
  const slow = setTimeout(() => say(link.textContent = "Loading"), 300);
  try {
    const next = (await load(link.href)).getElementById(el.id), has = new Set(ids(el)), y = scrollY;
    const rows = all("tr[data-id]", next).filter((row) => !has.has(row.dataset.id));
    setAges(next);
    addRows(el, rows, next.querySelector("[data-more]"));
    reach(el);
    scrollTo(scrollX, y); // the browser can follow the button down
    if (keyboard && !link.isConnected) rows[0]?.querySelector("a").focus({ preventScroll: true });
  } catch (error) {
    if (error.message == "another build") location.href = link.href;
    else {
      clearTimeout(slow);
      say(link.textContent = "No response");
      await new Promise((done) => setTimeout(done, 1500));
      link.textContent = text;
    }
  }
  clearTimeout(slow);
  extending = false;
}

function addRows(el, rows, link) {
  el.extended = true;
  el.querySelector("tbody").append(...rows);
  const more = el.querySelector("[data-more]"), shown = el.querySelector("[data-shown]");
  if (link) {
    more.setAttribute("href", link.getAttribute("href"));
    more.textContent = link.textContent;
  } else more?.remove();
  if (shown) shown.textContent = num((Number(shown.dataset.shown) || 1) - 1 + all("tr[data-id]", el).length);
}

// keepRows adds to the new version of such a list the rows that follow the
// last one both have.
function keepRows(el, next) {
  if (!el.extended) return;
  const has = new Set(ids(next)), rows = all("tr[data-id]", el), last = rows.findLastIndex((row) => has.has(row.dataset.id));
  if (last < 0) return; // so much is new that the two do not meet
  addRows(next, rows.slice(last + 1).map((row) => row.cloneNode(true)), el.querySelector("[data-more]"));
}

// The map of a long page scrolls along, so that the place marked in it by
// CSS is in sight. In a low window it does not fit.

function startMap() {
  const map = get(".map");
  if (!map || !CSS.supports("selector(:target-current)")) return;
  const along = () => {
    const mark = map.querySelector("a:target-current")?.getBoundingClientRect(), box = map.getBoundingClientRect();
    if (mark) map.scrollTop += Math.min(0, mark.top - box.top - 8) + Math.max(0, mark.bottom - box.bottom + 8);
  };
  addEventListener("scroll", () => requestAnimationFrame(along), { passive: true });
}

// Start, and the listeners that cover the whole page

function tick() {
  if (document.hidden) return;
  if (ticked && Date.now() - ticked > 15000) leave?.abort(); // the computer slept
  ticked = Date.now();
  setAges(document);
  release();
}

document.addEventListener("click", (e) => {
  const at = (selector) => e.target.closest(selector);
  const more = at("[data-more]"), fresh = at("[data-new]"), row = at("tr[data-go]"), hint = at("[data-tip]");
  const plain = !e.ctrlKey && !e.metaKey && !e.shiftKey;
  if (at('a[href^="#"]')?.hash == location.hash) openNamed(); // closed since: the address does not change
  if (at("[data-copy]")) copy(at("[data-copy]"));
  else if (at(".theme")) switchTheme();
  else if (at(".look")) openSearch();
  else if (more && plain) {
    e.preventDefault();
    showMore(more);
  } else if (fresh) {
    const list = fresh.closest("section"), keyboard = fresh.matches(":focus-visible");
    release(fresh.closest("[data-hold]"));
    if (list.getBoundingClientRect().top < 0) list.scrollIntoView();
    if (keyboard) list.querySelector(".fresh a")?.focus({ preventScroll: true });
  } else if (row && !at("a, button") && getSelection().isCollapsed) {
    row.querySelector("a")?.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, ctrlKey: e.ctrlKey, metaKey: e.metaKey }));
  }
  if (touch && hint && !at("a, button")) showTip(hint, hint.dataset.tip);
  if (at(".burger")) openMenu(!get(".top").classList.contains("menu"));
  else if (!at(".top")) openMenu(false);
  if (list && !at(".find, .look")) closeSearch();
});

document.addEventListener("focusout", (e) => {
  if (e.target.closest(".top") && e.relatedTarget && !e.relatedTarget.closest(".top")) openMenu(false);
});

document.addEventListener("keydown", (e) => {
  const typing = e.target.closest("input, textarea, select");
  if (e.key == "/" && !typing || e.key.toLowerCase() == "k" && (e.ctrlKey || e.metaKey)) {
    if (!list) return;
    e.preventDefault();
    openSearch();
  } else if (e.key == "Escape") {
    hideTip();
    if (get(".top.menu")) {
      openMenu(false);
      get(".burger").focus();
    }
  }
});

// The mark of what is new goes once its motion has ended.
document.addEventListener("animationend", (e) => e.target.classList.remove("fresh", "grew"));

// A form with data-auto is sent when a choice changes, without its empty fields.
document.addEventListener("change", (e) => e.target.closest("[data-auto]")?.requestSubmit());
// An arrow key opens the menu: alone it would take the next choice at once.
document.addEventListener("keydown", (e) => {
  if (!e.target.matches("[data-auto] select") || !/^Arrow/.test(e.key) || e.altKey || !e.target.showPicker) return;
  e.preventDefault();
  e.target.showPicker();
});
document.addEventListener("formdata", (e) => {
  if (!e.target.matches("[data-auto]")) return;
  for (const [name, value] of [...e.formData]) if (value === "") e.formData.delete(name);
  const signature = e.formData.get("signature"); // a scheme or a size, as the server reads it
  if (!signature) return;
  e.formData.delete("signature");
  e.formData.set(/^\d+$/.test(signature) ? "size" : "scheme", signature);
});

document.addEventListener("visibilitychange", () => {
  if (!document.hidden) {
    tick();
    poll();
    return;
  }
  leave?.abort(); // nobody waits any more
  if (outdated && !misses && spare()) location.reload(); // out of sight, so nobody sees it change
});
addEventListener("online", poll);
addEventListener("offline", () => { // the browser knows it at once, a request only after its time
  misses = 1;
  connected(false);
  leave?.abort("no answer");
});
for (const kind of ["pointermove", "pointerdown", "keydown", "scroll"]) {
  addEventListener(kind, () => { touched = Date.now(); }, { capture: true, passive: true });
}
addEventListener("pageshow", (e) => {
  if (!e.persisted) return;
  hideTip();
  readTheme();
  all("[data-auto]").forEach((form) => form.reset()); // to the choice this page was made for
  tick();
  poll();
});

// openNamed opens the part of a page that the address names.
function openNamed() {
  const part = document.getElementById(location.hash.slice(1));
  if (part?.matches("details")) part.open = true;
}
addEventListener("hashchange", openNamed);

// Of the operation data one part is open at a time, and the next can be shorter
// or stand lower. The name that was pressed stays where it is.
document.addEventListener("click", (e) => {
  const name = e.target.closest(".data summary"), main = get("main");
  if (!name) return;
  const y = name.getBoundingClientRect().top;
  main.style.minHeight = "";
  requestAnimationFrame(() => {
    const by = name.getBoundingClientRect().top - y;
    if (by > 0) main.style.minHeight = main.offsetHeight + by + "px"; // the page got too short for it
    scrollBy(0, by);
  });
});

document.addEventListener("DOMContentLoaded", () => {
  startSearch();
  openNamed();
  all("[data-live]").forEach((el) => given.set(el, markup(el)));
  reach(document);
  all("canvas[data-sig]").forEach((canvas) => sized.observe(canvas));
  state = JSON.parse(document.body.dataset.state);
  const [visit] = performance.getEntriesByType("navigation");
  skew = state.now - performance.timeOrigin - visit.responseStart;
  setInterval(tick, 1000);
  timer = setTimeout(poll, visit.type == "back_forward" ? 0 : 1000); // Back can bring an old copy
  addEventListener("focus", () => { if (misses) poll(); });
  startMap();
});
