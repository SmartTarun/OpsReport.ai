// Oprelease code view: a VS Code-style workspace for hosted repositories.
// Repo sidebar (Files, Commits, Pushes, Branches, Tags), explorer tree, tabs,
// Monaco editor (vendored, works offline), diff view and a commit panel.
// Uses h(), api(), toast(), short(), when(), chip() from app.js. Every value
// from the API goes through textContent or Monaco models, never innerHTML.
"use strict";

const LANG = { tf: "hcl", tfvars: "hcl", hcl: "hcl", yaml: "yaml", yml: "yaml", md: "markdown", sh: "shell", bash: "shell",
  go: "go", py: "python", ini: "ini", toml: "ini", cfg: "ini", js: "javascript", mjs: "javascript", json: "javascript",
  ts: "typescript", tsx: "typescript", sql: "sql", xml: "xml", rego: "go" };
function langOf(path) {
  const base = path.split("/").pop().toLowerCase();
  if (base === "dockerfile" || base.endsWith(".dockerfile")) return "dockerfile";
  if (base === "makefile") return "shell";
  return LANG[base.includes(".") ? base.split(".").pop() : ""] || "plaintext";
}

let monacoReady;
function loadMonaco() {
  if (window.monaco) return Promise.resolve(window.monaco);
  if (!monacoReady) monacoReady = new Promise((resolve, reject) => {
    document.head.append(h("link", { rel: "stylesheet", href: "/console/vendor/monaco/monaco.css" }));
    const s = h("script", { src: "/console/vendor/monaco/monaco.js" });
    s.onload = () => resolve(window.monaco); s.onerror = () => reject(new Error("could not load the editor"));
    document.head.append(s);
  });
  return monacoReady;
}

// Workspace state survives navigation between views of the same repo.
let ws = null;
function workspace(full, ref) {
  if (!ws || ws.full !== full || ws.ref !== ref) {
    if (ws) ws.dispose();
    ws = { full, ref, head: "", files: [], open: [], active: "", edits: new Map(), deleted: new Set(), originals: new Map(), models: new Map(),
      expanded: new Set([""]), editor: null, diff: null,
      dirtyCount() { return this.edits.size + this.deleted.size; },
      dispose() { for (const m of this.models.values()) m.dispose(); this.editor && this.editor.dispose(); this.diff && this.diff.dispose(); } };
  }
  return ws;
}

const NAV = [["files", "Files", "▤"], ["commits", "Commits", "◷"], ["pushes", "Pushes", "⇪"], ["branches", "Branches", "⑂"], ["tags", "Tags", "⌂"], ["pipelines", "Pipelines", "▶"]];

// cleanWrites: what is committed. Files that did not use Windows line
// endings keep Unix ones, and a new file does not start with a blank line.
function cleanWrites(w) {
  const out = {};
  for (const [p, v] of w.edits) {
    const orig = w.originals.get(p) || "";
    let t = orig.includes("\r\n") ? v : v.replace(/\r\n/g, "\n");
    if (!orig) t = t.replace(/^(\r?\n)+/, "");
    out[p] = t;
  }
  return out;
}
async function viewCode(owner, name, query) {
  const q = new URLSearchParams(query || "");
  const view = q.get("view") || (q.get("commit") ? "commits" : "files");
  const info = await api(`/api/repos/${owner}/${name}${q.get("ref") ? "?ref=" + encodeURIComponent(q.get("ref")) : ""}`);
  const repo = info.repo, ref = info.ref;
  const base = `#/repos/${repo.fullName}`;
  const link = (params) => base + "?" + new URLSearchParams({ ref, ...params }).toString();

  const side = h("aside", { class: "rnav" },
    h("div", { class: "rnav-title" }, h("span", { class: "mute small" }, repo.owner + " /"), h("b", {}, repo.name)),
    ...NAV.map(([k, label, icon]) => h("a", { href: link({ view: k }), class: view === k ? "on" : "" }, h("span", { class: "ico" }, icon), label)),
  );
  const body = h("section", { class: "rbody" });
  document.getElementById("main").className = "wide";
  document.getElementById("main").replaceChildren(h("div", { class: "rlayout" }, side, body));
  if (!canCode(repo.fullName)) readOnly("codero", "Your role does not allow changes to this repository.");

  if (view === "files") return filesView(body, repo, ref, info, q, link);
  if (view === "commits") return q.get("commit") ? commitView(body, repo, ref, q.get("commit"), q.get("file"), link) : commitsView(body, repo, ref, info, link);
  if (view === "pushes") return pushesView(body, repo, link);
  if (view === "branches") return branchesView(body, repo, info, link);
  if (view === "tags") return tagsView(body, repo, link);
  if (view === "pipelines") return pipelinesView(body, repo, ref, link);
}

