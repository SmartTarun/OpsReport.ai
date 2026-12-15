// Oprelease console: environments, approvals, releases, hosted repositories
// and the audit trail. Vanilla JS, no build step; every value from the API is
// inserted with textContent (never innerHTML).
"use strict";

const $main = document.getElementById("main");
let features = {}, me = "";

function h(tag, attrs, ...kids) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v == null || v === false) continue;
    if (k.startsWith("on")) el.addEventListener(k.slice(2), v);
    else if (k === "class") el.className = v;
    else el.setAttribute(k, v === true ? "" : v);
  }
  for (const k of kids.flat()) if (k != null && k !== false) el.append(k instanceof Node ? k : String(k));
  return el;
}
const short = (s, n = 10) => (s || "").replace(/^sha256:/, "").slice(0, n);
const when = (t) => (t ? new Date(t).toLocaleString() : "");
const chip = (s) => h("span", { class: "chip " + s }, (s || "").replace(/_/g, " "));

async function api(path, opts = {}) {
  const init = { headers: {}, ...opts };
  if (opts.body !== undefined) {
    init.body = JSON.stringify(opts.body);
    init.headers["Content-Type"] = "application/json";
  }
  if (init.method && init.method !== "GET") init.headers["X-Requested-With"] = "oprelease";
  const res = await fetch(path, init);
  if (res.status === 401) { location.href = "/auth/login"; throw new Error("sign in"); }
  const data = res.status === 204 ? null : await res.json();
  if (!res.ok) throw new Error((data && data.error) || res.statusText);
  return data;
}
function toast(msg) {
  const t = document.getElementById("toast");
  t.textContent = msg; t.style.display = "block";
  clearTimeout(toast.t); toast.t = setTimeout(() => (t.style.display = "none"), 3500);
}
function page(title, sub, ...body) { $main.replaceChildren(h("h1", {}, title), h("p", { class: "sub" }, sub), ...body); }

// ---------- Environments ----------
async function viewEnvironments() {
  if (!features.lifecycles) return page("Environments", "Lifecycles are not enabled on this server (set OPRELEASE_LIFECYCLE_FILE).");
  const [cfg, ov] = await Promise.all([api("/api/environments"), api("/api/overview")]);
  const envInfo = Object.fromEntries(cfg.environments.map((e) => [e.name, e]));
  const lifecycles = h("div", { class: "card" }, h("b", {}, "Lifecycles"),
    ...cfg.lifecycles.map((l) => h("div", { class: "small", style: "margin-top:6px" },
      h("b", {}, l.name), cfg.default === l.name ? " (default): " : ": ",
      l.phases.map((p) => `${p}${envInfo[p].approvals ? ` [${envInfo[p].approvals} approval${envInfo[p].approvals > 1 ? "s" : ""}]` : " [auto]"}`).join("  →  "))));
  if (!ov.length) return page("Environments", "What is live where. Push to a release branch to create the first release.", lifecycles,
    h("div", { class: "card empty" }, "No releases yet."));
  const cards = ov.map((repo) => h("div", { class: "card" },
    h("div", { class: "row" }, h("b", { class: "grow" }, repo.repo), h("span", { class: "mute small" }, "lifecycle " + repo.lifecycle)),
    h("div", { class: "lane" }, repo.environments.map((es, i) => envCard(repo, es, repo.environments[i + 1], envInfo)))));
  page("Environments", "What is live where. The same release, with the same verified configuration, moves left to right.", ...cards, lifecycles);
}

