// Databases: the customer's data sources in the Data section. Add a
// connection, test it, browse schemas and tables, run read-only queries, keep
// business notes, and ask the assistant in plain words. The form comes
// from the connector's own description (/api/connectors), so a new connector
// needs no change here.
// Uses h(), api(), toast(), when() from app.js. Values from the customer's
// database go through textContent only.
"use strict";

const dbHref = (id, sub) => "#/databases" + (id ? "/" + encodeURIComponent(id) : "") + (sub ? "/" + sub : "");
const dbApi = (id, path, opts) => api(`/api/connections/${encodeURIComponent(id)}${path}`, opts);

function dataPage(title, sub, ...body) {
  page(title, sub, ...body);
  $main.className = "xwide";
}
const dbWhere = (c) => `${c.settings.user ? c.settings.user + " @ " : ""}${c.settings.host || ""}${c.settings.port ? ":" + c.settings.port : ""}${c.settings.database ? " / " + c.settings.database : ""}`;
const dbStatus = (ck) => !ck ? h("span", { class: "chip" }, "not tested")
  : h("span", { class: "chip " + (ck.ok ? "succeeded" : "failed"), title: "Tested " + when(ck.at) }, ck.ok ? "connected" : "failed");
const dbWarnings = (info) => ((info && info.warnings) || []).map((w) => h("div", { class: "dbnote warn" }, w));

async function viewDatabases(parts) {
  if (!features.connections) return page("Databases", "Database connections are not enabled on this server (OPRELEASE_CONNECTIONS=false).");
  if (!parts[0]) return dbList();
  if (parts[0] === "new") return features.manageData ? dbForm(null) : dbList();
  const id = decodeURIComponent(parts[0]);
  const c = await dbApi(id, "");
  return parts[1] === "edit" && features.manageData ? dbForm(c) : dbWorkspace(c);
}

// ---------- List ----------
async function dbList() {
  const [list, kinds] = await Promise.all([api("/api/connections"), api("/api/connectors")]);
  const title = (id) => (kinds.find((k) => k.id === id) || { title: id }).title;
  const cards = list.map((c) => {
    const test = h("button", { onclick: async () => {
      test.disabled = true; test.textContent = "Testing…";
      try { await dbApi(c.id, "/test", { method: "POST", body: {} }); toast(`${c.name}: connected`); } catch (e) { toast(`${c.name}: ${e.message}`); }
      if (location.hash.replace(/\/$/, "") === dbHref()) route();
    } }, "Test");
    return h("div", { class: "card" },
      h("div", { class: "row" }, h("div", { class: "grow" }, h("a", { class: "dbname", href: dbHref(c.id) }, c.name), h("div", { class: "small mute" }, title(c.kind), " · ", h("span", { class: "mono" }, dbWhere(c)))),
        dbStatus(c.lastCheck), h("a", { class: "btn", href: dbHref(c.id) }, "Browse"), h("a", { class: "btn", href: "#/datadash?c=" + encodeURIComponent(c.id) }, "Dashboard"), test,
        features.manageData ? h("a", { class: "btn", href: dbHref(c.id, "edit") }, "Edit") : null,
        features.manageData ? h("button", { class: "danger", onclick: async () => {
          if (!confirm(`Remove the connection "${c.name}" and its saved password? The database itself is not changed.`)) return;
          try { await dbApi(c.id, "", { method: "DELETE" }); toast("Connection removed"); route(); } catch (e) { toast(e.message); }
        } }, "Remove") : null),
      c.lastCheck && !c.lastCheck.ok ? h("div", { class: "dbnote bad" }, c.lastCheck.error) : null,
      c.lastCheck && c.lastCheck.ok ? h("div", { class: "small mute", style: "margin-top:6px" }, `${c.lastCheck.server.version} · tested ${when(c.lastCheck.at)}`) : null,
      c.lastCheck && c.lastCheck.ok ? dbWarnings(c.lastCheck.server) : null);
  });
  dataPage("Databases", "Look into the customer's databases without leaving the engagement. Access is read-only and every query is recorded.",
    h("div", { class: "row", style: "margin-bottom:12px" }, features.manageData ? h("a", { class: "btn dbadd", href: dbHref("new") }, "+ Add connection") : null,
      h("span", { class: "small mute" }, "Available: " + kinds.map((k) => k.title).join(", "))),
    ...(cards.length ? cards : [h("div", { class: "card empty" }, features.manageData ? "No databases connected yet." : "No databases connected yet. A delivery lead can add one.")]));
}