// ---------- Files: explorer + editor ----------
async function filesView(body, repo, ref, info, q, link) {
  const w = workspace(repo.fullName, ref);
  w.head = (info.branches.find((b) => b.name === ref) || {}).commit || "";
  [w.files] = await Promise.all([repo.empty ? [] : api(`/api/repos/${repo.owner}/${repo.name}/files?ref=${encodeURIComponent(ref)}`), loadMonaco()]);
  const monaco = window.monaco;
  monaco.editor.setTheme("vs-dark");

  const toolbar = h("div", { class: "ctool" });
  const activity = h("div", { class: "activity" });
  const explorer = h("div", { class: "explorer" });
  const tabs = h("div", { class: "tabs" });
  const crumbs = h("div", { class: "crumbs" });
  const editorEl = h("div", { class: "editor" });
  const problemsEl = h("div", { class: "problems", style: "display:none" });
  const status = h("div", { class: "statusbar" });
  body.append(h("div", { class: "codewrap" }, toolbar, h("div", { class: "codemain" }, activity, explorer,
    h("div", { class: "edcol" }, tabs, crumbs, editorEl, problemsEl)), status));
  w.side = w.side || "explorer";
  w.problems = w.problems || new Map(); // path -> [{line, message}]

  w.editor && w.editor.dispose(); w.diff && w.diff.dispose(); w.diff = null;
  w.editor = monaco.editor.create(editorEl, { theme: "vs-dark", automaticLayout: true, fontSize: 13, minimap: { enabled: innerWidth > 800 }, lineNumbersMinChars: innerWidth > 800 ? 5 : 3,
    scrollBeyondLastLine: false, renderWhitespace: "selection", tabSize: 2 });
  w.editor.onDidChangeCursorPosition(() => renderStatus());
  w.editor.addCommand(monaco.KeyMod.CtrlCmd | monaco.KeyMod.Shift | monaco.KeyCode.KeyP, () => palette(">"));
  w.editor.addCommand(monaco.KeyMod.CtrlCmd | monaco.KeyCode.KeyP, () => palette(""));
  w.editor.addCommand(monaco.KeyMod.CtrlCmd | monaco.KeyMod.Shift | monaco.KeyCode.KeyF, () => showSide("search"));
  w.editor.addCommand(monaco.KeyMod.CtrlCmd | monaco.KeyCode.KeyS, () => { if (w.dirtyCount()) showSide("scm"); });
  const onKey = (e) => {
    if (!document.body.contains(body)) return document.removeEventListener("keydown", onKey);
    if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "p") { e.preventDefault(); palette(e.shiftKey ? ">" : ""); }
  };
  document.addEventListener("keydown", onKey);

  async function original(path) {
    if (!w.originals.has(path)) {
      const b = await api(`/api/repos/${repo.owner}/${repo.name}/blob?ref=${encodeURIComponent(w.head || ref)}&path=${encodeURIComponent(path)}`);
      w.originals.set(path, b.binary ? null : b.content);
    }
    return w.originals.get(path);
  }
  async function open(path, line) {
    let model = w.models.get(path);
    if (!model) {
      const text = w.edits.has(path) ? w.edits.get(path) : (await original(path));
      if (text == null) { toast("Binary file: not shown"); return; }
      model = monaco.editor.createModel(text, langOf(path), monaco.Uri.parse("repo:///" + path));
      // Unix line endings unless the file already uses Windows ones (the
      // editor would otherwise follow this PC's default).
      if (!text.includes("\r\n")) model.setEOL(monaco.editor.EndOfLineSequence.LF);
      model.onDidChangeContent(() => {
        const v = model.getValue();
        if (v === w.originals.get(path) && w.files.includes(path)) w.edits.delete(path); else w.edits.set(path, v);
        renderTabs(); renderSide(); renderToolbar(); renderStatus();
        if (isPipeline(path)) { clearTimeout(model.vt); model.vt = setTimeout(() => validate(path, model), 400); }
      });
      w.models.set(path, model);
      if (isPipeline(path)) validate(path, model);
    }
    if (!w.open.includes(path)) w.open.push(path);
    w.active = path;
    w.editor.setModel(model);
    w.editor.focus();
    history.replaceState(null, "", link({ view: "files", file: path }));
    renderTabs(); renderSide(); renderStatus();
    if (line) { w.editor.revealLineInCenter(line); w.editor.setPosition({ lineNumber: line, column: 1 }); }
  }
  // setText puts text into the working edits of path (creating the file if
  // needed) as one undoable step.
  async function setText(path, text) {
    if (!w.files.includes(path) && !w.originals.has(path)) { w.originals.set(path, ""); w.edits.set(path, ""); }
    w.deleted.delete(path);
    await open(path);
    const m = w.models.get(path);
    m.pushStackElement(); m.pushEditOperations([], [{ range: m.getFullModelRange(), text }], () => null); m.pushStackElement();
  }
  const isPipeline = (p) => p === ".oprelease.yml" || p.endsWith("/.oprelease.yml") || p === ".oprelease.yaml";
  // Inline validation of the pipeline file against the server's schema and
  // rules (the same checks a push runs), shown as editor markers.
  async function validate(path, model) {
    try {
      const v = await api("/api/pipeline/validate", { method: "POST", body: { content: model.getValue() } });
      const ps = (v.problems || []).map((p) => ({ line: p.line || 1, message: (p.path && p.path !== "$" ? p.path + ": " : "") + p.message }));
      w.problems.set(path, ps);
      if (!model.isDisposed()) monaco.editor.setModelMarkers(model, "oprelease", ps.map((p) => ({ severity: monaco.MarkerSeverity.Error, message: p.message,
        startLineNumber: p.line, endLineNumber: p.line, startColumn: 1, endColumn: model.getLineMaxColumn(Math.min(p.line, model.getLineCount())) })));
      renderStatus(); renderProblems();
    } catch { /* validation is advisory in the editor */ }
  }
  function close(path) {
    w.open = w.open.filter((p) => p !== path);
    if (w.active === path) { w.active = w.open[w.open.length - 1] || ""; w.editor.setModel(w.active ? w.models.get(w.active) : null); }
    renderTabs(); renderStatus();
  }

  function tree() {
    const root = { dirs: new Map(), files: [] };
    const all = new Set(w.files.filter((f) => !w.deleted.has(f)));
    for (const p of w.edits.keys()) all.add(p);
    for (const p of [...all].sort()) {
      const parts = p.split("/"); let node = root;
      for (const d of parts.slice(0, -1)) { if (!node.dirs.has(d)) node.dirs.set(d, { dirs: new Map(), files: [] }); node = node.dirs.get(d); }
      node.files.push(p);
    }
    return root;
  }
  function renderExplorer() {
    explorer.dataset.panel = "";
    const rows = [];
    const walk = (node, prefix, depth) => {
      for (const [d, child] of [...node.dirs.entries()].sort()) {
        const p = prefix ? prefix + "/" + d : d, isOpen = w.expanded.has(p);
        rows.push(h("div", { class: "trow dir", style: `padding-left:${8 + depth * 12}px`, onclick: () => { isOpen ? w.expanded.delete(p) : w.expanded.add(p); renderExplorer(); } },
          h("span", { class: "caret" }, isOpen ? "▾" : "▸"), d));
        if (isOpen) walk(child, p, depth + 1);
      }
      for (const f of node.files) {
        const name = f.split("/").pop(), isNew = !w.files.includes(f);
        rows.push(h("div", { class: "trow file" + (w.active === f ? " on" : "") + (w.edits.has(f) ? " mod" : ""), style: `padding-left:${20 + depth * 12}px`, onclick: () => open(f), title: f },
          h("span", { class: "fico " + langOf(f) }, "●"), name, w.edits.has(f) ? h("span", { class: "flag" }, isNew ? "U" : "M") : null));
      }
    };
    walk(tree(), "", 0);
    if (!rows.length && !w.deleted.size) rows.push(h("div", { class: "trow mute", style: "white-space:normal" }, `Empty repository. Click + to add the first file, then commit it to ${ref}.`),
      h("button", { class: "newfile", onclick: newFile }, "+ New file"),
      h("div", { class: "trow mute small", style: "white-space:normal" }, "Or push with git:"),
      h("div", { class: "trow small", style: "white-space:normal;word-break:break-all" }, h("code", {}, `git push ${repo.cloneUrl} ${ref}`)));
    const del = [...w.deleted].map((f) => h("div", { class: "trow file del", style: "padding-left:20px", title: f }, h("span", { class: "fico" }, "●"), f, h("span", { class: "flag" }, "D")));
    explorer.replaceChildren(
      h("div", { class: "exhead" }, h("span", {}, "EXPLORER · " + repo.name.toUpperCase()),
        h("span", {}, h("button", { class: "icon", title: "New file", onclick: newFile }, "+"),
          h("button", { class: "icon", title: "Delete open file", disabled: !w.active, onclick: delFile }, "🗑"))),
      ...rows, ...del);
  }
  function newFile() {
    const input = h("input", { class: "newfile", placeholder: "path/to/file.tf", onkeydown: (e) => {
      if (e.key === "Escape") renderExplorer();
      if (e.key !== "Enter") return;
      const p = input.value.trim().replace(/^\/+/, "");
      if (!p || p.split("/").some((s) => !s || s === "." || s === ".." || s.toLowerCase() === ".git")) return toast("Invalid path");
      if (w.files.includes(p) && !w.deleted.has(p)) return open(p);
      w.originals.set(p, ""); w.edits.set(p, ""); w.deleted.delete(p);
      p.split("/").slice(0, -1).reduce((acc, d) => { const x = acc ? acc + "/" + d : d; w.expanded.add(x); return x; }, "");
      open(p).then(renderToolbar);
    } });
    explorer.insertBefore(input, explorer.children[1]); input.focus();
  }
  function delFile() {
    const p = w.active; if (!p) return;
    close(p); const m = w.models.get(p); if (m) { m.dispose(); w.models.delete(p); }
    w.edits.delete(p);
    if (w.files.includes(p)) w.deleted.add(p);
    renderSide(); renderToolbar(); renderStatus();
  }
  function renderTabs() {
    tabs.replaceChildren(...w.open.map((p) => h("div", { class: "tab" + (p === w.active ? " on" : ""), onclick: () => open(p), title: p },
      h("span", { class: "fico " + langOf(p) }, "●"), p.split("/").pop(), w.edits.has(p) ? h("span", { class: "dot" }, "●") : null,
      h("span", { class: "x", onclick: (e) => { e.stopPropagation(); close(p); } }, "×"))));
    if (!w.open.length) tabs.append(h("div", { class: "tab hint" }, "Open a file from the explorer, or press Ctrl+P"));
    crumbs.replaceChildren(...(w.active ? [repo.name, ...w.active.split("/")] : [repo.name]).flatMap((c, i, a) => [h("span", { class: i === a.length - 1 ? "on" : "" }, c), i < a.length - 1 ? h("span", { class: "sep" }, "›") : null]).filter(Boolean));
  }
  // ---------- activity bar and side panels ----------
  const ACT = [["explorer", "⧉", "Explorer (files)"], ["search", "⌕", "Search in files (Ctrl+Shift+F)"], ["scm", "⑂", "Source control: review and commit"], ["pipeline", "▶", "Pipeline file checks"],
    ...(features.agent ? [["agent", "✦", "Coding agent"]] : [])];
  function showSide(k) { w.side = k; renderSide(true); if (k === "search") explorer.querySelector("input")?.focus(); }
  function renderActivity() {
    const n = w.dirtyCount();
    activity.replaceChildren(...ACT.map(([k, ico, t]) => h("button", { class: "act" + (w.side === k ? " on" : ""), title: t, onclick: () => showSide(k) }, ico,
      k === "scm" && n ? h("span", { class: "actbadge" }, n) : null)), h("div", { class: "grow" }),
      h("button", { class: "act", title: "Command palette (Ctrl+Shift+P)", onclick: () => palette(">") }, "⌘"));
  }
  // Edits re-render the side panel (change badges, SCM list). The search
  // panel keeps its input and results, and never takes focus from the editor.
  function renderSide(opening) {
    renderActivity();
    explorer.classList.toggle("agentside", w.side === "agent" && !!agent);
    if (w.side === "agent" && agent) return opening || explorer.dataset.panel !== "agent" ? agent.render() : agent.sync();
    if (w.side === "search") return opening || explorer.dataset.panel !== "search" ? renderSearch() : undefined;
    if (w.side === "scm") return renderSCM();
    if (w.side === "pipeline") return renderPipelinePanel();
    renderExplorer();
  }
  async function textOf(p) { return w.edits.has(p) ? w.edits.get(p) : original(p).catch(() => null); }
  function renderSearch() {
    const input = h("input", { class: "newfile", placeholder: "Search", value: w.query || "" });
    const res = h("div", {});
    const run = async () => {
      w.query = input.value;
      const q = input.value.toLowerCase();
      if (q.length < 2) return res.replaceChildren();
      res.replaceChildren(h("div", { class: "trow mute" }, "Searching…"));
      const files = [...new Set([...w.files.filter((f) => !w.deleted.has(f)), ...w.edits.keys()])].slice(0, 400);
      const out = []; let hits = 0;
      for (const f of files) {
        const t = await textOf(f);
        if (t == null || t.length > 1 << 20) continue;
        const lines = t.split("\n"), found = [];
        lines.forEach((l, i) => { if (l.toLowerCase().includes(q) && found.length < 20) found.push([i + 1, l.trim()]); });
        if (!found.length) continue;
        hits += found.length;
        out.push(h("div", { class: "trow file", onclick: () => open(f, found[0][0]), title: f }, h("span", { class: "fico " + langOf(f) }, "●"), f, h("span", { class: "flag" }, found.length)),
          ...found.map(([n, l]) => h("div", { class: "trow hitline", onclick: () => open(f, n) }, h("span", { class: "mute" }, n), l.slice(0, 80))));
      }
      res.replaceChildren(h("div", { class: "exhead" }, h("span", {}, `${hits} results in ${out.filter((x) => x.classList.contains("file")).length} files`)), ...out);
    };
    input.addEventListener("keydown", (e) => { if (e.key === "Enter") run(); });
    explorer.replaceChildren(h("div", { class: "exhead" }, h("span", {}, "SEARCH")), input, res);
    explorer.dataset.panel = "search";
    if (w.query) run();
  }
  const fill = (el, ...kids) => el.replaceChildren(...kids.flat().filter((k) => k != null && k !== false));
  function renderSCM() {
    explorer.dataset.panel = "";
    const changes = [...[...w.edits.keys()].map((p) => [p, w.files.includes(p) ? "M" : "U"]), ...[...w.deleted].map((p) => [p, "D"])].sort();
    const msg = h("textarea", { class: "newfile scmmsg", rows: 3, placeholder: `Message (commit to ${ref})` });
    const commit = async () => {
      if (!msg.value.trim()) return toast("Write a commit message");
      try {
        const r = await api(`/api/repos/${repo.owner}/${repo.name}/commits`, { method: "POST", body: { branch: ref, parent: w.head, message: msg.value, writes: cleanWrites(w), deletes: [...w.deleted] } });
        toast(`Committed ${short(r.sha, 8)}. A release starts if the repo has a pipeline file (.oprelease.yml).`); w.dispose(); ws = null; route();
      } catch (e) { toast(e.message); }
    };
    fill(explorer, h("div", { class: "exhead" }, h("span", {}, "SOURCE CONTROL")),
      h("div", { class: "trow mute" }, "⑂ " + ref + " · " + short(w.head, 8)), msg,
      h("div", { class: "scmbtns" }, h("button", { class: "primary", disabled: !changes.length, onclick: commit }, "✓ Commit"),
        h("button", { disabled: !changes.length, onclick: () => commitPanel(body, repo, ref, w, () => route()) }, "Review diff")),
      h("div", { class: "exhead" }, h("span", {}, `CHANGES (${changes.length})`), changes.length ? h("button", { class: "icon", title: "Discard all", onclick: discard }, "↺") : null),
      ...changes.map(([p, k]) => h("div", { class: "trow file", title: p, onclick: () => k !== "D" && open(p) }, h("span", { class: "fico " + langOf(p) }, "●"), p.split("/").pop(),
        h("span", { class: "mute small" }, p.includes("/") ? p.slice(0, p.lastIndexOf("/")) : ""), h("span", { class: "flag " + k }, k))),
      changes.length ? null : h("div", { class: "trow mute" }, "No changes. Edit a file to start."),
      h("div", { class: "trow mute small", style: "white-space:normal" }, "A commit to a release branch starts a release: checks, plan, signed bundle, approvals, apply."));
  }
  function renderPipelinePanel() {
    explorer.dataset.panel = "";
    const files = [...new Set([...w.files, ...w.edits.keys()])].filter(isPipeline);
    fill(explorer, h("div", { class: "exhead" }, h("span", {}, "PIPELINE")),
      ...(files.length ? files.map((f) => { const ps = w.problems.get(f); return h("div", {}, h("div", { class: "trow file", onclick: () => open(f) }, h("span", { class: "fico yaml" }, "●"), f,
        h("span", { class: "flag " + (ps && ps.length ? "D" : "A") }, ps ? (ps.length ? ps.length + " ✕" : "✓") : "…")),
        ...(ps || []).map((p) => h("div", { class: "trow hitline", onclick: () => open(f, p.line) }, h("span", { class: "mute" }, p.line), p.message.slice(0, 90)))); })
        : [h("div", { class: "trow mute", style: "white-space:normal" }, "No .oprelease.yml yet."), h("button", { class: "newfile", onclick: () => palette(">", "Create .oprelease.yml") }, "Create .oprelease.yml from the template")]),
      h("div", { class: "trow mute small", style: "white-space:normal" }, "Checked live against the same schema and rules a push uses."),
      h("a", { class: "trow", href: link({ view: "pipelines" }) }, "Open the pipeline view →"));
    for (const f of files) if (!w.problems.has(f)) textOf(f).then((t) => { if (t != null) api("/api/pipeline/validate", { method: "POST", body: { content: t } }).then((v) => {
      w.problems.set(f, (v.problems || []).map((p) => ({ line: p.line || 1, message: (p.path && p.path !== "$" ? p.path + ": " : "") + p.message }))); if (w.side === "pipeline") renderPipelinePanel(); renderStatus();
    }).catch(() => {}); });
  }
  function renderProblems() {
    const all = [...w.problems.entries()].flatMap(([f, ps]) => ps.map((p) => [f, p]));
    problemsEl.replaceChildren(h("div", { class: "exhead" }, h("span", {}, `PROBLEMS (${all.length})`), h("button", { class: "icon", onclick: () => { problemsEl.style.display = "none"; } }, "×")),
      ...all.map(([f, p]) => h("div", { class: "trow", onclick: () => open(f, p.line) }, h("span", { style: "color:#f48771" }, "✕"), p.message, h("span", { class: "mute" }, `${f}:${p.line}`))));
  }
  // ---------- command palette ----------
  function palette(prefix, preset) {
    const input = h("input", { class: "palin", value: preset ? "" : prefix, placeholder: "Type a file name, or > for commands" });
    const list = h("div", { class: "pallist" });
    const tmpl = async () => {
      const v = await api(`/api/repos/${repo.owner}/${repo.name}/pipeline?ref=${encodeURIComponent(ref)}`).catch(() => ({}));
      const p = ".oprelease.yml";
      if (w.files.includes(p) || w.edits.has(p)) return open(p);
      w.originals.set(p, ""); w.edits.set(p, v.template || "version: 1\n"); open(p);
    };
    const cmds = [
      ["Go to file…", () => palette("")], ["Search in files", () => showSide("search")], ["Source control: commit changes", () => showSide("scm")],
      ["Review changes (diff)", () => w.dirtyCount() && commitPanel(body, repo, ref, w, () => route())], ["Discard all changes", discard],
      ["New file", () => { showSide("explorer"); newFile(); }], ["Create .oprelease.yml", tmpl], ["Pipeline: check .oprelease.yml", () => showSide("pipeline")],
      ["Show problems", () => { renderProblems(); problemsEl.style.display = ""; }], ["Toggle minimap", () => w.editor.updateOptions({ minimap: { enabled: !w.editor.getOption(monaco.editor.EditorOption.minimap).enabled } })],
      ["Format document", () => w.editor.getAction("editor.action.formatDocument")?.run()], ["Find and replace", () => w.editor.getAction("editor.action.startFindReplaceAction")?.run()],
      ...(agent ? agent.commands : []),
      ...info.branches.filter((b) => b.name !== ref).map((b) => [`Switch branch: ${b.name}`, () => { if (w.dirtyCount()) return toast("Commit or discard first"); location.hash = `#/repos/${repo.fullName}?` + new URLSearchParams({ ref: b.name, view: "files" }); }]),
      ["Open pipeline view", () => (location.hash = link({ view: "pipelines" }))], ["Open commits", () => (location.hash = link({ view: "commits" }))],
    ];
    let sel = 0, items = [];
    const draw = () => {
      const v = input.value;
      if (v.startsWith(">")) { const q = v.slice(1).trim().toLowerCase(); items = cmds.filter(([t]) => t.toLowerCase().includes(q)).map(([t, fn]) => [t, "", fn]); }
      else { const q = v.toLowerCase(); items = [...new Set([...w.files, ...w.edits.keys()])].filter((f) => !w.deleted.has(f) && f.toLowerCase().includes(q)).slice(0, 50)
        .map((f) => [f.split("/").pop(), f, () => open(f)]); }
      sel = Math.min(sel, Math.max(0, items.length - 1));
      fill(list, ...items.map(([t, d], i) => h("div", { class: "palitem" + (i === sel ? " on" : ""), onmousedown: (e) => { e.preventDefault(); pick(i); } }, t, d ? h("span", { class: "mute" }, d) : null)),
        items.length ? null : h("div", { class: "palitem mute" }, "No match"));
    };
    const close_ = () => { ov.remove(); w.editor.focus(); };
    const pick = (i) => { const it = items[i]; close_(); if (it) it[2](); };
    input.addEventListener("input", () => { sel = 0; draw(); });
    input.addEventListener("keydown", (e) => {
      if (e.key === "Escape") close_();
      else if (e.key === "ArrowDown") { sel = Math.min(sel + 1, items.length - 1); draw(); e.preventDefault(); }
      else if (e.key === "ArrowUp") { sel = Math.max(sel - 1, 0); draw(); e.preventDefault(); }
      else if (e.key === "Enter") pick(sel);
    });
    const ov = h("div", { class: "palov", onmousedown: (e) => { if (e.target === ov) close_(); } }, h("div", { class: "pal" }, input, list));
    document.body.append(ov); draw(); input.focus();
    if (preset) { input.value = ">" + preset; draw(); }
  }
  function renderToolbar() {
    const n = w.dirtyCount();
    const sel = h("select", { disabled: n > 0, title: n ? "Commit or discard your changes before switching branch" : "Switch branch",
      onchange: (e) => (location.hash = `#/repos/${repo.fullName}?` + new URLSearchParams({ ref: e.target.value, view: "files" })) },
      ...branchList(info, ref).map((b) => h("option", { value: b.name, selected: b.name === ref }, "⑂ " + b.name)));
    toolbar.replaceChildren(...[sel, h("span", { class: "mute small grow" }, "Clone ", h("code", {}, repo.cloneUrl)),
      n ? h("button", { onclick: discard }, "Discard") : null,
      h("button", { class: "primary", disabled: !n, onclick: () => commitPanel(body, repo, ref, w, () => route()) }, n ? `Commit ${n} change${n > 1 ? "s" : ""}` : "No changes")].filter(Boolean));
  }
  function discard() {
    for (const p of w.edits.keys()) { const m = w.models.get(p); if (m && w.originals.get(p) != null) m.setValue(w.originals.get(p)); }
    for (const p of [...w.edits.keys()]) if (!w.files.includes(p)) { close(p); w.models.get(p)?.dispose(); w.models.delete(p); }
    w.edits.clear(); w.deleted.clear(); renderSide(); renderTabs(); renderToolbar(); renderStatus();
  }
  function renderStatus() {
    const pos = w.editor.getPosition(), m = w.active ? w.models.get(w.active) : null;
    const np = [...w.problems.values()].reduce((a, ps) => a + ps.length, 0);
    status.replaceChildren(...[h("span", { class: "sbtn", onclick: () => palette(">", "Switch branch") }, "⑂ " + ref + (w.dirtyCount() ? "*" : "")), h("span", {}, short(w.head, 8)),
      h("span", { class: "sbtn", title: "Problems", onclick: () => { renderProblems(); problemsEl.style.display = problemsEl.style.display ? "" : "none"; } }, `✕ ${np}`),
      h("span", { class: "grow" }, w.dirtyCount() ? `${w.dirtyCount()} pending change(s)` : ""),
      m ? h("span", {}, `Ln ${pos ? pos.lineNumber : 1}, Col ${pos ? pos.column : 1}`) : null, m ? h("span", {}, "Spaces: 2") : null, m ? h("span", {}, m.getLanguageId() === "yaml" && isPipeline(w.active) ? "Ops-release.ai pipeline" : m.getLanguageId()) : null,
      h("span", { class: "sbrand" }, "◆ Ops-release.ai")].filter(Boolean));
  }
  const agent = features.agent ? codeAgent({ repo, ref, w, panel: explorer, original, setText, show: () => showSide("agent") }) : null;
  renderToolbar(); renderSide(); renderTabs(); renderStatus();
  const want = q.get("file") || (w.active && (w.files.includes(w.active) || w.edits.has(w.active)) ? w.active : w.files.find((f) => /readme/i.test(f)) || w.files[0]);
  if (want) { want.split("/").slice(0, -1).reduce((acc, d) => { const x = acc ? acc + "/" + d : d; w.expanded.add(x); return x; }, ""); await open(want); }
}

