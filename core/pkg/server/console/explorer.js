// Explorer: the release graph. Every repository, commit, push, release,
// deployment, signed approval, run, bundle and workspace is a typed object;
// links connect them, and each object has a hash-chained history.
"use strict";

const TYPE_COLORS = {
  repository: "#3b5bdb", commit: "#5f3dc4", push: "#862e9c", release: "#0b7285", environment: "#2b8a3e",
  deployment: "#e67700", approval: "#c2255c", run: "#1864ab", bundle: "#495057", workspace: "#5c940d", person: "#868e96",
  customer: "#d6336c", engagement: "#f08c00", document: "#1098ad", requirement: "#7048e8", deliverable: "#37b24d",
};
const typeIcon = (t) => ({ repository: "▣", commit: "●", push: "↑", release: "⬢", environment: "◆", deployment: "➜",
  approval: "✓", run: "▶", bundle: "⬡", workspace: "▤", person: "☺",
  customer: "★", engagement: "◎", document: "▦", requirement: "!", deliverable: "✎" }[t] || "•");
const exHref = (p) => "#/explorer?" + new URLSearchParams(p).toString();
const lbl = (s) => (/^[0-9a-f]{40}$/.test(s || "") ? s.slice(0, 10) : s || "");
const dot = (t) => h("span", { class: "tdot", style: `background:${TYPE_COLORS[t] || "#999"}` }, typeIcon(t));

async function viewExplorer(query) {
  if (!features.graph) return page("Explorer", "The release graph is not enabled on this server (OPRELEASE_GRAPH=false).");
  const q = new URLSearchParams(query || "");
  const [{ schema, counts }, verify] = await Promise.all([api("/api/graph/schema"), api("/api/graph/verify")]);
  const total = counts.reduce((a, c) => a + c.n, 0);
  const types = h("div", { class: "card xtypes" },
    h("a", { href: exHref({}), class: !q.get("type") && !q.get("id") ? "on" : "" }, h("span", { class: "grow" }, "Everything"), h("span", { class: "mute" }, total)),
    ...counts.map((c) => h("a", { href: exHref({ type: c.type }), class: q.get("type") === c.type && !q.get("id") ? "on" : "" },
      dot(c.type), h("span", { class: "grow" }, c.title), h("span", { class: "mute" }, c.n))));
  const search = h("input", { type: "search", placeholder: "Search any record: customer, engagement, requirement, repo, release, person…", value: q.get("q") || "", class: "grow" });
  const form = h("form", { class: "row", onsubmit: (e) => { e.preventDefault(); location.hash = exHref({ ...(q.get("type") ? { type: q.get("type") } : {}), q: search.value }); } },
    search, h("button", { class: "primary" }, "Search"),
    h("button", { type: "button", onclick: async () => { const r = await api("/api/graph/sync", { method: "POST", body: {} }); toast(`Brought up to date: ${r.stats.applied} change(s)`); route(); } }, "Bring up to date"));
  const chain = h("div", { class: "row small" },
    h("span", { class: "chip " + (verify.valid ? "succeeded" : "failed") }, verify.valid ? "history chain verified" : "history chain BROKEN"),
    h("span", { class: "mute" }, `${verify.events} events · built from the signed records, on this server`));

  let body;
  if (q.get("id")) body = await objectPanel(q.get("type"), q.get("id"), schema);
  else body = await resultsPanel(q);
  $main.className = "xwide";
  $main.replaceChildren(h("div", { class: "xhead" }, h("h1", {}, "Data explorer"), h("p", { class: "sub" }, "One connected model of every customer, engagement, requirement, release, approval and deployment: follow any record to what it touches."), form, chain),
    h("div", { class: "xlayout" }, h("aside", {}, types), h("section", { class: "xmain" }, body)));
}