// ---------- Add and edit ----------
async function dbForm(c) {
  const kinds = await api("/api/connectors");
  let kind = kinds.find((k) => k.id === (c ? c.kind : kinds[0] && kinds[0].id));
  if (!kind) return dataPage("Databases", "This server has no connector for this connection.");
  const name = h("input", { required: true, maxlength: 80, value: c ? c.name : "", placeholder: "Acme Retail orders" });
  const grid = h("div", { class: "formgrid dbgrid" }), out = h("div", { role: "status" });
  let inputs = {};
  const render = () => {
    inputs = {};
    const cells = kind.fields.map((f) => {
      const saved = f.secret && c && c.secretsSet.includes(f.name);
      const v = f.secret ? "" : c ? c.settings[f.name] || "" : f.default || "";
      const a = { placeholder: saved ? "saved, leave empty to keep" : f.placeholder, required: f.required && !saved, spellcheck: "false", autocomplete: f.secret ? "new-password" : "off" };
      const el = f.options ? h("select", {}, ...f.options.map((x) => h("option", { value: x, selected: x === v }, x)))
        : f.multiline ? h("textarea", { ...a, rows: 3, class: "mono" }, v) : h("input", { ...a, type: f.secret ? "password" : "text", value: v });
      inputs[f.name] = el;
      return h("label", { class: f.multiline ? "span2" : "" }, h("span", {}, f.label, f.required ? "" : " (optional)"), el, f.help ? h("span", { class: "dbhelp" }, f.help) : null);
    });
    grid.replaceChildren(h("label", {}, h("span", {}, "Name"), name),
      c || kinds.length < 2 ? "" : h("label", {}, h("span", {}, "Type"), h("select", { onchange: (e) => { kind = kinds.find((k) => k.id === e.target.value); render(); } },
        ...kinds.map((k) => h("option", { value: k.id, selected: k === kind }, k.title)))), ...cells);
  };
  render();
  const body = () => ({ name: name.value, kind: kind.id, settings: Object.fromEntries(Object.entries(inputs).map(([k, el]) => [k, el.value])) });
  const say = (cls, ...t) => out.replaceChildren(h("div", { class: "dbnote " + cls }, ...t));
  const busy = async (fn) => {
    form.querySelectorAll("button").forEach((b) => (b.disabled = true));
    try { await fn(); } catch (e) { say("bad", e.message); }
    form.querySelectorAll("button").forEach((b) => (b.disabled = false));
  };
  const form = h("form", { class: "card", autocomplete: "off", onsubmit: (ev) => { ev.preventDefault(); busy(async () => {
    const s = c ? await dbApi(c.id, "", { method: "PUT", body: body() }) : await api("/api/connections", { method: "POST", body: body() });
    // Record whether it works; a failed test is shown on the list.
    const ok = await dbApi(s.id, "/test", { method: "POST", body: {} }).then(() => true, () => false);
    location.hash = ok ? dbHref(s.id) : dbHref();
  }); } }, grid, out,
    h("div", { class: "row", style: "margin-top:12px" },
      h("button", { type: "button", onclick: () => { if (form.reportValidity()) busy(async () => {
        say("", "Testing…");
        const i = await api("/api/connections/test", { method: "POST", body: { ...body(), id: c ? c.id : "" } });
        out.replaceChildren(h("div", { class: "dbnote ok" }, `Connected to ${i.version} as ${i.user}.`), ...dbWarnings(i));
      }); } }, "Test connection"),
      h("button", { class: "primary" }, "Save"), h("a", { class: "btn", href: dbHref() }, "Cancel"),
      h("span", { class: "small mute" }, "Passwords are encrypted on this server and never shown again.")));
  dataPage(c ? `Edit ${c.name}` : `Add a ${kinds.length > 1 ? "database" : kind.title} connection`, c ? "Changing where the connection points needs the password again." : "Connect with a role that can only read.", form);
  name.focus();
}