function commitPanel(body, repo, ref, w, done) {
  const monaco = window.monaco;
  const changes = [...[...w.edits.keys()].map((p) => [p, w.files.includes(p) ? "M" : "U"]), ...[...w.deleted].map((p) => [p, "D"])].sort();
  const msg = h("textarea", { rows: 3, placeholder: "Commit message (required)", class: "cmsg" });
  const diffEl = h("div", { class: "diffbox" });
  let diff;
  const show = (p, kind) => {
    diff && diff.dispose();
    diff = monaco.editor.createDiffEditor(diffEl, { theme: "vs-dark", automaticLayout: true, readOnly: true, renderSideBySide: innerWidth > 900, renderSideBySideInlineBreakpoint: 560, fontSize: 12 });
    diff.setModel({ original: monaco.editor.createModel(kind === "U" ? "" : w.originals.get(p) || "", langOf(p)),
      modified: monaco.editor.createModel(kind === "D" ? "" : w.edits.get(p) ?? "", langOf(p)) });
    list.querySelectorAll(".chg").forEach((el) => el.classList.toggle("on", el.dataset.p === p));
  };
  const list = h("div", { class: "chglist" }, ...changes.map(([p, k]) => h("div", { class: "chg", "data-p": p, onclick: () => show(p, k) }, h("span", { class: "flag " + k }, k), p)));
  const submit = async () => {
    if (!msg.value.trim()) return toast("Write a commit message");
    const writes = cleanWrites(w);
    try {
      const r = await api(`/api/repos/${repo.owner}/${repo.name}/commits`, { method: "POST", body: { branch: ref, parent: w.head, message: msg.value, writes, deletes: [...w.deleted] } });
      toast(`Committed ${short(r.sha, 8)}. A release starts if the repo has a pipeline file (.oprelease.yml).`);
      overlay.remove(); diff && diff.dispose(); w.dispose(); ws = null; done();
    } catch (e) { toast(e.message); }
  };
  const overlay = h("div", { class: "overlay" }, h("div", { class: "panel" },
    h("div", { class: "row" }, h("b", { class: "grow" }, `Commit to ${ref}`), h("button", { onclick: () => { diff && diff.dispose(); overlay.remove(); } }, "Close")),
    h("p", { class: "small mute" }, `Signed in as ${me}. The commit moves ${ref} only if nobody pushed since you opened it, and it starts a release like a push.`),
    h("div", { class: "panelgrid" }, list, diffEl), msg,
    h("div", { class: "row", style: "justify-content:flex-end" }, h("button", { class: "primary", onclick: submit }, "Commit and start release"))));
  document.body.append(overlay);
  if (changes.length) show(changes[0][0], changes[0][1]);
  msg.focus();
}

