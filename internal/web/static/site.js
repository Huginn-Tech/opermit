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

// ---- Theme. No choice means that of the system. The file is loaded in the
// head without defer, so this part runs before the first paint.

const systemDark = matchMedia("(prefers-color-scheme: dark)");

function readTheme() {
  let theme;
  try { theme = localStorage.theme; } catch {}
  if (theme == "light" || theme == "dark") root.dataset.theme = theme;
  else delete root.dataset.theme;
}

function switchTheme() {
  const dark = root.dataset.theme ? root.dataset.theme == "dark" : systemDark.matches;
  const theme = dark == systemDark.matches ? (dark ? "light" : "dark") : "";
  try { localStorage.theme = theme; } catch {}
  root.classList.add("switching");
  if (theme) root.dataset.theme = theme;
  else delete root.dataset.theme;
  requestAnimationFrame(() => requestAnimationFrame(() => root.classList.remove("switching")));
}

readTheme();
root.classList.add("js");
addEventListener("storage", readTheme);

// ---- Ages count on by the server's clock: that of the visitor can be wrong.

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

// ---- Tooltips: the text of data-tip, one line each.

let tip, tipOf, tipTimer, tipHidden = 0, touch = false;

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
  tipOf = el;
  const box = el.getBoundingClientRect(), chart = el.closest("[data-tips]");
  const above = (chart || el).getBoundingClientRect().top - tip.offsetHeight - 8, below = box.bottom + 6;
  const under = above < 8 || el.closest("tbody") && below + tip.offsetHeight < innerHeight;
  tip.style.top = (under ? below : above) + "px";
  tip.style.left = Math.max(8, Math.min(x ?? box.left, root.clientWidth - tip.offsetWidth - 8)) + "px";
}

function hideTip() {
  clearTimeout(tipTimer);
  if (!tipOf) return;
  if (tip && !tip.hidden) tipHidden = Date.now();
  if (tipOf.getAttribute("aria-describedby") == "tip") tipOf.removeAttribute("aria-describedby");
  if (tip) tip.hidden = true;
  tipOf = null;
}

document.addEventListener("pointerover", (e) => {
  const el = e.target.closest("[data-tip]");
  if (e.pointerType == "touch" || el == tipOf) return;
  if (tipOf?.matches(".done") && tipOf.contains(e.target)) return; // it says "Copied"
  hideTip();
  if (!el) return;
  tipOf = el;
  const wait = el.closest("[data-tips]") || Date.now() - tipHidden < 400 ? 0 : 350;
  tipTimer = setTimeout(() => el.isConnected && showTip(el, el.dataset.tip, el.closest("[data-tips]") ? undefined : e.clientX), wait);
});
root.addEventListener("pointerleave", hideTip);
document.addEventListener("pointerdown", (e) => { touch = e.pointerType == "touch"; });
document.addEventListener("focusin", (e) => {
  const el = e.target.closest("[data-tip]");
  if (!el || !e.target.matches(":focus-visible")) return;
  hideTip();
  showTip(el, el.dataset.tip);
  el.setAttribute("aria-describedby", "tip");
});
document.addEventListener("focusout", hideTip);

// reach lets the keyboard stop at headings and column names with a tooltip. On
// a phone the column names are out of sight.
function reach(from) {
  const names = matchMedia("(max-width: 767px)").matches ? "h2[data-tip]" : "h2[data-tip], th [data-tip]";
  for (const el of all(names, from)) if (!el.closest("a") && !el.querySelector("a")) el.tabIndex = 0;
}
document.addEventListener("scroll", () => {
  if (tipOf?.getAttribute("aria-describedby") == "tip") showTip(tipOf, tipOf.dataset.tip); // scrolled by the focus itself
  else hideTip();
}, { capture: true, passive: true });

// ---- Copy