function envCard(repo, es, next, envInfo) {
  const cur = es.current, lat = es.latest, info = envInfo[es.environment] || {};
  const box = h("div", { class: "env" }, h("h3", {}, es.environment,
    h("span", { class: "mute", style: "text-transform:none;letter-spacing:0;font-weight:400" }, info.approvals ? `  · ${info.approvals} approval${info.approvals > 1 ? "s" : ""}` : "  · auto")));
  if (!cur && !lat) { box.append(h("div", { class: "mute small" }, "Nothing deployed")); return box; }
  if (cur) box.append(h("div", {}, h("a", { href: "#/releases/" + cur.releaseId, class: "mono" }, short(cur.commit, 8)), " ", chip("succeeded")),
    h("div", { class: "small mute" }, cur.releaseId + " · " + when(cur.updatedAt)));
  if (lat && (!cur || lat.id !== cur.id)) box.append(h("div", { class: "small", style: "margin-top:6px" }, "Latest: ",
    h("a", { href: "#/releases/" + lat.releaseId, class: "mono" }, short(lat.commit, 8)), " ", chip(lat.status),
    lat.status === "awaiting_approval" ? h("span", { class: "mute" }, ` ${lat.approvers.length}/${lat.requiredApprovals}`) : null));
  if (cur && next && !(next.latest && next.latest.releaseId === cur.releaseId && next.latest.status !== "failed" && next.latest.status !== "rejected")) {
    box.append(h("div", { style: "margin-top:8px" }, h("button", { class: "primary", onclick: () => promote(cur.releaseId, next.environment) },
      "Promote to " + next.environment)));
  }
  return box;
}

async function promote(releaseId, env) {
  try {
    const d = await api(`/api/releases/${releaseId}/promote`, { method: "POST", body: { environment: env } });
    toast(d.status === "awaiting_approval" ? `Promotion to ${env} is waiting for ${d.requiredApprovals} approval(s)` : `Deploying to ${env}`);
    route();
  } catch (e) { toast(e.message); }
}

// ---------- Approvals ----------
async function viewApprovals() {
  if (!features.lifecycles) return page("Approvals", "Lifecycles are not enabled on this server.");
  const items = await api("/api/approvals");
  setBadge(items.filter((i) => i.canDecide).length);
  if (!items.length) return page("Approvals", "Deployments waiting for your signed decision.", h("div", { class: "card empty" }, "Inbox zero. Nothing is waiting for approval."));
  page("Approvals", "Each decision is signed (DSSE, Ed25519), bound to this release's commit and configuration digest, and written to the audit trail.",
    ...items.map(approvalCard));
}

function approvalCard(it) {
  const d = it.deployment, r = it.release;
  const comment = h("input", { placeholder: "Comment (optional)", class: "grow", maxlength: "2000" });
  const decide = async (decision) => {
    try { await api(`/api/deployments/${d.id}/decision`, { method: "POST", body: { decision, comment: comment.value } });
      toast(decision === "approve" ? "Approved and signed" : "Rejected and signed"); route(); } catch (e) { toast(e.message); }
  };
  return h("div", { class: "card" },
    h("div", { class: "row" }, h("b", { class: "grow" }, `${r.repo} → ${d.environment}`), chip(d.status)),
    h("div", { class: "small", style: "margin:6px 0 10px" },
      "Release ", h("a", { href: "#/releases/" + r.id }, r.id), " · commit ", h("code", {}, short(r.commit, 12)), " · pushed by ", h("b", {}, r.pusher),
      " · requested by ", h("b", {}, d.requestedBy), " · ", when(d.requestedAt)),
    r.configDigest ? h("div", { class: "small mute" }, "Configuration digest ", h("code", {}, short(r.configDigest, 16)), " (verified upstream)") : null,
    h("div", { class: "small", style: "margin:8px 0" }, `${d.approvers.length} of ${d.requiredApprovals} approvals`,
      d.approvers.length ? ": " + d.approvers.join(", ") : ""),
    it.canDecide
      ? h("div", { class: "row" }, comment, h("button", { class: "danger", onclick: () => decide("reject") }, "Reject"),
          h("button", { class: "primary", onclick: () => decide("approve") }, "Approve"))
      : h("div", { class: "small mute" }, "You cannot decide: " + it.why));
}