// ---------- Commits ----------
async function commitsView(body, repo, ref, info, link) {
  const cs = await api(`/api/repos/${repo.owner}/${repo.name}/commits?ref=${encodeURIComponent(ref)}&n=100`);
  const rels = await releasesFor(repo);
  body.append(h("div", { class: "card" }, h("div", { class: "row" }, h("h1", { class: "grow" }, "Commits"), branchSelect(repo, ref, info, "commits")),
    h("table", {}, h("tr", {}, ...["Commit", "Message", "Author", "Date", "Release"].map((t) => h("th", {}, t))),
      ...cs.map((c) => h("tr", {}, h("td", {}, h("a", { href: link({ view: "commits", commit: c.sha }), class: "mono" }, short(c.sha, 8))),
        h("td", {}, c.subject), h("td", { class: "small" }, c.author), h("td", { class: "small mute" }, when(c.date)),
        h("td", {}, rels[c.sha] ? h("a", { href: "#/releases/" + rels[c.sha].id }, rels[c.sha].id) : h("span", { class: "mute small" }, "–")))))));
}

async function commitView(body, repo, ref, sha, file, link) {
  const [d] = await Promise.all([api(`/api/repos/${repo.owner}/${repo.name}/commits/${sha}`), loadMonaco()]);
  const monaco = window.monaco;
  const diffEl = h("div", { class: "diffbox tall" });
  let diff;
  const blob = async (r, p) => { try { const b = await api(`/api/repos/${repo.owner}/${repo.name}/blob?ref=${r}&path=${encodeURIComponent(p)}`); return b.binary ? "(binary)" : b.content; } catch { return ""; } };
  const show = async (f) => {
    const [a, b] = await Promise.all([f.status === "added" || !d.parent ? "" : blob(d.parent, f.oldPath || f.path), f.status === "deleted" ? "" : blob(d.sha, f.path)]);
    diff && diff.dispose();
    diff = monaco.editor.createDiffEditor(diffEl, { theme: "vs-dark", automaticLayout: true, readOnly: true, renderSideBySide: innerWidth > 900, renderSideBySideInlineBreakpoint: 560, fontSize: 12 });
    diff.setModel({ original: monaco.editor.createModel(a, langOf(f.path)), modified: monaco.editor.createModel(b, langOf(f.path)) });
    files.querySelectorAll(".chg").forEach((el) => el.classList.toggle("on", el.dataset.p === f.path));
  };
  const letter = { added: "A", modified: "M", deleted: "D", renamed: "R" };
  const files = h("div", { class: "chglist" }, ...d.files.map((f) => h("div", { class: "chg", "data-p": f.path, onclick: () => show(f) },
    h("span", { class: "flag " + letter[f.status] }, letter[f.status]), f.oldPath ? `${f.oldPath} → ${f.path}` : f.path)));
  body.append(h("div", { class: "card" }, h("div", { class: "row" }, h("h1", { class: "grow" }, d.subject), h("a", { href: link({ view: "commits" }) }, "All commits")),
    h("div", { class: "small", style: "margin:6px 0 10px" }, h("code", {}, d.sha), " · ", h("b", {}, d.author), " · ", when(d.date),
      d.parent ? [" · parent ", h("a", { href: link({ view: "commits", commit: d.parent }), class: "mono" }, short(d.parent, 8))] : " · root commit"),
    d.message !== d.subject ? h("pre", {}, d.message) : null,
    h("div", { class: "panelgrid" }, files, diffEl)));
  const first = d.files.find((f) => f.path === file) || d.files[0];
  if (first) show(first);
}

