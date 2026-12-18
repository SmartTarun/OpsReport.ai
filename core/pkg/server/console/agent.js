// Oprelease coding agent: the Agent panel of the repository editor (chat,
// edits shown as diffs, generators, signed proposals), inline completions and
// the Settings > AI provider page.
// Uses h(), api(), toast(), short(), when(), page() from app.js and langOf()
// from code.js. Model output is untrusted: it only goes through textContent
// or Monaco models, never through HTML parsing.
"use strict";

// The agent of the editor on screen. Inline completions are registered once
// for the page and follow it.
let agentNow = null;
const AGENT_DEBOUNCE = 600; // ms without typing before a completion is asked for

// agentText renders the small part of Markdown that models use: fenced code,
// `code` and **bold**.
function agentText(text) {
  const inline = (s) => {
    if (/^`[^`]+`$/.test(s)) return h("code", {}, s.slice(1, -1));
    if (/^\*\*[^*]+\*\*$/.test(s)) return h("b", {}, s.slice(2, -2));
    return s;
  };
  return text.split(/```[^\n`]*\n([\s\S]*?)(?:```|$)/).flatMap((part, i) => (i % 2 ? [h("pre", {}, part.replace(/\n$/, ""))]
    : part.replace(i ? /^\n+/ : /^/, "").split(/(`[^`\n]+`|\*\*[^*\n]+\*\*)/).map(inline)));
}

// agentReview shows changed files as diffs with the given actions.
// files: [{path, original, content}]; actions: [[label, class, fn, disabled]].
// An action closes the dialog unless it throws.
function agentReview({ title, sub, files, problems, extra, actions }) {
  const monaco = window.monaco, back = document.activeElement;
  const diffEl = h("div", { class: "diffbox" });
  let diff = null;
  const drop = () => {
    if (!diff) return;
    const m = diff.getModel();
    diff.dispose(); diff = null;
    if (m) { m.original.dispose(); m.modified.dispose(); }
  };
  const show = (f) => {
    drop();
    diff = monaco.editor.createDiffEditor(diffEl, { theme: "vs-dark", automaticLayout: true, readOnly: true,
      renderSideBySide: innerWidth > 900, renderSideBySideInlineBreakpoint: 560, fontSize: 12 });
    diff.setModel({ original: monaco.editor.createModel(f.original, langOf(f.path)), modified: monaco.editor.createModel(f.content, langOf(f.path)) });
    list.querySelectorAll(".chg").forEach((el) => el.classList.toggle("on", el.dataset.p === f.path));
  };
  const list = h("div", { class: "chglist" }, ...files.map((f) => h("div", { class: "chg", "data-p": f.path, onclick: () => show(f) },
    h("span", { class: "flag " + (f.original ? "M" : "U") }, f.original ? "M" : "U"), f.path)));
  const onKey = (e) => { if (e.key === "Escape") { e.stopPropagation(); close(); } };
  const close = () => { drop(); document.removeEventListener("keydown", onKey, true); overlay.remove(); if (back && back.focus) back.focus(); };
  const buttons = actions.map(([label, cls, fn, disabled]) => h("button", { class: cls, disabled, onclick: async () => {
    const was = buttons.map((b) => b.disabled);
    buttons.forEach((b) => { b.disabled = true; });
    try { await fn(); return close(); } catch (e) { toast(e.message); }
    buttons.forEach((b, i) => { b.disabled = was[i]; });
  } }, label));
  const overlay = h("div", { class: "overlay" }, h("div", { class: "panel agpanel", role: "dialog", "aria-modal": "true", "aria-label": title },
    h("div", { class: "row" }, h("b", { class: "grow" }, title), h("button", { onclick: () => close() }, "Close")),
    sub ? h("p", { class: "small mute", style: "margin:0" }, sub) : null,
    problems && problems.length ? h("div", {}, ...problems.map((p) => h("div", { class: "problem" }, h("span", { class: "chip failed" }, "problem"), p))) : null,
    h("div", { class: "panelgrid" }, list, diffEl), extra || null, h("div", { class: "agend" }, ...buttons)));
  document.addEventListener("keydown", onKey, true);
  document.body.append(overlay);
  show(files[0]);
  (buttons[buttons.length - 1] || overlay.querySelector("button")).focus();
}

// agentPrompt asks for one piece of text; resolves to null when cancelled.
function agentPrompt(title, sub, placeholder, optional) {
  return new Promise((resolve) => {
    const input = h("textarea", { rows: 4, placeholder, maxlength: "4000", "aria-label": title });
    const done = (v) => { overlay.remove(); resolve(v); };
    const ok = () => { const v = input.value.trim(); if (v || optional) done(v); else input.focus(); };
    const overlay = h("div", { class: "overlay", onkeydown: (e) => {
      if (e.key === "Escape") { e.stopPropagation(); done(null); } else if (e.key === "Enter" && (e.ctrlKey || e.metaKey)) ok();
    } }, h("div", { class: "panel agpanel", style: "width:min(560px,94vw)", role: "dialog", "aria-modal": "true", "aria-label": title },
      h("b", {}, title), h("p", { class: "small mute", style: "margin:0" }, sub), input,
      h("div", { class: "agend" }, h("button", { onclick: () => done(null) }, "Cancel"), h("button", { class: "primary", onclick: ok }, "Continue"))));
    document.body.append(overlay);
    input.focus();
  });
}

function agentCompletions(monaco) {
  if (agentCompletions.on) return;
  agentCompletions.on = true;
  const none = { items: [] };
  monaco.languages.registerInlineCompletionsProvider({ pattern: "**" }, {
    async provideInlineCompletions(model, pos, _ctx, token) {
      const a = agentNow;
      if (!a || !a.completes(model)) return none;
      await new Promise((r) => setTimeout(r, AGENT_DEBOUNCE));
      if (token.isCancellationRequested || model.isDisposed()) return none;
      const stop = new AbortController(), sub = token.onCancellationRequested(() => stop.abort());
      try {
        const text = model.getValue(), at = model.getOffsetAt(pos);
        const r = await api(a.url + "complete", { method: "POST", signal: stop.signal,
          body: { path: a.path(), prefix: text.slice(Math.max(0, at - 4000), at), suffix: text.slice(at, at + 1500) } });
        if (!r.text || token.isCancellationRequested) return none;
        return { items: [{ insertText: r.text, range: new monaco.Range(pos.lineNumber, pos.column, pos.lineNumber, pos.column) }] };
      } catch { return none; } finally { sub.dispose(); }
    },
    disposeInlineCompletions() {},
  });
}

// codeAgent binds the agent to one open editor. ctx comes from filesView:
// {repo, ref, w, panel, original(path), setText(path, text), show()}.
function codeAgent(ctx) {
  const { repo, ref, w, panel } = ctx, monaco = window.monaco;
  const url = `/api/repos/${repo.owner}/${repo.name}/agent/`;
  const post = (p, body) => api(url + p, { method: "POST", body });
  const st = w.agent = w.agent || { log: [], tab: "chat", status: null, busy: false };
  let log = null, statEl = null, fileEl = null, input = null, send = null;

  const model = () => (w.active ? w.models.get(w.active) : null);
  const file = () => { const m = model(); return { path: w.active, ref, content: m ? m.getValue() : "" }; };
  const selected = () => {
    const m = model(), s = w.editor.getSelection();
    if (!m || !s || s.isEmpty()) return null;
    const text = m.getValue(), a = m.getOffsetAt(s.getStartPosition()), b = m.getOffsetAt(s.getEndPosition());
    return { before: text.slice(0, a), text: text.slice(a, b), after: text.slice(b) };
  };
  const needFile = () => { if (model()) return true; toast("Open a file first"); return false; };

  async function loadStatus() {
    try { st.status = await api(url + "status"); } catch (e) { st.status = { mode: "offline", detail: e.message }; }
    drawStatus();
  }
  function drawStatus() {
    if (!statEl) return;
    const s = st.status, on = s && s.mode === "model";
    statEl.replaceChildren(h("div", {}, h("span", { class: "agdot" + (on ? " model" : "") }), h("b", {}, !s ? "Checking the model…" : on ? s.model : "Offline mode"),
      " · ", h("a", { href: "#/settings" }, "AI provider")),
      s ? h("div", {}, on ? s.detail : `Outlines and rule-based generation only. ${s.detail || ""}`) : "");
  }

  // ---------- chat ----------
  function bubble(m) {
    if (m.role === "user") return h("div", { class: "agmsg me" }, m.content);
    return h("div", { class: "agmsg" + (m.error ? " err" : "") }, m.by ? h("span", { class: "by" }, m.by) : null, ...agentText(m.content));
  }
  function add(m) {
    st.log.push(m);
    if (!log) return;
    if (log.querySelector(".hint")) log.replaceChildren();
    log.append(bubble(m)); log.scrollTop = log.scrollHeight;
  }
  function busy(on) {
    st.busy = on;
    if (send) send.disabled = on;
    panel.querySelectorAll(".agacts button").forEach((b) => { b.disabled = on; });
  }
  // run shows progress for one request and reports its error in the chat.
  async function run(label, fn) {
    if (st.busy) return toast("The agent is still working on the last request");
    busy(true);
    const wait = h("div", { class: "agmsg mute", role: "status" }, label);
    if (log) { log.append(wait); log.scrollTop = log.scrollHeight; } else toast(label);
    try { await fn(); } catch (e) { if (!log) toast(e.message); add({ role: "assistant", content: e.message, error: true }); }
    wait.remove(); busy(false);
  }
  function ask(q) {
    if (!q || !needFile()) return;
    if (st.busy) return toast("The agent is still working on the last request");
    const f = file(), s = selected();
    const history = st.log.filter((m) => m.chat).slice(-6).map(({ role, content }) => ({ role, content }));
    if (s) f.selected = s.text;
    if (input) input.value = "";
    add({ role: "user", content: q, chat: true });
    return run("Thinking…", async () => {
      const a = await post("ask", { file: f, question: q, history, files: w.files.slice(0, 200) });
      add({ role: "assistant", content: a.text, chat: true, by: `${f.path} · ${a.mode === "model" ? a.model : "outline (no model)"}` });
    });
  }

  // ---------- edits and generated files ----------
  async function edit() {
    if (!needFile()) return;
    const f = file(), s = selected();
    if (s) f.selected = s.text;
    const instruction = await agentPrompt("Edit with agent", `${f.path} · ${s ? "the selected text" : "the whole file"}. You see a diff before anything changes.`,
      "For example: add encryption with a KMS key");
    if (!instruction) return;
    await run("Writing the change…", async () => {
      const ed = await post("edit", { file: f, before: s ? s.before : "", after: s ? s.after : "", instruction });
      if (ed.content === ed.original) return add({ role: "assistant", content: "The model suggested no change." });
      review({ title: instruction, instruction, files: [{ path: ed.path, original: ed.original, content: ed.content }], problems: ed.problems, by: ed.model });
    });
  }
  async function generate(kind) {
    const active = w.active || "", here = active.endsWith(".tf") && active.includes("/") ? active.slice(0, active.lastIndexOf("/")) : "";
    const dir = kind === "pipeline" ? "" : here || (kind === "terraform" ? "infra/app" : "");
    let requirement = "";
    if (kind === "terraform-test" && !dir) return toast("Open a .tf file in the folder you want to test");
    if (kind === "terraform") requirement = await agentPrompt("Terraform from a requirement", `Files are written to ${dir}. Needs a model.`,
      "For example: a private S3 bucket for audit logs, kept for 7 years");
    if (kind === "pipeline") requirement = await agentPrompt("Generate the pipeline file",
      "Built from the Terraform folders in this repository. Add a requirement to have a model adapt it, or leave this empty.", "Optional, for example: limit the monthly cost to 500", true);
    if (requirement == null) return;
    await run("Generating…", async () => {
      // Unsaved edits count: the agent sees what the editor shows.
      const files = Object.fromEntries([...w.edits].filter(([p]) => p.endsWith(".tf")));
      const g = await post("generate", { kind, ref: w.head || ref, dir, requirement, files });
      const out = await Promise.all(Object.entries(g.files).sort().map(async ([path, content]) => ({ path, content, original: await current(path) })));
      const title = { pipeline: "Generate .oprelease.yml", "terraform-test": `Terraform test for ${dir}`, terraform: requirement }[kind];
      review({ title, instruction: requirement, files: out, problems: g.problems, by: g.generatedBy, notes: g.notes });
    });
  }
  // current is the text the editor has for path ("" for a new file).
  async function current(path) {
    if (w.edits.has(path)) return w.edits.get(path);
    return w.files.includes(path) && !w.deleted.has(path) ? (await ctx.original(path)) || "" : "";
  }
  function review({ title, instruction, files, problems, by, notes }) {
    const dirty = files.filter((f) => w.edits.has(f.path)).map((f) => f.path);
    const crlf = (f) => (f.original.includes("\r\n") ? f.content.replace(/\r?\n/g, "\r\n") : f.content);
    agentReview({ title, problems, files,
      sub: [`Suggested by ${by === "rules" ? "rules (no model)" : by}.`, notes, "Accept puts it in your working edits. Propose stores it for a signed sign-off.",
        dirty.length ? `A proposal includes your uncommitted edits in ${dirty.join(", ")}.` : ""].filter(Boolean).join(" "),
      actions: [
        ["Reject", "danger", () => add({ role: "assistant", content: `Rejected: ${title}` })],
        ["Propose for sign-off", "", async () => {
          const p = await post("proposals", { baseRef: ref, head: w.head, title, instruction: instruction || "", generatedBy: by === "rules" ? "rules" : "model",
            files: Object.fromEntries(files.map((f) => [f.path, crlf(f)])) });
          add({ role: "assistant", content: `Proposed ${p.id}: ${p.title}. It waits for a signed sign-off.` });
          st.tab = "proposals"; ctx.show();
        }],
        ["Accept", "primary", async () => {
          for (const f of files) if ((await current(f.path)) !== f.original) throw new Error(`${f.path} changed since the suggestion was made; ask again`);
          for (const f of files) await ctx.setText(f.path, f.content);
          add({ role: "assistant", content: `Accepted into your working edits: ${files.map((f) => f.path).join(", ")}` });
        }]] });
  }

  // ---------- proposals ----------
  const CHIP = { draft: "queued", "signed-off": "succeeded", applied: "succeeded", rejected: "failed" };
  async function drawProposals(body) {
    const box = h("div", { class: "aglog" }, h("div", { class: "mute" }, "Loading…"));
    body.replaceChildren(box);
    try {
      const ps = await api(url + "proposals");
      box.replaceChildren(...(ps.length ? ps.map(card) : [h("div", { class: "mute" }, "No proposals yet. Choose “Propose for sign-off” on a suggested change.")]));
    } catch (e) { box.replaceChildren(h("div", { class: "agmsg err" }, e.message)); }
  }
  const redraw = () => { if (st.tab === "proposals" && panel.dataset.panel === "agent") render(); };
  async function apply(p, btn) {
    btn.disabled = true;
    try { const r = await post(`proposals/${p.id}/apply`, {}); toast(`Committed ${short(r.appliedCommit, 8)} to ${r.appliedBranch}`); } catch (e) { toast(e.message); }
    redraw();
  }
  function card(p) {
    const so = p.signOff, n = Object.keys(p.files).length;
    return h("div", { class: "agprop" }, h("div", {}, h("b", {}, p.title), " ", h("span", { class: "chip " + (CHIP[p.status] || "") }, p.status)),
      h("div", { class: "small mute" }, `${p.id} · ${p.generatedBy === "rules" ? "rules (no model)" : p.generatedBy} · ${p.createdBy} · ${when(p.createdAt)} · ${n} file${n > 1 ? "s" : ""} on ${p.baseRef}`),
      so ? h("div", { class: "small" }, `${so.decision === "approve" ? "Signed off" : "Rejected"} by ${so.by}`, so.comment ? ` “${so.comment}”` : "", " ",
        so.decision === "approve" ? h("span", { class: "chip " + (p.verified ? "succeeded" : "failed") }, p.verified ? "signature verified" : "INVALID signature") : null) : null,
      p.appliedBranch ? h("div", { class: "small" }, "On ", h("a", { href: `#/repos/${repo.fullName}?` + new URLSearchParams({ ref: p.appliedBranch, view: "commits", commit: p.appliedCommit }) }, p.appliedBranch),
        " at ", h("code", {}, short(p.appliedCommit, 8))) : null,
      h("div", { class: "row" }, h("button", { onclick: () => view(p).catch((e) => toast(e.message)) }, p.status === "draft" ? "Review and sign off" : "View diff"),
        p.status === "signed-off" ? h("button", { class: "primary", disabled: !p.verified, onclick: (e) => apply(p, e.currentTarget) }, "Commit to review branch") : null));
  }
  async function view(p) {
    // A file missing at the base commit is new; any other failure must show,
    // or the reviewer would sign a diff against the wrong original.
    const base = await api(`/api/repos/${repo.owner}/${repo.name}/files?ref=${p.baseCommit}`);
    const files = await Promise.all(Object.entries(p.files).sort().map(async ([path, content]) => ({ path, content,
      original: base.includes(path) ? (await api(`/api/repos/${repo.owner}/${repo.name}/blob?ref=${p.baseCommit}&path=${encodeURIComponent(path)}`)).content || "" : "" })));
    const comment = h("input", { placeholder: "Comment (optional)", maxlength: "2000", "aria-label": "Comment" });
    const decide = (decision) => async () => {
      await post(`proposals/${p.id}/signoff`, { decision, comment: comment.value });
      toast(decision === "approve" ? "Signed off" : "Rejected and signed"); redraw();
    };
    const draft = p.status === "draft";
    agentReview({ title: `${p.id}: ${p.title}`, files, problems: p.problems, extra: draft ? comment : null,
      sub: `Based on ${p.baseRef} at ${short(p.baseCommit, 8)}. Content digest ${short(p.digest, 16)}.${draft ? " Your sign-off is a signature over exactly this content." : ""}`,
      actions: draft ? [["Reject", "danger", decide("reject")], ["Sign off", "primary", decide("approve"), !!(p.problems && p.problems.length)]] : [] });
  }

  // ---------- panel ----------
  const explain = () => ask("Explain this file: what it does and what to watch out for.");
  const ACTIONS = [["Explain", explain], ["Edit with agent", edit], ["Pipeline", () => generate("pipeline")],
    ["Terraform test", () => generate("terraform-test")], ["Terraform from requirement", () => generate("terraform")]];
  function render() {
    panel.dataset.panel = "agent";
    const body = h("div", { class: "agbody" });
    const tab = (k, label) => h("button", { class: st.tab === k ? "on" : "", "aria-pressed": String(st.tab === k), onclick: () => { st.tab = k; render(); } }, label);
    panel.replaceChildren(h("div", { class: "exhead" }, h("span", {}, "AGENT")), h("div", { class: "agtabs" }, tab("chat", "Chat"), tab("proposals", "Proposals")), body);
    log = statEl = fileEl = input = send = null;
    if (st.tab === "proposals") return drawProposals(body);
    statEl = h("div", { class: "agstat" });
    log = h("div", { class: "aglog", role: "log", "aria-live": "polite" }, ...(st.log.length ? st.log.map(bubble)
      : [h("div", { class: "mute hint" }, "Ask about the open file, or select code and choose Edit with agent. The agent only suggests: you accept every change.")]));
    fileEl = h("div", { class: "agstat" });
    input = h("textarea", { rows: 2, maxlength: "4000", placeholder: "Ask about this file…", "aria-label": "Question for the coding agent", onkeydown: (e) => {
      if (e.key === "Enter" && !e.shiftKey && !e.isComposing) { e.preventDefault(); ask(input.value.trim()); }
    } });
    send = h("button", { class: "primary", disabled: st.busy, onclick: () => ask(input.value.trim()) }, "Ask");
    body.append(statEl, log, h("div", { class: "agacts" }, ...ACTIONS.map(([t, fn]) => h("button", { disabled: st.busy, onclick: fn }, t))), fileEl, h("div", { class: "agask" }, input, send));
    drawStatus(); sync(); log.scrollTop = log.scrollHeight;
    loadStatus();
  }
  // sync updates the open file's name without touching the chat.
  function sync() {
    if (!fileEl) return;
    const s = selected();
    fileEl.textContent = w.active ? `${w.active}${s ? ` · ${s.text.split("\n").length} line(s) selected` : ""}` : "No file open";
  }

  w.editor.onDidChangeCursorSelection(sync);
  w.editor.addAction({ id: "oprelease.agent.edit", label: "Edit with agent", contextMenuGroupId: "1_modification", contextMenuOrder: 0,
    keybindings: [monaco.KeyMod.CtrlCmd | monaco.KeyCode.KeyI], run: () => { edit(); } });
  w.editor.updateOptions({ inlineSuggest: { enabled: true } });
  agentCompletions(monaco);
  agentNow = { url, path: () => w.active, completes: (m) => !!st.status && st.status.mode === "model" && m === model() };
  loadStatus();
  return { render, sync, commands: [["Agent: edit with agent (Ctrl+I)", edit], ["Agent: explain this file", () => { st.tab = "chat"; ctx.show(); explain(); }],
    ["Agent: generate pipeline file", () => generate("pipeline")], ["Agent: generate Terraform test for this folder", () => generate("terraform-test")],
    ["Agent: Terraform from a requirement", () => generate("terraform")], ["Agent: proposals", () => { st.tab = "proposals"; ctx.show(); }]] };
}