// ---------- Releases ----------
async function viewReleases() {
  if (!features.lifecycles) return page("Releases", "Lifecycles are not enabled on this server.");
  const rels = await api("/api/releases");
  const rows = rels.map((r) => h("tr", {}, h("td", {}, h("a", { href: "#/releases/" + r.id }, r.id)), h("td", {}, r.repo),
    h("td", {}, h("code", {}, short(r.commit, 10))), h("td", {}, r.branch), h("td", {}, r.pusher), h("td", { class: "small" }, when(r.createdAt))));
  page("Releases", "Every pushed commit becomes one immutable release that moves through its lifecycle.",
    h("div", { class: "card" }, rels.length ? h("table", {}, h("tr", {}, ...["Release", "Repository", "Commit", "Branch", "Pushed by", "Created"].map((t) => h("th", {}, t))), ...rows)
      : h("div", { class: "empty" }, "No releases yet.")));
}

async function viewRelease(id) {
  const { release: r, deployments } = await api("/api/releases/" + id);
  const byEnv = Object.fromEntries(r.phases.map((p) => [p, deployments.filter((d) => d.environment === p)]));
  const sections = await Promise.all(r.phases.map(async (env) => {
    const ds = byEnv[env];
    const box = h("div", { class: "card" }, h("div", { class: "row" }, h("b", { class: "grow" }, env), ds.length ? chip(ds[0].status) : chip("not started")));
    for (const d of ds) {
      box.append(h("div", { class: "small", style: "margin-top:8px" }, h("b", {}, d.id), " requested by ", d.requestedBy, " · ", when(d.requestedAt),
        d.runId ? [" · run ", h("a", { href: "/api/runs/" + d.runId }, d.runId)] : null,
        d.bundleDigest ? [" · bundle ", h("code", {}, short(d.bundleDigest, 12))] : null, d.reason ? h("div", { class: "mute" }, d.reason) : null));
      if (d.approvals.length) {
        const v = await api(`/api/deployments/${d.id}/approvals`);
        box.append(h("div", { class: "small", style: "margin-top:6px" },
          h("span", { class: "chip " + (v.signaturesValid ? "succeeded" : "failed") }, v.signaturesValid ? "signatures verified" : "invalid signature"),
          " ", h("span", { class: v.valid ? "" : "mute" }, `${v.result.approvers.length} of ${d.requiredApprovals} required`),
          ...d.approvals.map((env) => { const st = JSON.parse(atob(env.payload));
            return h("div", { class: "sig" }, h("span", { class: "lock" }, "✓"), h("b", {}, st.approver), chip(st.decision),
              h("span", { class: "mute" }, when(st.at)), st.comment ? h("span", {}, "“" + st.comment + "”") : null,
              h("code", { class: "mute grow", style: "text-align:right" }, "key " + short(env.signatures[0].keyid, 12))); })));
      }
    }
    return box;
  }));
  page("Release " + r.id, `${r.repo} · ${r.branch} · commit ${short(r.commit, 12)} · pushed by ${r.pusher}`,
    h("div", { class: "card small" }, h("div", {}, "Lifecycle ", h("b", {}, r.lifecycle), ": ", r.phases.join(" → ")),
      r.configDigest ? h("div", {}, "Pinned configuration digest ", h("code", {}, r.configDigest)) : h("div", { class: "mute" }, "Configuration is pinned at the first successful deployment."),
      r.configRootHashes ? Object.entries(r.configRootHashes).map(([ws, hh]) => h("div", { class: "mute" }, ws, ": ", h("code", {}, short(hh, 16)))) : null),
    ...sections);
}

// ---------- Repositories ----------
async function viewRepos() {
  if (!features.repos) return page("Repositories", "Built-in repositories are not enabled on this server (set OPRELEASE_REPOS=true).");
  const repos = await api("/api/repos");
  const name = h("input", { placeholder: "repository name", pattern: "[A-Za-z0-9][A-Za-z0-9_.-]*", required: true });
  const create = async (e) => { e.preventDefault();
    try { const r = await api("/api/repos", { method: "POST", body: { Name: name.value } }); location.hash = `#/repos/${r.fullName}`; } catch (err) { toast(err.message); } };
  page("Repositories", "Git repositories hosted by Oprelease. A push to the default branch starts a release, exactly like a GitHub webhook.",
    h("form", { class: "card row", onsubmit: create }, h("b", {}, "New repository"), h("span", { class: "mute" }, me + " /"), name, h("button", { class: "primary" }, "Create")),
    h("div", { class: "card" }, repos.length ? h("table", {}, h("tr", {}, ...["Repository", "Default branch", "Clone URL", ""].map((t) => h("th", {}, t))),
      ...repos.map((r) => h("tr", {}, h("td", {}, h("a", { href: "#/repos/" + r.fullName }, r.fullName)), h("td", {}, r.defaultBranch),
        h("td", {}, h("code", {}, r.cloneUrl)), h("td", {}, r.empty ? chip("empty") : null))))
      : h("div", { class: "empty" }, "No repositories yet.")),
    await tokensCard());
}