// ---------- Pushes, branches, tags ----------
async function releasesFor(repo) {
  if (!features.lifecycles) return {};
  const rels = await api("/api/releases");
  return Object.fromEntries(rels.filter((r) => r.repo === "hosted:" + repo.fullName).map((r) => [r.commit, r]));
}

async function pushesView(body, repo, link) {
  const [ps, rels] = await Promise.all([api(`/api/repos/${repo.owner}/${repo.name}/pushes`), releasesFor(repo)]);
  body.append(h("div", { class: "card" }, h("h1", {}, "Pushes"), h("p", { class: "sub" }, "Every branch update, from git push or the web editor, and the release it started."),
    ps.length ? h("table", {}, h("tr", {}, ...["When", "Who", "Via", "Branch", "Change", "Release"].map((t) => h("th", {}, t))),
      ...ps.map((p) => h("tr", {}, h("td", { class: "small" }, when(p.time)), h("td", {}, p.pusher), h("td", {}, h("span", { class: "chip" }, p.via)),
        h("td", {}, p.ref.replace("refs/heads/", "")),
        h("td", { class: "mono" }, p.deleted ? "deleted" : [short(p.before, 7), " → ", h("a", { href: link({ view: "commits", commit: p.after }) }, short(p.after, 7))]),
        h("td", {}, rels[p.after] ? h("a", { href: "#/releases/" + rels[p.after].id }, rels[p.after].id) : h("span", { class: "mute small" }, p.ref === "refs/heads/" + repo.defaultBranch ? "–" : "not a release branch")))))
      : h("div", { class: "empty" }, "No pushes yet.")));
}