// ---------- Settings > AI provider ----------
async function viewSettings() {
  if (!features.aiSettings) return page("Settings", "The AI provider cannot be changed on this server.");
  const [kinds, cur] = await Promise.all([api("/api/ai/providers"), api("/api/ai/settings")]);
  const saved = cur.setting, cfg = saved ? saved.config : cur.default || { kind: kinds[0].kind };
  if (!features.admin) {
    const k = kinds.find((x) => x.kind === cfg.kind) || { label: cfg.kind };
    return page("Settings", "AI provider: the model behind the engagement assistant and the coding agent.",
      h("div", { class: "card" }, h("p", {}, "In use: ", h("b", {}, `${k.label || cfg.kind}${cfg.model ? " · " + cfg.model : ""}`), "."),
        h("p", { class: "small mute" }, "Only an administrator can change the AI provider, because it applies to everyone on this server.")), await copilotCard());
  }
  const pick = h("select", { onchange: () => draw() }, ...kinds.map((k) => h("option", { value: k.kind, selected: k.kind === cfg.kind }, k.label)));
  const note = h("div", {}), fields = h("div", { class: "aiform" }), result = h("div", { class: "airesult", role: "status" });
  let inputs = {};
  const keyKept = () => !!saved && saved.keySet && saved.config.kind === pick.value;
  function draw() {
    const k = kinds.find((x) => x.kind === pick.value), mine = cfg.kind === k.kind ? cfg : {};
    note.className = "ainote" + (k.local ? " local" : ""); note.textContent = k.dataNote;
    inputs = {}; result.textContent = "";
    fields.replaceChildren(...k.fields.map((f) => {
      const el = f.secret
        ? h("input", { type: "password", autocomplete: "new-password", spellcheck: "false", placeholder: keyKept() ? `Saved${saved.keyHint ? ", ends in " + saved.keyHint : ""}. Leave empty to keep it` : "" })
        : h("input", { placeholder: f.placeholder || "", spellcheck: "false", value: mine[f.name] || (f.name === "model" && k.defaultModel) || (f.name === "baseURL" && k.baseURL) || "" });
      inputs[f.name] = el;
      return h("label", {}, f.label + (f.required || f.label.includes("optional") ? "" : " (optional)"), el);
    }));
  }
  const form = () => {
    const config = { kind: pick.value };
    for (const [n, el] of Object.entries(inputs)) if (n !== "apiKey" && el.value.trim()) config[n] = el.value.trim();
    const apiKey = inputs.apiKey ? inputs.apiKey.value.trim() : "";
    return { config, apiKey, keepKey: !apiKey && keyKept() };
  };
  const say = (ok, text) => { result.className = "airesult " + (ok ? "ok" : "bad"); result.textContent = text; };
  const guard = (fn) => async (ev) => {
    const b = ev.currentTarget;
    b.disabled = true;
    try { await fn(); } catch (e) { say(false, e.message); }
    b.disabled = false;
  };
  const test = guard(async () => {
    result.className = "airesult"; result.textContent = "Testing…";
    const r = await api("/api/ai/settings/test", { method: "POST", body: form() });
    say(r.ok, r.ok ? `Connected to ${r.model}: ${r.detail || "ready"}` : r.error);
  });
  const save = guard(async () => { await api("/api/ai/settings", { method: "PUT", body: form() }); toast("AI provider saved"); await viewSettings(); });
  const reset = guard(async () => { await api("/api/ai/settings", { method: "DELETE" }); toast("Back to the server default"); await viewSettings(); });
  draw();
  page("Settings", "AI provider: the model behind the engagement assistant and the coding agent.",
    h("div", { class: "card" },
      h("p", { class: "small", style: "margin-top:0" }, saved ? `In use: ${(kinds.find((k) => k.kind === cfg.kind) || {}).label}, saved by ${saved.updatedBy} on ${when(saved.updatedAt)}.`
        : cur.default ? `In use: the server's default, ${cfg.model} through Ollama at ${cfg.baseURL}. Pick another provider below to change it.`
        : "No model is in use. Pick a provider below to turn on written answers and code edits."),
      h("div", { class: "aiform" }, h("label", {}, "Provider", pick), note, fields,
        h("div", { class: "row" }, h("button", { onclick: test }, "Test connection"), h("button", { class: "primary", onclick: save }, "Save"),
          saved ? h("button", { class: "danger", onclick: reset }, "Use the server default") : null), result),
      h("p", { class: "small mute", style: "margin-bottom:0" }, "Test connection only lists models, so it costs nothing. Keys are encrypted on this server and never shown again. Changing the endpoint needs the key again.")),
    await copilotCard());
}
// ---------- Settings > Your GitHub Copilot ----------
// Each person connects their own GitHub account; the token is kept encrypted
// on the server and never shown again.
async function copilotCard() {
  if (features.customer) return "";
  let st;
  try { st = await api("/api/ai/copilot"); } catch { return ""; }
  const box = h("div", { class: "aiform" }), out = h("div", { class: "airesult", role: "status" });
  const say = (ok, text) => { out.className = "airesult " + (ok ? "ok" : "bad"); out.textContent = text; };
  const again = () => viewSettings();
  const busy = (fn) => async (ev) => { const b = ev.currentTarget; b.disabled = true; try { await fn(); } catch (e) { say(false, e.message); } b.disabled = false; };
  let timer = 0;
  const poll = async (every) => {
    clearTimeout(timer);
    if (!box.isConnected) return;
    const r = await api("/api/ai/copilot/device/poll", { method: "POST", body: {} }).catch((e) => ({ status: "failed", error: e.message }));
    if (r.connection) { toast("GitHub connected as " + r.connection.githubLogin); return again(); }
    if (r.status === "pending") { timer = setTimeout(() => poll(every), every * 1000); return; }
    say(false, r.status === "expired" ? "The code expired. Start again." : r.error || "GitHub sign-in did not finish.");
  };
  const device = busy(async () => {
    const c = await api("/api/ai/copilot/device", { method: "POST", body: {} });
    box.replaceChildren(h("p", {}, "Open ", h("a", { href: c.verificationUri, target: "_blank", rel: "noopener" }, c.verificationUri), " and enter this code:"),
      h("p", {}, h("code", { class: "usercode", style: "font-size:1.4em;letter-spacing:2px" }, c.userCode)),
      h("p", { class: "small mute" }, "This page finishes by itself once you approve it on GitHub."), out);
    poll(Math.max(c.interval || 5, 2));
  });
  const tok = h("input", { type: "password", autocomplete: "off", spellcheck: "false", placeholder: "github_pat_…" });
  const paste = busy(async () => { await api("/api/ai/copilot/token", { method: "POST", body: { token: tok.value.trim() } }); toast("GitHub connected"); again(); });
  const drop = busy(async () => { await api("/api/ai/copilot", { method: "DELETE" }); toast("GitHub disconnected"); again(); });
  const c = st.connection;
  if (c) {
    box.append(h("p", {}, "Connected as ", h("b", {}, c.githubLogin), ` since ${when(c.connectedAt)}${c.tokenHint ? `, token ending ${c.tokenHint}` : ""}.`),
      h("div", { class: "row" }, h("button", { class: "danger", onclick: drop }, "Disconnect GitHub")));
  } else {
    if (st.deviceSignIn) box.append(h("div", { class: "row" }, h("button", { class: "primary", onclick: device }, "Sign in with GitHub")));
    box.append(h("label", {}, st.deviceSignIn ? "Or paste a fine-grained personal access token" : "Fine-grained personal access token", tok),
      h("div", { class: "row" }, h("button", { onclick: paste }, "Connect")), out);
  }
  return h("div", { class: "card" }, h("b", {}, "Your GitHub Copilot"),
    h("p", { class: "small", style: "margin:4px 0 8px" }, st.selected
      ? "This server uses GitHub Copilot. Connect your own GitHub account and the assistant and the coding agent answer under your Copilot licence. Until you do, the local model answers for you."
      : "An administrator has not chosen GitHub Copilot as the AI provider, so connecting your account changes nothing yet."),
    box,
    h("p", { class: "small mute", style: "margin-bottom:0" }, "A fine-grained token needs the Copilot Requests permission; classic tokens (ghp_) do not work. The token is encrypted on this server, used only for your own questions, and never shown again." +
      ((st.blockedEngagements || []).length ? ` Copilot is turned off for ${st.blockedEngagements.length} engagement(s); they use the local model.` : "")));
}

routes.push(["settings", "Settings", () => viewSettings()]);
