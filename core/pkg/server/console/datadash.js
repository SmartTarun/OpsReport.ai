// Dashboards: tiles of saved read-only queries on a customer's database, shown
// as a number, a bar chart, a line chart or a table. Tiles come from "Add to
// dashboard" under any result or answer, or from the assistant's suggestions.
// Every tile run is a recorded query. Values go through textContent only.
// Uses h(), api(), toast(), page() from app.js and dbApi(), dbResult() from
// databases.js.
"use strict";

const SVGNS = "http://www.w3.org/2000/svg";
// sv builds an SVG element; text children become text nodes.
function sv(tag, attrs, ...kids) {
  const el = document.createElementNS(SVGNS, tag);
  for (const [k, v] of Object.entries(attrs || {})) if (v != null) el.setAttribute(k, v);
  for (const k of kids.flat()) if (k != null) el.append(k instanceof Node ? k : document.createTextNode(String(k)));
  return el;
}
const ddNum = (v) => (v == null || v === "" || isNaN(Number(v)) ? null : Number(v));
const ddFmt = (n) => (Math.abs(n) >= 1e6 ? (n / 1e6).toFixed(1) + "M" : Math.abs(n) >= 1e4 ? (n / 1e3).toFixed(1) + "k" : n.toLocaleString(undefined, { maximumFractionDigits: 2 }));
// ddValueCol is the first numeric column after the label (or the only one).
function ddValueCol(r) {
  for (let i = r.columns.length > 1 ? 1 : 0; i < r.columns.length; i++) if (r.rows.some((row) => ddNum(row[i]) !== null)) return i;
  return -1;
}

async function viewDataDash(query) {
  if (!features.connections) return page("Dashboards", "Database connections are not enabled on this server.");
  const list = await api("/api/connections");
  if (!list.length) return dataPage("Dashboards", "Build a dashboard from a customer's database.", h("div", { class: "card empty" }, "No databases connected yet. ", h("a", { href: "#/databases" }, "Go to Databases")));
  const want = new URLSearchParams(query || "").get("c");
  const c = list.find((x) => x.id === want) || list[0];
  const pick = h("select", { "aria-label": "Database", onchange: (e) => { location.hash = "#/datadash?c=" + encodeURIComponent(e.target.value); } },
    ...list.map((x) => h("option", { value: x.id, selected: x.id === c.id }, x.name)));
  const grid = h("div", { class: "ddgrid" }), sugg = h("div", {});
  const suggest = h("button", { onclick: async () => {
    suggest.disabled = true;
    sugg.replaceChildren(h("div", { class: "card small mute" }, "The assistant is reading the schema and trying out tiles…"));
    try {
      const ts = await dbApi(c.id, "/suggest-tiles", { method: "POST", body: {} });
      sugg.replaceChildren(h("div", { class: "card" }, h("b", {}, "Suggested tiles"), h("p", { class: "small mute" }, ts.length ? "Each query ran once to check it works. Add the ones you want." : "No suggestion worked on this database. Try again, or add business notes first."),
        ...ts.map((t) => {
          const add = h("button", { onclick: async () => {
            add.disabled = true;
            try { await dbApi(c.id, "/tiles", { method: "POST", body: t }); add.textContent = "Added"; load(); } catch (e) { toast(e.message); add.disabled = false; }
          } }, "Add");
          return h("div", { class: "row ddsugg" }, h("div", { class: "grow" }, h("b", {}, t.title), h("span", { class: "chip" }, t.chart), h("pre", { class: "mono dbpre small" }, t.query)), add);
        })));
    } catch (e) { sugg.replaceChildren(h("div", { class: "card dbnote bad" }, e.message)); }
    suggest.disabled = false;
  } }, "Suggest tiles with AI");

  async function load() {
    const fresh = await dbApi(c.id, "");
    const tiles = fresh.tiles || [];
    grid.replaceChildren(...(tiles.length ? tiles.map((t) => ddTile(c, t)) : [h("div", { class: "card empty ddempty" }, "No tiles yet. Run a query or ask a question on ", h("a", { href: dbHref(c.id) }, c.name), " and choose Add to dashboard, or let the assistant suggest some.")]));
  }
  dataPage("Dashboards", "Live figures from the customer's database. Every tile is a read-only query, and every refresh is recorded.",
    h("div", { class: "row", style: "margin-bottom:12px" }, pick, h("a", { class: "btn", href: dbHref(c.id) }, "Browse and ask"), h("span", { class: "grow" }), suggest,
      h("button", { onclick: () => load() }, "Refresh all")), sugg, grid);
  await load();
}