// ---------- Browse and query ----------
async function dbWorkspace(c) {
  const tree = h("div", { class: "card dbtree" }, h("div", { class: "small mute" }, "Loading schemas…"));
  const detail = h("div", {}), result = h("div", {});
  const sql = h("textarea", { class: "mono dbsql", rows: 5, spellcheck: "false", "aria-label": "Query", placeholder: "SELECT …" });
  const rows = h("select", { "aria-label": "Rows" }, ...[100, 500, 1000].map((n) => h("option", { value: n }, `${n} rows`)));
  const runBtn = h("button", { class: "primary", onclick: () => run() }, "Run");
  async function run() {
    if (runBtn.disabled) return;
    runBtn.disabled = true;
    result.replaceChildren(h("div", { class: "card small mute" }, "Running…"));
    const q = sql.value;
    try { const r = await dbApi(c.id, "/query", { method: "POST", body: { query: q, rows: Number(rows.value) } }); result.replaceChildren(dbResult(r, dbAddTile(c, q, r))); } catch (e) {
      result.replaceChildren(h("div", { class: "card" }, h("div", { class: "dbnote bad", style: "margin:0" }, e.message)));
    }
    runBtn.disabled = false;
  }
  sql.addEventListener("keydown", (e) => { if (e.key === "Enter" && (e.ctrlKey || e.metaKey)) { e.preventDefault(); run(); } });

  let picked = null;
  async function pick(t, link) {
    if (picked) picked.classList.remove("on");
    (picked = link).classList.add("on");
    try {
      const cols = await dbApi(c.id, "/columns?" + new URLSearchParams({ schema: t.schema, table: t.name }));
      if (picked !== link) return; // another table was chosen meanwhile
      detail.replaceChildren(h("div", { class: "card" },
        h("div", { class: "row" }, h("div", { class: "grow" }, h("b", { class: "mono" }, `${t.schema}.${t.name}`), h("div", { class: "small mute" }, [t.type, t.rows >= 0 ? `about ${t.rows.toLocaleString()} rows` : "", t.comment].filter(Boolean).join(" · "))),
          t.readable ? h("button", { onclick: () => { sql.value = t.sample; run(); } }, "Show rows") : h("span", { class: "chip" }, "no access")),
        h("div", { class: "dbcols" }, h("table", {}, h("tr", {}, ...["Column", "Type", "Required", "Description"].map((x) => h("th", {}, x))),
          ...cols.map((x) => h("tr", {}, h("td", { class: "mono" }, x.name, x.key ? h("span", { class: "dbkey", title: "Primary key" }, "key") : null), h("td", { class: "mono mute" }, x.type),
            h("td", { class: "small" }, x.nullable ? "" : "yes"), h("td", { class: "small mute" }, x.comment || "")))))));
    } catch (e) { if (picked === link) detail.replaceChildren(h("div", { class: "card dbnote bad" }, e.message)); }
  }
  function schemaNode(s, open) {
    const list = h("div", { class: "dbtables" });
    let loaded = false;
    const node = h("details", { ontoggle: async () => {
      if (!node.open || loaded) return;
      loaded = true;
      list.replaceChildren(h("div", { class: "small mute" }, "Loading…"));
      try {
        const ts = await dbApi(c.id, "/tables?" + new URLSearchParams({ schema: s.name }));
        list.replaceChildren(...(ts.length ? ts.map((t) => {
          const b = h("button", { class: "dbtable", title: t.comment || t.type, onclick: () => pick(t, b) }, h("span", { class: "grow mono" }, t.name),
            h("span", { class: "small mute" }, !t.readable ? "no access" : t.type !== "table" ? t.type : t.rows >= 0 ? t.rows.toLocaleString() : ""));
          return b;
        }) : [h("div", { class: "small mute" }, "No tables.")]));
      } catch (e) { loaded = false; list.replaceChildren(h("div", { class: "dbnote bad" }, e.message)); }
    } }, h("summary", {}, h("b", {}, s.name), h("span", { class: "small mute" }, ` ${s.tables}`)), list);
    node.open = open;
    return node;
  }

  dataPage(c.name, dbWhere(c), h("div", { class: "row", style: "margin-bottom:12px" }, h("a", { href: dbHref() }, "← All databases"), h("span", { class: "chip succeeded" }, "read-only"),
    h("span", { class: "grow" }), h("a", { class: "btn", href: "#/datadash?c=" + encodeURIComponent(c.id) }, "Dashboard"),
    features.manageData ? h("a", { class: "btn", href: dbHref(c.id, "edit") }, "Edit") : null),
    ...(c.lastCheck && c.lastCheck.ok ? dbWarnings(c.lastCheck.server) : []),
    h("div", { class: "xlayout dblayout" }, tree, h("section", { class: "xmain" }, dbAsk(c, sql), dbNotes(c), detail,
      h("div", { class: "card" }, sql, h("div", { class: "row", style: "margin-top:8px" }, runBtn, rows, h("span", { class: "small mute" }, "Ctrl+Enter runs the query. Changes to data are refused."))), result)));
  try {
    const ss = await dbApi(c.id, "/schemas");
    const first = ss.findIndex((s) => s.tables > 0);
    tree.replaceChildren(...(ss.length ? ss.map((s, i) => schemaNode(s, i === first)) : [h("div", { class: "small mute" }, "This role cannot see any schema.")]));
  } catch (e) { tree.replaceChildren(h("div", { class: "dbnote bad", style: "margin:0" }, e.message)); }
}