async function tokensCard() {
  const toks = await api("/api/tokens");
  const label = h("input", { placeholder: "label, e.g. laptop", maxlength: "100" });
  const out = h("div");
  const issue = async (e) => { e.preventDefault();
    const t = await api("/api/tokens", { method: "POST", body: { Label: label.value } });
    out.replaceChildren(h("div", { class: "secret" }, h("b", {}, "Copy this token now, it is shown once: "), h("code", {}, t.token),
      h("div", { class: "small mute" }, `git clone with username ${me} and this token as the password.`))); };
  const revoke = async (id) => { await api("/api/tokens/" + id, { method: "DELETE" }); route(); };
  return h("div", { class: "card" }, h("b", {}, "Personal access tokens for Git"),
    h("form", { class: "row", style: "margin:8px 0", onsubmit: issue }, label, h("button", {}, "Create token")), out,
    toks.length ? h("table", {}, ...toks.map((t) => h("tr", {}, h("td", {}, t.label || "(no label)"), h("td", { class: "small mute" }, "created " + when(t.createdAt)),
      h("td", { class: "small mute" }, t.lastUsedAt ? "used " + when(t.lastUsedAt) : "never used"), h("td", {}, h("button", { class: "danger", onclick: () => revoke(t.id) }, "Revoke"))))) : null);
}

async function viewRepo(owner, name, rest) {
  const params = new URLSearchParams(rest || "");
  const ref = params.get("ref") || "", path = params.get("path") || "";
  const d = await api(`/api/repos/${owner}/${name}${ref ? "?ref=" + encodeURIComponent(ref) : ""}`);
  const r = d.repo, cur = d.ref;
  const header = h("div", { class: "card" }, h("div", { class: "row" }, h("b", { class: "grow" }, r.fullName),
    h("select", { onchange: (e) => (location.hash = `#/repos/${r.fullName}?ref=${encodeURIComponent(e.target.value)}`) },
      ...(d.branches.length ? d.branches : [{ name: cur }]).map((b) => h("option", { value: b.name, selected: b.name === cur }, b.name)))),
    h("div", { class: "small", style: "margin-top:8px" }, "Clone: ", h("code", {}, r.cloneUrl)));
  if (r.empty) return page(r.fullName, "Empty repository. Push to it to start your first release.", header,
    h("div", { class: "card" }, h("pre", {}, `git remote add oprelease ${r.cloneUrl}\ngit push oprelease ${r.defaultBranch}\n# username: ${me}, password: a personal access token (Repositories page)`)));
  let content;
  if (params.get("file")) {
    const b = await api(`/api/repos/${owner}/${name}/blob?ref=${encodeURIComponent(cur)}&path=${encodeURIComponent(params.get("file"))}`);
    content = h("div", { class: "card" }, h("b", {}, b.path), b.binary ? h("p", { class: "mute" }, "Binary file") : h("pre", {}, b.content));
  } else {
    const tree = await api(`/api/repos/${owner}/${name}/tree?ref=${encodeURIComponent(cur)}&path=${encodeURIComponent(path)}`);
    const link = (p, file) => `#/repos/${r.fullName}?ref=${encodeURIComponent(cur)}&${file ? "file" : "path"}=${encodeURIComponent(p)}`;
    const up = path ? h("tr", {}, h("td", {}, h("a", { href: link(path.split("/").slice(0, -1).join("/")) }, ".."))) : null;
    content = h("div", { class: "card" }, h("b", {}, "/" + path), h("table", {}, up, ...tree.map((e) => {
      const p = path ? path + "/" + e.name : e.name;
      return h("tr", {}, h("td", {}, e.type === "tree" ? "📁 " : "📄 ", h("a", { href: link(p, e.type !== "tree") }, e.name)), h("td", { class: "small mute" }, e.type === "blob" ? e.size + " B" : ""));
    })));
  }
  const commits = h("div", { class: "card" }, h("b", {}, "Commits on " + cur), h("table", {}, ...d.commits.map((c) =>
    h("tr", {}, h("td", {}, h("code", {}, short(c.sha, 8))), h("td", { class: "grow" }, c.subject), h("td", { class: "small mute" }, c.author), h("td", { class: "small mute" }, when(c.date))))));
  page(r.fullName, "Hosted repository", header, content, commits);
}