function ddTile(c, t) {
  const body = h("div", { class: "ddbody" }, h("div", { class: "small mute" }, "Loading…"));
  const meta = h("div", { class: "small mute ddmeta" });
  let res = null, asTable = false;
  const toggle = h("button", { class: "linkbtn small", type: "button", onclick: () => { asTable = !asTable; show(); } }, "Show as table");
  function show() {
    toggle.textContent = asTable ? "Show as " + t.chart : "Show as table";
    toggle.style.display = t.chart === "table" ? "none" : "";
    body.replaceChildren(asTable || t.chart === "table" ? dbResult(res) : ddChart(t.chart, res));
  }
  async function run() {
    try {
      res = await dbApi(c.id, `/tiles/${encodeURIComponent(t.id)}/run`, { method: "POST", body: {} });
      meta.textContent = `${res.rows.length} row${res.rows.length === 1 ? "" : "s"} · ${res.elapsedMs} ms · ${new Date().toLocaleTimeString()}`;
      show();
    } catch (e) { body.replaceChildren(h("div", { class: "dbnote bad" }, e.message)); }
  }
  const card = h("div", { class: "card ddtile" + (t.chart === "table" || t.chart === "line" ? " wide" : "") },
    h("div", { class: "row" }, h("b", { class: "grow" }, t.title), toggle,
      h("button", { class: "ddicon", type: "button", title: "Refresh", "aria-label": "Refresh " + t.title, onclick: run }, "↻"),
      h("button", { class: "ddicon", type: "button", title: "Remove tile", "aria-label": "Remove " + t.title, onclick: async () => {
        if (!confirm(`Remove the tile "${t.title}"? The data is not changed.`)) return;
        try { await dbApi(c.id, `/tiles/${encodeURIComponent(t.id)}`, { method: "DELETE" }); card.remove(); } catch (e) { toast(e.message); }
      } }, "×")),
    body, h("details", { class: "small" }, h("summary", {}, "Query"), h("pre", { class: "mono dbpre" }, t.query)), meta);
  run();
  return card;
}

// ddChart draws one series: the first column labels it, the first numeric
// column after it is the value.
function ddChart(kind, r) {
  if (!r.rows.length) return h("div", { class: "small mute" }, "No rows.");
  const vi = ddValueCol(r);
  if (vi < 0) return dbResult(r);
  if (kind === "number") {
    const n = ddNum(r.rows[0][vi]);
    return h("div", { class: "ddnumber", title: r.columns[vi].name }, n === null ? String(r.rows[0][vi]) : ddFmt(n), h("div", { class: "small mute" }, r.columns[vi].name));
  }
  const li = vi === 0 ? -1 : 0;
  const pts = r.rows.slice(0, 50).map((row, i) => ({ label: li < 0 ? String(i + 1) : row[li] == null ? "null" : String(row[li]), v: ddNum(row[vi]) ?? 0 }));
  return kind === "line" ? ddLine(pts, r.columns[vi].name) : ddBars(pts, r.columns[vi].name);
}

// Horizontal bars: labels stay readable, 4px rounded ends, 2px gaps.
function ddBars(pts, name) {
  const max = Math.max(0, ...pts.map((p) => p.v)) || 1, rowH = 22, W = 420, LW = 130, VW = 56;
  const svg = sv("svg", { viewBox: `0 0 ${W} ${pts.length * rowH}`, width: W, class: "ddsvg", role: "img", "aria-label": name });
  pts.forEach((p, i) => {
    const y = i * rowH, w = Math.max(2, ((W - LW - VW) * Math.max(0, p.v)) / max);
    svg.append(sv("g", { class: "ddmark" }, sv("title", {}, `${p.label}: ${p.v.toLocaleString()}`),
      sv("rect", { x: 0, y, width: W, height: rowH, fill: "transparent" }),
      sv("text", { x: LW - 8, y: y + rowH / 2 + 4, "text-anchor": "end", class: "ddlabel" }, p.label.length > 18 ? p.label.slice(0, 17) + "…" : p.label),
      sv("rect", { x: LW, y: y + 3, width: w, height: rowH - 6, rx: 4, class: "ddbar" }),
      sv("text", { x: LW + w + 6, y: y + rowH / 2 + 4, class: "ddval" }, ddFmt(p.v))));
  });
  return svg;
}

// Line: a 2px line, a hover dot and value for each point, min and max on
// the axis.
function ddLine(pts, name) {
  const W = 900, H = 220, L = 52, B = 24, T = 10, R = 16;
  const vs = pts.map((p) => p.v), lo = Math.min(0, ...vs), hi = Math.max(...vs, lo + 1);
  const x = (i) => L + (pts.length < 2 ? (W - L - R) / 2 : (i * (W - L - R)) / (pts.length - 1));
  const y = (v) => T + (H - T - B) * (1 - (v - lo) / (hi - lo));
  const svg = sv("svg", { viewBox: `0 0 ${W} ${H}`, width: W, class: "ddsvg", role: "img", "aria-label": name },
    sv("line", { x1: L, x2: W - R, y1: y(lo), y2: y(lo), class: "ddaxis" }),
    sv("line", { x1: L, x2: W - R, y1: y(hi), y2: y(hi), class: "ddgridline" }),
    sv("text", { x: L - 6, y: y(hi) + 4, "text-anchor": "end", class: "ddlabel" }, ddFmt(hi)),
    sv("text", { x: L - 6, y: y(lo) + 4, "text-anchor": "end", class: "ddlabel" }, ddFmt(lo)),
    sv("polyline", { points: pts.map((p, i) => `${x(i)},${y(p.v)}`).join(" "), class: "ddline" }));
  const step = Math.max(1, Math.ceil(pts.length / 6));
  pts.forEach((p, i) => {
    if (i % step === 0 || i === pts.length - 1) svg.append(sv("text", { x: x(i), y: H - 6, "text-anchor": pts.length > 1 && i === 0 ? "start" : pts.length > 1 && i === pts.length - 1 ? "end" : "middle", class: "ddlabel" }, p.label.slice(0, 10)));
    svg.append(sv("g", { class: "ddmark" }, sv("title", {}, `${p.label}: ${p.v.toLocaleString()}`),
      sv("rect", { x: x(i) - (W - L - R) / Math.max(2, pts.length) / 2, y: T, width: (W - L - R) / Math.max(2, pts.length), height: H - T - B, fill: "transparent" }),
      sv("circle", { cx: x(i), cy: y(p.v), r: 4, class: "dddot" })));
  });
  return svg;
}