async function resultsPanel(q) {
  const p = { limit: 100 };
  if (q.get("type")) p.type = q.get("type");
  if (q.get("q")) p.q = q.get("q");
  const [objs, events] = await Promise.all([api("/api/graph/objects?" + new URLSearchParams(p)), q.get("q") || q.get("type") ? [] : api("/api/graph/events?n=12")]);
  const list = objs.filter((o) => o.version > 0);
  const rows = list.map((o) => h("tr", {},
    h("td", {}, dot(o.type)),
    h("td", {}, h("a", { href: exHref({ type: o.type, id: o.id }) }, lbl(o.label)), h("div", { class: "mute small mono" }, o.id.length > 48 ? o.id.slice(0, 48) + "…" : o.id)),
    h("td", { class: "small" }, propsLine(o.props)),
    h("td", { class: "small mute" }, when(o.updatedAt))));
  const res = h("div", { class: "card" }, list.length ? h("table", {}, h("tr", {}, ...["", "Object", "Properties", "Updated"].map((t) => h("th", {}, t))), ...rows)
    : h("div", { class: "empty" }, "Nothing matches."));
  if (!events.length) return res;
  return h("div", {}, res, h("div", { class: "card" }, h("b", {}, "Latest changes"), timeline(events, true)));
}

function propsLine(props) {
  const skip = new Set(["title", "name", "subject", "login", "configRootHashes", "phases"]);
  return Object.entries(props || {}).filter(([k]) => !skip.has(k)).slice(0, 5)
    .map(([k, v]) => h("span", { class: "kv" }, k, h("b", {}, typeof v === "string" && /^sha256:|^[0-9a-f]{40}$/.test(v) ? short(v, 10) : String(v).slice(0, 40))));
}

async function objectPanel(type, id, schema) {
  const enc = new URLSearchParams({ type, id });
  const [d, sub] = await Promise.all([api("/api/graph/object?" + enc), api("/api/graph/lineage?" + enc + "&depth=2")]);
  const o = d.object;
  const typeTitle = (schema.objects.find((x) => x.name === o.type) || {}).title || o.type;
  const props = h("table", { class: "props" }, ...Object.entries(o.props || {}).map(([k, v]) => h("tr", {}, h("th", {}, k),
    h("td", { class: "mono" }, typeof v === "object" ? JSON.stringify(v) : String(v)))));
  const groups = {};
  for (const l of d.links) (groups[(l.out ? "" : "← ") + (l.out ? l.title || l.rel : inverse(l))] ||= []).push(l);
  const links = Object.entries(groups).map(([title, ls]) => h("div", { class: "lgroup" }, h("div", { class: "small mute" }, title),
    ...ls.map((l) => { const other = l.out ? l.to : l.from; return h("a", { class: "lchip", href: exHref({ type: other.type, id: other.id }) }, dot(other.type), lbl(l.label)); })));
  return h("div", {},
    h("div", { class: "card" }, h("div", { class: "row" }, dot(o.type), h("div", { class: "grow" }, h("div", { class: "small mute" }, typeTitle),
      h("h2", { class: "xtitle" }, lbl(o.label))), h("span", { class: "mute small" }, `version ${o.version} · ${d.links.length} links`)),
      o.version === 0 ? h("p", { class: "small mute" }, "Known only through links so far: no source has described this object yet.") : null),
    h("div", { class: "xgrid" },
      h("div", { class: "card" }, h("b", {}, "Lineage"), h("span", { class: "mute small" }, "  two hops in every direction; click a node to move"), lineageSVG(sub)),
      h("div", {}, h("div", { class: "card" }, h("b", {}, "Linked objects"), links.length ? links : h("div", { class: "mute small" }, "No links.")),
        h("div", { class: "card" }, h("b", {}, "Properties"), props))),
    h("div", { class: "card" }, h("b", {}, "History"), h("span", { class: "mute small" }, "  every change is an event; each event's hash covers the one before it"), timeline(d.history.slice().reverse(), false)));
}

function inverse(l) {
  const map = { in_repo: "commits", authored_by: "authored", to_repo: "pushes", pushed: "pushed in", pushed_by: "pushed", of_commit: l.from.type === "release" ? "released in" : l.from.type === "run" ? "runs" : "bundles",
    of_repo: "releases", of_release: "deployments", into: "deployments", requested_by: "requested", executed_by: "executes", approves: "approvals",
    signed_for: "signed", sealed: "sealed by", applied: "applied by", binds: "pinned by", in_env: "workspaces",
    for_customer: "engagements", delivered_through: "engagements", deploys_to: "engagements", staffed_by: "engagements",
    in_engagement: l.from.type + "s", from_document: "requirements", signed_off_by: "signed off", addresses: "deliverables",
    targets: "deliverables", committed_as: "deliverable" };
  return map[l.rel] || l.rel;
}