// ---------- Ask in plain words ----------
// The assistant writes one read-only query from the schema and the business
// notes; the server runs it like any other query. Rows reach the model only
// when it runs on this machine.
function dbAsk(c, sql) {
  const q = h("input", { class: "grow", maxlength: 1000, placeholder: "e.g. Which region had the most revenue last month?", "aria-label": "Question" });
  const out = h("div", {});
  const btn = h("button", { class: "primary", type: "submit" }, "Ask");
  return h("form", { class: "card dbask", onsubmit: async (ev) => {
    ev.preventDefault();
    if (!q.value.trim() || btn.disabled) return;
    btn.disabled = true;
    out.replaceChildren(h("div", { class: "small mute", style: "margin-top:8px" }, "Thinking… the assistant is writing a query."));
    try {
      const a = await dbApi(c.id, "/ask", { method: "POST", body: { question: q.value } });
      if (a.sql) sql.value = a.sql;
      out.replaceChildren(...[
        a.summary ? h("p", { class: "dbsummary" }, a.summary) : null,
        a.error ? h("div", { class: "dbnote bad" }, a.error, a.sql ? " The query is in the editor below, so you can fix it." : "") : null,
        a.sql ? h("details", { class: "small" }, h("summary", {}, "Query the assistant wrote"), h("pre", { class: "mono dbpre" }, a.sql)) : null,
        a.result ? dbResult(a.result, dbAddTile(c, a.sql, a.result, q.value)) : null,
        h("div", { class: "small mute", style: "margin-top:6px" }, [a.model ? "Answered by " + a.model : "", a.note].filter(Boolean).join(" · "))].filter(Boolean));
    } catch (e) { out.replaceChildren(h("div", { class: "dbnote bad" }, e.message)); }
    btn.disabled = false;
  } }, h("b", {}, "Ask about this data"), h("div", { class: "row", style: "margin-top:8px" }, q, btn), out);
}

