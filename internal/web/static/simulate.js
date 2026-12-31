// The page Simulate without a new page for each answer. The form works alone:
// here its answer is taken from the page that it leads to.
"use strict";

// parsed finds the operation in JSON: it alone, the parameters of a call or a request.
function parsed(json) {
  try {
    const op = JSON.parse(json), of = op.params ?? op;
    return of[0] ?? of;
  } catch { return null; }
}

// operationIn finds an operation in pasted text: JSON as it is, or what viem
// prints. That is a line for each field, in an error with decimals and gwei and
// in a log with quotes and 12n, or the JSON of a request in a line of its own.
// It returns the text for the field, or in wrong what was not read.
function operationIn(pasted) {
  const fields = ["sender", "nonce", "factory", "factoryData", "callData", "callGasLimit", "verificationGasLimit", "preVerificationGas",
    "maxFeePerGas", "maxPriorityFeePerGas", "paymaster", "paymasterVerificationGasLimit", "paymasterPostOpGasLimit", "paymasterData", "signature"];
  // JSON in one line gets a line for each field, if that changes nothing else in it.
  const spread = (json) => {
    try {
      const all = JSON.parse(json);
      return JSON.stringify(all) == json ? JSON.stringify(all, null, 2) : json;
    } catch { return json; }
  };
  const isAddress = /^(sender|factory|paymaster)$/;
  const read = (name, value) => {
    value = value.replace(/^BigNumber \{ _hex: ("\w+"|'\w+'), .*/, "$1"); // ethers 5
    const [, , hex, whole, part = "", gwei] = value.match(/^(["'`]?)(?:(0x[\da-f]*)|(\d{1,78})(?:n|(?:\.(\d{1,9}))?( gwei))?)\1,?$/i) ?? [];
    if (hex && (isAddress.test(name) ? hex.length != 42 : /Data$|signature/.test(name) && hex.length % 2)) return;
    return hex ?? (whole && "0x" + BigInt(whole + (gwei ? part.padEnd(9, "0") : "")).toString(16));
  };

  // Copy JSON of an operation, the REST API and eth_getUserOperationByHash have it in userOperation.
  const held = (x) => x?.userOperation ?? (x && typeof x == "object" ? Object.values(x).map(held).find(Boolean) : null);
  try {
    const op = held(JSON.parse(pasted));
    if (op?.sender) return { text: JSON.stringify(op, null, 2) };
  } catch {}
  if (parsed(pasted)?.sender) return { text: spread(pasted.trim()) };
  const cut = " is cut off in the pasted text", foreign = " is not a field of the v0.7 RPC format";
  const names = {}; // of the latest line with each margin
  let op, margin, wrong, before;
  for (const line of [...pasted.split(/\r?\n/), ""]) {
    const [, space, name, said] = line.match(/^(\s*)["']?(\w+)["']?:\s*(.*)/) ?? [], end = line.search(/\S/);
    if (line.startsWith("//", end)) continue;
    const value = said?.replace(/\/\/.*/, "").trim(); // without a comment
    // A line right above the first field belongs to the operation too.
    if (!op && fields.includes(name)) [op, margin, wrong] = [{}, space, before == end && names[space] && names[space] + foreign];
    if (!op) {
      const at = line.length < 100 ? -1 : line.indexOf('{"'); // to fail on each of many short lines takes long
      const json = line.slice(at, line.lastIndexOf("}") + 1); // in a curl command a quote stands behind it
      if (at >= 0 && parsed(json)?.sender) return { text: spread(json) };
    } else if (end < 0 || end < margin.length && /[}\])]/.test(line[end])) {
      if (["sender", "nonce", "callData"].every((name) => name in op)) return { wrong, text: JSON.stringify(op, fields, 2) };
      op = null;
    } else if (space != margin) {
      wrong ||= names[margin] + cut;
    } else if (!/^(undefined|null),?$/.test(value)) {
      if (fields.includes(name)) op[name] = read(name, value);
      else wrong ||= name + foreign;
      if (name in op && !op[name]) wrong ||= name + (!value.includes("0x") ? " cannot be read in the pasted text" : isAddress.test(name) ? " is not an address in the pasted text" : cut);
    }
    if (name) names[space] = name;
    before = end;
  }
}

{
  const form = get("#simulate"), text = form.elements.op, block = form.elements.block, run = get("#simulate .run");
  const now = () => text.value + block.value;
  let current = get("#templates [aria-current]"), shown = now(), asked = 0;

  // mark puts a ground under the line that the answer is about, unless the
  // text was changed while the answer was on its way.
  function mark() {
    const line = text.dataset.line - 1, top = line * 20, hit = line >= 0 && now() == shown;
    text.classList.toggle("hit", hit);
    text.style.setProperty("--line", line);
    if (hit && (top < text.scrollTop || top > text.scrollTop + text.clientHeight - 40)) text.scrollTop = top - 80;
  }

  const sender = () => parsed(text.value)?.sender?.toLowerCase?.(), first = sender();

  // measure counts the bytes that the bundler's limit is about.
  function measure() {
    const op = parsed(text.value);
    const bytes = (name) => typeof op[name] == "string" ? Math.max(0, op[name].length - 2 >> 1) : 0;
    const names = ["factory", "factoryData", "callData", "paymaster", "paymasterData", "signature"];
    for (const el of all("#size [data-size]")) {
      el.textContent = !op ? "–" : num(el.dataset.size ? bytes("signature") : names.reduce((sum, name) => sum + bytes(name), op.paymaster ? 32 : 0));
    }
  }

  // An answer is for one text. After a change it stays, pale, until the next.
  function edited() {
    const same = now() == shown;
    get("#answer").classList.toggle("old", !same);
    if (same) current?.setAttribute("aria-current", "true");
    else current?.removeAttribute("aria-current");
    text.classList.toggle("hit", same && text.dataset.line > 0);
    measure();
  }

  async function ask(use) {
    const id = ++asked, sent = now(), body = new URLSearchParams(new FormData(form, use));
    let answered = false;
    run.ariaDisabled = "true";
    run.textContent = "Simulating";
    get("#answer").classList.add("old");
    try {
      const reply = await fetch(form.action, { method: "POST", body });
      const page = new DOMParser().parseFromString(await reply.text(), "text/html"), next = page.querySelector("#simulate textarea");
      if (id != asked) return;
      if (!next) throw 0;
      if (use?.name) text.value = next.value;
      text.dataset.line = next.dataset.line;
      for (const part of ["#answer", "#templates", "#problem"]) get(part)?.replaceWith(page.querySelector(part));
      if (use?.name) run.focus({ preventScroll: true }); // its button is gone
      answered = get("#answer .verdict");
      shown = use?.name ? now() : sent;
      current = get("#templates [aria-current]");
      edited();
      mark();
      say(get("#problem").textContent || get("#answer .badge")?.textContent || "");
    } catch {
      if (id == asked) say(get("#problem").textContent = "No response. Try again shortly.");
    }
    if (id != asked) return;
    run.ariaDisabled = null;
    // The same answer again must show too that it was asked for.
    run.textContent = answered ? "Done" : "Simulate";
    setTimeout(() => { if (!run.ariaDisabled) run.textContent = "Simulate"; }, 1500);
  }

  form.addEventListener("submit", (e) => {
    e.preventDefault();
    if (e.submitter != run || !run.ariaDisabled) ask(e.submitter);
  });
  text.addEventListener("input", () => {
    // The block that is offered is that of the first operation, not of another account's.
    if ((sender() ?? first) != first) block.value = "latest";
    edited();
  });
  text.addEventListener("paste", (e) => {
    const pasted = e.clipboardData.getData("text"), found = operationIn(pasted);
    if (!found) {
      if (/sender/.test(pasted) && /callData/.test(pasted)) text.select(); // it takes the place of the old one
      return;
    }
    const wrong = found.wrong || (found.text.length > text.maxLength ? "More than 64 KB" : "");
    get("#problem").textContent = wrong;
    if (wrong) {
      e.preventDefault();
      return say(wrong);
    }
    text.select();
    if (document.execCommand("insertText", false, found.text)) e.preventDefault(); // unlike a new value, it can be undone
    text.setSelectionRange(0, 0);
    text.scrollTo(0, 0);
  });
  block.addEventListener("change", () => ask());
  text.addEventListener("keydown", (e) => {
    if (e.key == "Enter" && (e.ctrlKey || e.metaKey)) ask();
  });
  mark();
}