// ---------- Audit ----------
async function viewAudit() {
  if (!features.lifecycles) return page("Audit trail", "Lifecycles are not enabled on this server.");
  const a = await api("/api/audit");
  const rows = a.entries.slice().reverse().map((e) => h("tr", {}, h("td", { class: "small" }, e.seq), h("td", { class: "small" }, when(e.time)),
    h("td", {}, chip(e.kind.split(".").pop()), " ", h("span", { class: "small" }, e.kind)), h("td", {}, (e.detail || {}).actor),
    h("td", { class: "small" }, Object.entries(e.detail || {}).filter(([k, v]) => k !== "actor" && v).map(([k, v]) => `${k}=${/^sha256:/.test(v) ? short(v, 12) : String(v).slice(0, 60)}`).join("  ")),
    h("td", {}, h("code", { class: "mute" }, short(e.hash, 10)))));
  page("Audit trail", "Append-only and hash-chained: each entry commits to the previous one, so any edit, deletion or reordering is detected.",
    h("div", { class: "card row" }, h("span", { class: "chip " + (a.verified ? "succeeded" : "failed") }, a.verified ? "chain verified" : "chain BROKEN"),
      h("span", { class: "mute" }, `${a.entries.length} entries`), a.error ? h("span", { class: "chip failed" }, a.error) : null),
    h("div", { class: "card" }, h("table", {}, h("tr", {}, ...["#", "Time", "Event", "Actor", "Detail", "Hash"].map((t) => h("th", {}, t))), ...rows)));
}

// ---------- Shell ----------
const routes = [
  ["environments", "Environments", viewEnvironments], ["approvals", "Approvals", viewApprovals], ["releases", "Releases", viewReleases],
  ["repos", "Repositories", viewRepos], ["audit", "Audit", viewAudit],
];
function setBadge(n) { const b = document.getElementById("apprBadge"); if (b) { b.textContent = n; b.style.display = n ? "inline-block" : "none"; } }
function renderNav(cur) {
  document.getElementById("nav").replaceChildren(...routes.map(([k, label]) => h("a", { href: "#/" + k, class: cur === k ? "on" : "" }, label,
    k === "approvals" ? h("span", { class: "badge", id: "apprBadge", style: "display:none" }, "0") : null)),
    h("a", { href: "/" }, "Runs"));
}
async function route() {
  const [path, query] = location.hash.replace(/^#\/?/, "").split("?");
  const parts = path.split("/").filter(Boolean);
  const top = parts[0] || "environments";
  renderNav(top);
  try {
    if (top === "releases" && parts[1]) await viewRelease(parts[1]);
    else if (top === "repos" && parts[2]) await viewRepo(parts[1], parts[2], query);
    else await (routes.find((r) => r[0] === top) || routes[0])[2]();
    if (features.lifecycles && top !== "approvals") api("/api/approvals").then((i) => setBadge(i.filter((x) => x.canDecide).length)).catch(() => {});
  } catch (e) { page("Something went wrong", e.message); }
}
(async () => {
  try { me = (await api("/api/me")).login; features = await api("/api/features"); } catch (e) { return; }
  document.getElementById("who").textContent = me;
  window.addEventListener("hashchange", route);
  route();
})();