// ---------- Business notes ----------
// What the data means (terms, joins, how revenue is worked out), for the
// team and for the assistant.
function dbNotes(c) {
  const ta = h("textarea", { rows: 6, maxlength: 8192, class: "dbsql", placeholder: "e.g. Revenue is order_items.quantity × unit_price. Cancelled orders do not count.", "aria-label": "Business notes" }, c.notes || "");
  const say = h("span", { class: "small mute", role: "status" });
  const save = h("button", { type: "button", class: "primary", onclick: async () => {
    save.disabled = true;
    try { c.notes = (await dbApi(c.id, "/notes", { method: "PUT", body: { notes: ta.value } })).notes; say.textContent = "Saved."; } catch (e) { say.textContent = e.message; }
    save.disabled = false;
  } }, "Save notes");
  const draft = h("button", { type: "button", onclick: async () => {
    if (ta.value.trim() && !confirm("Replace the notes in the box with a draft from the assistant? Nothing is saved until you press Save notes.")) return;
    draft.disabled = true; say.textContent = "Drafting from the schema…";
    try { ta.value = (await dbApi(c.id, "/describe", { method: "POST", body: {} })).notes; say.textContent = "Draft ready. Check it, then save."; } catch (e) { say.textContent = e.message; }
    draft.disabled = false;
  } }, "Draft with AI");
  return h("details", { class: "card dbnotes" },
    h("summary", {}, h("b", {}, "Business notes"), h("span", { class: "small mute" }, c.notes ? " · " + c.notes.split("\n")[0].slice(0, 90) : " · none yet: explain what the data means")),
    h("p", { class: "small mute" }, "Shared with your team and given to the assistant with every question. Drafts use the schema only, never rows."),
    ta, h("div", { class: "row", style: "margin-top:8px" }, save, draft, say));
}

// dbAddTile is the "Add to dashboard" control under a result.
function dbAddTile(c, query, r, title) {
  if (!query || !r || !r.columns.length) return null;
  const guess = r.rows.length === 1 && r.columns.length === 1 ? "number" : r.columns.length >= 2 && /date|time/.test(r.columns[0].type) ? "line" : r.columns.length === 2 ? "bar" : "table";
  const name = h("input", { maxlength: 80, value: (title || "").slice(0, 80), placeholder: "Tile title", "aria-label": "Tile title" });
  const chart = h("select", { "aria-label": "Show as" }, ...[["number", "Number"], ["bar", "Bar chart"], ["line", "Line chart"], ["table", "Table"]].map(([v, l]) => h("option", { value: v, selected: v === guess }, l)));
  const btn = h("button", { type: "button", onclick: async () => {
    if (!name.value.trim()) { name.focus(); return toast("Give the tile a title"); }
    btn.disabled = true;
    try { await dbApi(c.id, "/tiles", { method: "POST", body: { title: name.value, query, chart: chart.value } }); toast("Added to the dashboard"); btn.textContent = "Added"; } catch (e) { toast(e.message); btn.disabled = false; }
  } }, "Add to dashboard");
  return h("div", { class: "row dbtileadd" }, name, chart, btn);
}

function dbResult(r, extra) {
  const numeric = r.columns.map((c) => /^(int|float|numeric|money)/.test(c.type));
  const notes = [`${r.rows.length.toLocaleString()} row${r.rows.length === 1 ? "" : "s"} in ${r.elapsedMs} ms`, r.more ? "more rows were left out" : "", r.cutCells ? "long values are shortened" : ""].filter(Boolean).join(" · ");
  return h("div", { class: "card" }, h("div", { class: "small mute" }, notes), extra || null,
    h("div", { class: "dbrows" }, h("table", {}, h("thead", {}, h("tr", {}, ...r.columns.map((c, i) => h("th", { class: numeric[i] ? "num" : "" }, c.name, h("div", { class: "dbtype" }, c.type))))),
      h("tbody", {}, ...r.rows.map((row) => h("tr", {}, ...row.map((v, i) => h("td", { class: "mono" + (numeric[i] ? " num" : "") }, v === null ? h("span", { class: "dbnull" }, "null") : v))))))));
}
