// The page Simulate without a new page for each answer. The form works alone:
// here its answer is taken from the page that it leads to.
"use strict";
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

  // measure counts the bytes that the bundler's limit is about.
  function measure() {
    let op;
    try {
      op = JSON.parse(text.value);
      op = op.params ?? op;
      op = op[0] ?? op;
    } catch { op = null; }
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
      say(page.querySelector("#problem")?.textContent || get("#answer .badge")?.textContent || "");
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
  text.addEventListener("input", edited);
  block.addEventListener("change", () => ask());
  text.addEventListener("keydown", (e) => {
    if (e.key == "Enter" && (e.ctrlKey || e.metaKey)) ask();
  });
  mark();
}