// branchList is the branches to offer; an empty repository has none yet,
// but its default branch is where the first commit goes.
function branchList(info, ref) { return info.branches.length ? info.branches : [{ name: ref }]; }

function branchSelect(repo, ref, info, view) {
  return h("select", { onchange: (e) => (location.hash = `#/repos/${repo.fullName}?` + new URLSearchParams({ ref: e.target.value, view })) },
    ...branchList(info, ref).map((b) => h("option", { value: b.name, selected: b.name === ref }, "⑂ " + b.name)));
}

async function branchesView(body, repo, info, link) {
  if (!info.branches.length) {
    return body.append(h("div", { class: "card" }, h("h1", {}, "Branches"),
      h("p", { class: "sub" }, `This repository is empty. A branch starts from a commit, so add a first file to ${repo.defaultBranch} before creating a branch.`),
      h("a", { class: "btn primary", href: link({ view: "files" }) }, "+ Add the first file")));
  }
  const cs = await Promise.all(info.branches.map((b) => api(`/api/repos/${repo.owner}/${repo.name}/commits/${b.commit}`)));
  const name = h("input", { class: "brname", placeholder: "feature/my-change", "aria-label": "New branch name" });
  const from = h("select", { "aria-label": "Create from" }, ...info.branches.map((b) => h("option", { value: b.name, selected: b.name === info.ref }, "from ⑂ " + b.name)),
    h("option", { value: "" }, "from a commit…"));
  const sha = h("input", { class: "brname mono", placeholder: "full commit SHA", style: "display:none", "aria-label": "Commit SHA" });
  from.addEventListener("change", () => { sha.style.display = from.value ? "none" : ""; });
  const create = async (e) => {
    e.preventDefault();
    const n = name.value.trim(), src = from.value || sha.value.trim();
    if (!n) return toast("Name the branch");
    try {
      const b = await api(`/api/repos/${repo.owner}/${repo.name}/branches`, { method: "POST", body: { name: n, from: src } });
      toast(`Created ${b.name} at ${short(b.commit, 8)}`);
      location.hash = `#/repos/${repo.fullName}?` + new URLSearchParams({ ref: b.name, view: "files" });
    } catch (err) { toast(err.message); }
  };
  body.append(h("div", { class: "card" }, h("h1", {}, "Branches"), h("p", { class: "sub" }, `${repo.defaultBranch} is the default branch. Pushes to release branches start releases.`),
    h("form", { class: "row newbranch", onsubmit: create }, name, from, sha, h("button", { class: "primary", type: "submit" }, "New branch")),
    h("table", {}, h("tr", {}, ...["Branch", "Last commit", "Author", "Updated", ""].map((t) => h("th", {}, t))),
      ...info.branches.map((b, i) => h("tr", {}, h("td", {}, h("b", {}, b.name), b.name === repo.defaultBranch ? [" ", h("span", { class: "chip" }, "default")] : null),
        h("td", {}, h("a", { href: `#/repos/${repo.fullName}?` + new URLSearchParams({ ref: b.name, view: "commits", commit: b.commit }), class: "mono" }, short(b.commit, 8)), " ", cs[i].subject),
        h("td", { class: "small" }, cs[i].author), h("td", { class: "small mute" }, when(cs[i].date)),
        h("td", {}, h("a", { href: `#/repos/${repo.fullName}?` + new URLSearchParams({ ref: b.name, view: "files" }) }, "Browse")))))));
}

async function tagsView(body, repo, link) {
  const ts = await api(`/api/repos/${repo.owner}/${repo.name}/tags`);
  body.append(h("div", { class: "card" }, h("h1", {}, "Tags"),
    ts.length ? h("table", {}, h("tr", {}, h("th", {}, "Tag"), h("th", {}, "Commit")),
      ...ts.map((t) => h("tr", {}, h("td", {}, h("b", {}, t.name)), h("td", {}, h("a", { href: link({ view: "commits", commit: t.commit }), class: "mono" }, short(t.commit, 8))))))
      : h("div", { class: "empty" }, "No tags yet. Push one with git push --tags.")));
}