async function copy(button) {
  let done = true;
  try { await navigator.clipboard.writeText(button.dataset.copy); } catch { done = false; }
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

// ---- Menu of a narrow window

function openMenu(open) {
  get(".top")?.classList.toggle("menu", open);
  get(".burger")?.setAttribute("aria-expanded", open);
}

// ---- Search. The form works alone; the list shows matches while typing.

let form, field, list, asked, askTimer, marked = -1;

function showMatches(nodes) {
  list.replaceChildren(...nodes);
  list.hidden = !nodes.length;
  field.setAttribute("aria-expanded", !list.hidden);
  const options = all("[role=option]", list);
  options.forEach((a, i) => { a.id = "match-" + i; a.tabIndex = -1; });
  if (!list.hidden) say(options.length ? options.length + (options.length > 1 ? " matches" : " match") : list.textContent);
  mark(-1);
}

function mark(i) {
  marked = i;
  all("[role=option]", list).forEach((a, k) => a.setAttribute("aria-selected", k == i));
  if (i < 0) field.removeAttribute("aria-activedescendant");
  else field.setAttribute("aria-activedescendant", "match-" + i);
}

async function suggest() {
  asked?.abort();
  asked = new AbortController();
  const { signal } = asked, q = field.value.trim();
  let matches = [];
  try {
    if (q) matches = [...(await load("/search?part=matches&q=" + encodeURIComponent(q), signal)).body.childNodes];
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
    // left with the focus, the field would take the page along to its place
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
  addEventListener("resize", () => document.body.classList.remove("seek"));
  scrolled();
}

// ---- Signatures: a quarter disc for each byte. Its low two bits turn it, the
// high two give the tone, and zero is a point. CSS gives the canvas its size.

function drawSignature(canvas) {
  const width = canvas.clientWidth, height = canvas.clientHeight, most = Number(canvas.dataset.cell) || Infinity;
  const bytes = Uint8Array.from(atob(canvas.dataset.sig), (c) => c.charCodeAt(0)), n = bytes.length;
  if (!width || !height || !n) return;
  const lines = Math.max(1, Math.round(Math.sqrt(n * height / width)));
  const cell = Math.min(most, height / lines), columns = cell < most ? Math.ceil(n / lines) : Math.floor(width / cell);
  const pitch = width / columns, r = Math.min(cell, pitch) - Math.min(1, cell * .12);
  const scale = Math.max(2, devicePixelRatio), snap = (v) => Math.round(v * scale) / scale;
  const style = getComputedStyle(canvas), tones = [0, 1, 2, 3, 4].map((i) => style.getPropertyValue("--b" + i).trim());
  canvas.width = Math.round(width * scale);
  canvas.height = Math.round(height * scale);
  const g = canvas.getContext("2d");
  g.scale(scale, scale);
  bytes.forEach((b, i) => {
    const x = snap(i % columns * pitch), y = snap(Math.floor(i / columns) * cell), turn = b & 3;
    g.fillStyle = tones[b ? 1 + (b >> 6) : 0];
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
systemDark.addEventListener("change", drawSignatures);

// ---- Live. /live says where the chain and the index stand. When that differs
// from what the page was made from, the page is asked for again and its
// elements with data-live are replaced by id. The server is the one source of
// markup: nothing is built here.

const every = 4000;
let state;                 // what the page shows: the answer of /live it was made from
let timer, leave, asking = false, misses = 0, ticked = 0;
let outdated = false;      // the site was deployed anew: this page keeps its own parts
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

// poll asks /live, which answers when something has happened, or after twenty
// seconds. Then it asks again.
async function poll() {
  clearTimeout(timer);
  if (asking || document.hidden) return;
  asking = true;
  leave = new AbortController();
  const { signal } = leave, from = Date.now(), limit = setTimeout(() => leave.abort("no answer"), 30000);
  let soon = false;
  try {
    const known = stand(state), response = await fetch("/live?after=" + known, { signal });
    if (!response.ok) throw new Error(response.status);
    const now = await response.json();
    setClock(now.now);
    await follow(now);
    connected(true, now.late);
    // Not when the server does not let us wait, its pages lag behind or this page is of another build.
    soon = !outdated && state.head >= now.head && state.ops >= now.ops && (Date.now() - from > 1000 || stand(now) != known);
  } catch {
    soon = signal.aborted && signal.reason != "no answer";
    if (!soon) connected(false);
  }
  clearTimeout(limit);
  asking = false;
  if (document.hidden) return;
  // After a failure ever later, and never all pages at the same moment.
  const wait = misses ? Math.min(60000, every * 2 ** misses) * (.5 + Math.random() / 2) : (soon ? 200 : every) * (.9 + Math.random() / 5);
  timer = setTimeout(poll, wait);
}

function connected(yes, late) {
  misses = yes ? 0 : misses + 1;
  const { classList } = document.body, lost = misses > 1;
  if (lost != classList.contains("lost")) say(lost ? "Connection lost" : "Connected");
  classList.toggle("lost", lost);
  if (yes || lost) classList.toggle("late", lost || late);
}

// follow brings the page to the state of an answer.
async function follow(now) {
  if (now.head != state.head) {
    for (const el of all("[data-head]")) {
      el.textContent = num(now.head);
      el.closest("a[href^='/block/']")?.setAttribute("href", "/block/" + now.head);
    }
  }
  outdated = now.build != state.build;
  if (outdated) return;
  const changed = (key) => key > 0 ? now.finalized >= key && state.finalized < key : now[key] != state[key];
  const live = all("[data-live]"), due = live.filter((el) => el.dataset.live.split(" ").some(changed));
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
  state = now;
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

// markup is an element as text, without its ages.
const markup = (el) => el.outerHTML.replace(/(<time[^>]*>)[^<]*/g, "$1");

function offer(el, page) {
  const next = page.getElementById(el.id), text = markup(next);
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

const ids = (el) => all("[data-id]", el).map((e) => e.dataset.id);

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
      moves ||= now.join() != old.join();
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
  for (const e of all("[data-id]", next)) if (!had.has(e.dataset.id)) e.classList.add("fresh");
  for (const e of all("[data-n]", next)) if (count(e) > counts.get(e.dataset.n)) e.classList.add("grew");
  setAges(next);
  reach(next);
  waiting.delete(el);
  el.replaceWith(next);
  arrive(el, next);
  all("canvas[data-sig]", next).forEach((canvas) => sized.observe(canvas));
  if (left) next.querySelector(".tw").scrollLeft = left;
  if (active) {
    const links = all("a[href]", next), href = active.getAttribute("href");
    const same = href ? links.find((a) => a.getAttribute("href") == href) : all("[data-tip]", next).find((e) => e.textContent == active.textContent);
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

// ---- Show more: the rows of the next page, under those that are here.

async function showMore(link) {
  if (extending) return;
  extending = true;
  const el = link.closest("[data-live]"), keyboard = link.matches(":focus-visible");
  try {
    const next = (await load(link.href)).getElementById(el.id), has = new Set(ids(el)), y = scrollY;
    const rows = all("tr[data-id]", next).filter((row) => !has.has(row.dataset.id));
    setAges(next);
    addRows(el, rows, next.querySelector("[data-more]"));
    scrollTo(scrollX, y); // the browser can follow the button down
    if (keyboard && !link.isConnected) rows[0]?.querySelector("a").focus({ preventScroll: true });
  } catch {
    location.href = link.href;
  }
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

// ---- Start, and the listeners that cover the whole page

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
  if (at("[data-copy]")) copy(at("[data-copy]"));
  else if (at(".theme")) switchTheme();
  else if (at(".look")) openSearch();
  else if (more && plain) {
    e.preventDefault();
    showMore(more);
  } else if (fresh) {
    const list = fresh.closest("[data-hold]"), keyboard = fresh.matches(":focus-visible");
    release(list);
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
});

document.addEventListener("visibilitychange", () => {
  if (!document.hidden) {
    tick();
    poll();
    return;
  }
  leave?.abort(); // nobody waits any more
  if (outdated && get("[data-live]") && !inUse()) {
    location.reload(); // out of sight, so nobody sees it change
  }
});
addEventListener("online", poll);
addEventListener("pageshow", (e) => {
  if (!e.persisted) return;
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
});