function timeline(events, withObject) {
  return h("div", { class: "tl" }, ...events.map((e) => h("div", { class: "tlrow" },
    h("span", { class: "tlseq mono" }, "#" + e.seq),
    h("div", { class: "grow" }, h("div", {}, h("b", {}, e.kind), withObject ? [" · ", h("a", { href: exHref({ type: e.object.type, id: e.object.id }) }, e.props.title || e.props.name || e.props.subject || e.object.id)] : null),
      h("div", { class: "small mute" }, when(e.at), e.actor ? " · " + e.actor : "", e.links && e.links.length ? ` · +${e.links.length} link${e.links.length > 1 ? "s" : ""}` : "")),
    h("code", { class: "mute", title: e.hash }, short(e.hash, 10)))));
}

// Radial layout: root in the middle, first hop on the inner ring, second hop
// on the outer ring. Deterministic, no layout library.
function lineageSVG(sub) {
  const NS = "http://www.w3.org/2000/svg";
  const s = (tag, attrs, ...kids) => { const el = document.createElementNS(NS, tag); for (const [k, v] of Object.entries(attrs)) el.setAttribute(k, v); kids.forEach((k) => el.append(k)); return el; };
  const key = (r) => r.type + "\u0000" + r.id;
  const depth = new Map([[key(sub.root), 0]]);
  const adj = new Map();
  for (const l of sub.links) { for (const [a, b] of [[l.from, l.to], [l.to, l.from]]) { (adj.get(key(a)) || adj.set(key(a), []).get(key(a))).push(key(b)); } }
  const queue = [key(sub.root)];
  const parent = new Map();
  while (queue.length) { const k = queue.shift(); for (const n of adj.get(k) || []) if (!depth.has(n)) { depth.set(n, depth.get(k) + 1); parent.set(n, k); queue.push(n); } }
  const objs = new Map(sub.objects.map((o) => [key(o), o]));
  const rings = [[], [], []];
  for (const [k, d] of depth) if (d <= 2 && objs.has(k)) rings[d].push(k);
  const W = 640, H = 460, cx = W / 2, cy = H / 2, R = [0, 120, 205];
  const pos = new Map([[rings[0][0], [cx, cy, 0]]]);
  const sortBy = (k) => objs.get(k).type + objs.get(k).label;
  rings[1].sort((a, b) => sortBy(a).localeCompare(sortBy(b))).forEach((k, i, arr) => { const t = (2 * Math.PI * i) / arr.length - Math.PI / 2; pos.set(k, [cx + R[1] * Math.cos(t), cy + R[1] * 0.92 * Math.sin(t), t]); });
  rings[2].sort((a, b) => (pos.get(parent.get(a))?.[2] ?? 0) - (pos.get(parent.get(b))?.[2] ?? 0) || sortBy(a).localeCompare(sortBy(b)))
    .forEach((k, i, arr) => { const t = (2 * Math.PI * i) / arr.length - Math.PI / 2 + Math.PI / arr.length; pos.set(k, [cx + R[2] * Math.cos(t), cy + R[2] * 0.92 * Math.sin(t), t]); });
  const svg = s("svg", { viewBox: `0 0 ${W} ${H}`, class: "lineage", role: "img", "aria-label": "lineage graph" });
  for (const l of sub.links) {
    const a = pos.get(key(l.from)), b = pos.get(key(l.to));
    if (!a || !b) continue;
    svg.append(s("line", { x1: a[0], y1: a[1], x2: b[0], y2: b[1], class: "edge" }));
  }
  for (const [k, [x, y]] of pos) {
    const o = objs.get(k), root = k === rings[0][0];
    const full = lbl(o.label), label = full.length > 18 ? full.slice(0, 17) + "…" : full;
    const a = s("a", { href: exHref({ type: o.type, id: o.id }) },
      s("circle", { cx: x, cy: y, r: root ? 17 : 12, fill: TYPE_COLORS[o.type] || "#999", class: root ? "node root" : "node" }),
      s("text", { x, y: y + 4, class: "nicon", "text-anchor": "middle" }, typeIcon(o.type)),
      s("text", { x, y: y + (root ? 32 : 26), class: "nlabel", "text-anchor": "middle" }, label));
    a.append(s("title", {}, `${o.type}: ${o.label}`));
    svg.append(a);
  }
  return svg;
}
