// Oprelease console: environments, approvals, releases, hosted repositories
// and the audit trail. Vanilla JS, no build step; every value from the API is
// inserted with textContent (never innerHTML).
"use strict";

const $main = document.getElementById("main");
let features = {}, me = "", people = { names: {}, customers: [] };
// perms is what the signed-in person's roles allow (GET /api/permissions),
// reloaded on every page so a role change shows at once. The console hides
// what they cannot use; the server checks every action anyway.
let perms = null;
const canRelease = (repo, env, act) => !perms || ((((perms.release || {})[repoName(repo)] || {})[env] || []).includes(act));
const canEngagement = (id, act) => !perms || (((perms.engagements || {})[id] || []).includes(act));
const canCode = (repo) => !perms || (perms.code || {})[repoName(repo)] !== false;
// readOnly marks the page as view-only for this person and says why.
function readOnly(cls, why) {
  $main.classList.add("readonly", cls);
  $main.prepend(h("div", { class: "card small readonlynote" }, "You can view this. ", why));
}
// personName shows a login as the person's name, when the server knows it.
const personName = (l) => (l && people.names && people.names[l]) || l || "";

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
  if (!res.ok) { const e = new Error((data && data.error) || res.statusText); e.status = res.status; throw e; }
  return data;
}
function toast(msg) {
  const t = document.getElementById("toast");
  t.textContent = msg; t.style.display = "block";
  clearTimeout(toast.t); toast.t = setTimeout(() => (t.style.display = "none"), 3500);
}
function page(title, sub, ...body) { $main.replaceChildren(h("h1", {}, title), h("p", { class: "sub" }, sub), ...body.flat().filter((x) => x != null && x !== false)); }

// ---------- Environments ----------
async function viewEnvironments() {
  if (!features.lifecycles) return page("Where things are", "Lifecycles are not enabled on this server (set OPRELEASE_LIFECYCLE_FILE).");
  const [cfg, ov] = await Promise.all([api("/api/environments"), api("/api/overview")]);
  const envInfo = Object.fromEntries(cfg.environments.map((e) => [e.name, e]));
  const lifecycles = h("div", { class: "card" }, h("b", {}, term("Release paths", "lifecycles")),
    ...cfg.lifecycles.map((l) => h("div", { class: "small", style: "margin-top:6px" },
      h("b", {}, l.name), cfg.default === l.name ? " (default): " : ": ",
      l.phases.map((p) => `${p}${envInfo[p].approvals ? ` [${envInfo[p].approvals} approval${envInfo[p].approvals > 1 ? "s" : ""}]` : " [auto]"}`).join("  →  "))));
  if (!ov.length) return page("Where things are", "What is live where. Push to a release branch to create the first release.", lifecycles,
    h("div", { class: "card empty" }, "No releases yet."));
  const cards = ov.map((repo) => h("div", { class: "card" },
    h("div", { class: "row" }, h("b", { class: "grow" }, repoName(repo.repo)), h("span", { class: "mute small" }, "release path ", term(repo.lifecycle, "lifecycle"))),
    h("div", { class: "lane" }, repo.environments.map((es, i) => envCard(repo, es, repo.environments[i + 1], envInfo)))));
  page("Where things are", "What is live where. The same release, with the same verified configuration, moves left to right.", ...cards, lifecycles);
}

function envCard(repo, es, next, envInfo) {
  const cur = es.current, lat = es.latest, info = envInfo[es.environment] || {};
  const box = h("div", { class: "env" }, h("h3", {}, es.environment,
    h("span", { class: "mute", style: "text-transform:none;letter-spacing:0;font-weight:400" }, info.approvals ? `  · ${info.approvals} approval${info.approvals > 1 ? "s" : ""}` : "  · auto")));
  if (!cur && !lat) { box.append(h("div", { class: "mute small" }, "Nothing deployed")); return box; }
  if (cur) box.append(h("div", {}, h("a", { href: "#/releases/" + cur.releaseId, class: "mono" }, short(cur.commit, 8)), " ", chip("succeeded")),
    h("div", { class: "small mute" }, cur.releaseId + " · " + when(cur.updatedAt)),
    (!lat || lat.id === cur.id) && canRelease(repo.repo, es.environment, "release.promote")
      ? h("button", { class: "small", style: "margin-top:6px", title: "Run this release again, for when the environment drifted from it (resources deleted, account reset). Same gates and approvals as before.", onclick: () => redeploy(cur.releaseId, es.environment) }, "Run again") : null);
  if (lat && (!cur || lat.id !== cur.id)) box.append(h("div", { class: "small", style: "margin-top:6px" }, "Latest: ",
    h("a", { href: "#/releases/" + lat.releaseId, class: "mono" }, short(lat.commit, 8)), " ", chip(lat.status),
    lat.status === "awaiting_approval" ? h("span", { class: "mute" }, ` ${lat.approvers.length}/${lat.requiredApprovals}`) : null));
  if (cur && next && !(next.latest && next.latest.releaseId === cur.releaseId && next.latest.status !== "failed" && next.latest.status !== "rejected")) {
    box.append(h("div", { style: "margin-top:8px" }, canRelease(repo.repo, next.environment, "release.promote")
      ? h("button", { class: "primary", onclick: () => promote(cur.releaseId, next.environment) }, "Promote to " + next.environment)
      : h("span", { class: "small mute" }, "Ready for " + next.environment + " (your role cannot promote here)")));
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

async function redeploy(releaseId, env) {
  if (!confirm(`Run ${releaseId} again in ${env}? It goes through the same checks and approvals as before.`)) return;
  try {
    const d = await api(`/api/releases/${releaseId}/redeploy`, { method: "POST", body: { environment: env } });
    toast(d.status === "awaiting_approval" ? `Running again in ${env} once ${d.requiredApprovals} approval(s) are given` : `Running again in ${env}`);
    route();
  } catch (e) { toast(e.message); }
}

// ---------- Approvals ----------
async function viewApprovals() {
  if (!features.lifecycles) return page("Approvals", "Lifecycles are not enabled on this server.");
  const [items, promos] = await Promise.all([api("/api/approvals").then((x) => x || []), api("/api/promotions").then((x) => x || []).catch(() => [])]);
  setBadge(items.filter((i) => i.canDecide).length);
  const waiting = promos.length ? h("div", { class: "card" }, h("b", {}, "Waiting to be promoted"),
    h("div", { class: "small mute", style: "margin:4px 0 8px" }, "These releases passed their last environment and stop until someone promotes them."),
    ...promos.map((p) => h("div", { class: "row", style: "margin-top:6px" },
      h("span", { class: "grow" }, h("a", { href: "#/releases/" + p.release.id }, p.release.id), " · ", repoName(p.release.repo), " · ", p.next.detail),
      canRelease(p.release.repo, p.next.environment, "release.promote")
        ? h("button", { class: "primary", onclick: () => promote(p.release.id, p.next.environment) }, "Promote to " + p.next.environment)
        : h("span", { class: "small mute" }, "your role cannot promote here")))) : null;
  if (!items.length) return page("Approvals", "Deployments waiting for your signed decision.", waiting, h("div", { class: "card empty" }, "Inbox zero. Nothing is waiting for approval."));
  page("Approvals", ["Each decision is ", term("signed and tamper-proof", "DSSE envelope, Ed25519 signature"), ", tied to this release's exact code and ", term("settings fingerprint", "configuration digest"), ", and written to the audit trail."],
    waiting, ...items.map(approvalCard));
}

function approvalCard(it) {
  const d = it.deployment, r = it.release;
  const comment = h("input", { placeholder: "Comment (optional)", class: "grow", maxlength: "2000" });
  const decide = async (decision) => {
    try { await api(`/api/deployments/${d.id}/decision`, { method: "POST", body: { decision, comment: comment.value } });
      toast(decision === "approve" ? "Approved and signed" : "Rejected and signed"); route(); } catch (e) { toast(e.message); }
  };
  return h("div", { class: "card" },
    h("div", { class: "row" }, h("b", { class: "grow" }, `${repoName(r.repo)} → ${d.environment}`), chip(d.status)),
    h("div", { class: "small", style: "margin:6px 0 10px" },
      "Release ", h("a", { href: "#/releases/" + r.id }, r.id), " · commit ", h("code", {}, short(r.commit, 12)), " · pushed by ", h("b", {}, r.pusher),
      " · requested by ", h("b", {}, d.requestedBy), " · ", when(d.requestedAt)),
    r.configDigest ? h("div", { class: "small mute" }, term("Settings fingerprint", "configuration digest"), " ", h("code", {}, short(r.configDigest, 16)), " (checked before this step)") : null,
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
  const rows = rels.map((r) => h("tr", {}, h("td", {}, h("a", { href: "#/releases/" + r.id }, r.id)), h("td", {}, repoName(r.repo)),
    h("td", {}, h("code", {}, short(r.commit, 10))), h("td", {}, r.branch), h("td", {}, r.pusher), h("td", { class: "small" }, when(r.createdAt))));
  page("Releases", ["Every pushed commit becomes one release that cannot be changed and moves along its ", term("release path", "lifecycle"), "."],
    h("div", { class: "card" }, rels.length ? h("table", {}, h("tr", {}, ...["Release", "Repository", "Commit", "Branch", "Pushed by", "Created"].map((t) => h("th", {}, t))), ...rows)
      : h("div", { class: "empty" }, "No releases yet.")));
}

async function viewRelease(id) {
  const { release: r, deployments, next } = await api("/api/releases/" + id);
  const byEnv = Object.fromEntries(r.phases.map((p) => [p, deployments.filter((d) => d.environment === p)]));
  const sections = await Promise.all(r.phases.map(async (env) => {
    const ds = byEnv[env];
    const box = h("div", { class: "card" }, h("div", { class: "row" }, h("b", { class: "grow" }, env), ds.length ? chip(ds[0].status) : chip("not started")));
    for (const d of ds) {
      box.append(h("div", { class: "small", style: "margin-top:8px" }, h("b", {}, d.id), " requested by ", d.requestedBy, " · ", when(d.requestedAt),
        d.runId ? [" · run ", h("a", { href: "/api/runs/" + d.runId }, d.runId)] : null,
        d.bundleDigest ? [" · ", term("signed bundle", "release bundle digest"), " ", h("code", {}, short(d.bundleDigest, 12))] : null, d.reason ? h("div", { class: "mute" }, d.reason) : null));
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
  page("Release " + r.id, `${repoName(r.repo)} · ${r.branch} · commit ${short(r.commit, 12)} · pushed by ${r.pusher}`,
    next ? h("div", { class: "card" }, h("b", {}, "Next: "), next.detail,
      next.waiting === "promotion" && canRelease(r.repo, next.environment, "release.promote")
        ? h("button", { class: "primary", style: "margin-left:12px", onclick: () => promote(r.id, next.environment) }, "Promote to " + next.environment) : null) : null,
    h("div", { class: "card small" }, h("div", {}, term("Release path", "lifecycle"), " ", h("b", {}, r.lifecycle), ": ", r.phases.join(" → ")),
      r.configDigest ? h("div", {}, term("Settings fingerprint", "pinned configuration digest"), " ", h("code", {}, r.configDigest)) : h("div", { class: "mute" }, "The settings are fixed at the first successful deployment."),
      r.configRootHashes ? Object.entries(r.configRootHashes).map(([ws, hh]) => h("div", { class: "mute" }, ws, ": ", h("code", {}, short(hh, 16)))) : null),
    ...sections);
}

// ---------- Repositories ----------
async function viewRepos() {
  if (!features.repos) return page("Repositories", "Built-in repositories are not enabled on this server (set OPRELEASE_REPOS=true).");
  const repos = await api("/api/repos");
  const name = h("input", { placeholder: "repository name", pattern: "[A-Za-z0-9][A-Za-z0-9_.\\-]*", maxlength: "100", required: true, title: "Letters, digits, -, _ and ." });
  const create = async (e) => { e.preventDefault();
    if (repos.some((r) => r.fullName === `${me}/${name.value}`)) return toast(`${me}/${name.value} already exists`);
    try { const r = await api("/api/repos", { method: "POST", body: { Name: name.value } }); location.hash = `#/repos/${r.fullName}`; } catch (err) { toast(err.message); } };
  page("Repositories", "Git repositories hosted by Ops-release.ai. A push to the default branch starts a release, exactly like a GitHub webhook.",
    !perms || perms.createRepo ? h("form", { class: "card row", onsubmit: create }, h("b", {}, "New repository"), h("span", { class: "mute" }, me + " /"), name, h("button", { class: "primary" }, "Create")) : null,
    h("div", { class: "card" }, repos.length ? h("table", {}, h("tr", {}, ...["Repository", "Default branch", "Clone URL", ""].map((t) => h("th", {}, t))),
      ...repos.map((r) => h("tr", {}, h("td", {}, h("a", { href: "#/repos/" + r.fullName }, r.fullName)), h("td", {}, r.defaultBranch),
        h("td", {}, h("code", {}, r.cloneUrl)), h("td", {}, r.empty ? chip("empty") : null))))
      : h("div", { class: "empty" }, "No repositories yet.")),
    !perms || perms.tokens ? await tokensCard() : null);
}

async function tokensCard() {
  const toks = await api("/api/tokens");
  const label = h("input", { placeholder: "label, e.g. laptop", maxlength: "100" });
  const out = h("div");
  const issue = async (e) => { e.preventDefault();
    const t = await api("/api/tokens", { method: "POST", body: { Label: label.value } });
    out.replaceChildren(h("div", { class: "secret" }, h("b", {}, "Copy this token now, it is shown once: "), h("code", {}, t.token),
      h("div", { class: "small mute" }, `Use it as the password for git clone (username ${me}), or sign in the command line: opsrelease login --server ${location.origin} --token <token>`))); };
  const revoke = async (id) => { await api("/api/tokens/" + id, { method: "DELETE" }); route(); };
  return h("div", { class: "card" }, h("b", {}, "Personal access tokens for Git and the command line"),
    h("form", { class: "row", style: "margin:8px 0", onsubmit: issue }, label, h("button", {}, "Create token")), out,
    toks.length ? h("table", {}, ...toks.map((t) => h("tr", {}, h("td", {}, t.label || "(no label)"), h("td", { class: "small mute" }, "created " + when(t.createdAt)),
      h("td", { class: "small mute" }, t.lastUsedAt ? "used " + when(t.lastUsedAt) : "never used"), h("td", {}, h("button", { class: "danger", onclick: () => revoke(t.id) }, "Revoke"))))) : null);
}

// ---------- Audit ----------
async function viewAudit() {
  const a = await api("/api/audit");
  const words = { "engagement.created": "Engagement created", "engagement.updated": "Engagement changed", "engagement.stage_changed": "Stage changed",
    "engagement.sponsors_changed": "Customer sponsors changed", "document.uploaded": "Document uploaded", "requirement.added": "Requirement added",
    "requirement.updated": "Requirement changed", "requirement.signoff": "Customer sign-off", "deliverable.drafted": "Draft made",
    "deliverable.signoff": "Draft signed off", "deliverable.applied": "Draft committed", "signoff.requested": "Sign-off requested", "deck.generated": "Presentation made", "engagement.logo_set": "Logo set", "scope.signoff": "Scope agreement", "deliverable.merged": "Draft merged", "engagement.template_set": "Template set", "engagement.brand_set": "Customer look set" };
  const table = (t, title, intro) => {
    const rows = (t.entries || []).slice().reverse().map((e) => h("tr", {}, h("td", { class: "small" }, e.seq), h("td", { class: "small" }, when(e.time)),
      h("td", {}, words[e.kind] || e.kind), h("td", {}, personName((e.detail || {}).actor)),
      h("td", { class: "small" }, Object.entries(e.detail || {}).filter(([k, v]) => k !== "actor" && v).map(([k, v]) => `${k}=${/^sha256:/.test(v) ? short(v, 12) : String(v).slice(0, 60)}`).join("  ")),
      h("td", {}, h("code", { class: "mute" }, short(e.hash, 10)))));
    return [h("h2", {}, title), h("p", { class: "sub" }, intro),
      h("div", { class: "card row" }, h("span", { class: "chip " + (t.verified ? "succeeded" : "failed") }, t.verified ? "chain verified" : "chain BROKEN"),
        h("span", { class: "mute" }, nItems((t.entries || []).length, "entry", "entries")), t.error ? h("span", { class: "chip failed" }, t.error) : null),
      rows.length ? h("div", { class: "card tablewrap" }, h("table", {}, h("tr", {}, ...["#", "Time", "What happened", "Who", "Detail", "Seal"].map((x) => h("th", {}, x))), ...rows))
        : h("div", { class: "card empty" }, "Nothing recorded yet.")];
  };
  page("Audit trail", ["Entries are only ever added, and each one is ", term("sealed to the one before", "append-only, hash-chained journal"), ", so any edit, deletion or reordering is detected."],
    a.engagements ? table(a.engagements, "Engagements", "Scope, documents, drafts, presentations and every customer sign-off.") : null,
    a.releases ? table(a.releases, "Releases and deployments", "Every release, approval and deployment.") : null);
}

// ---------- Shell ----------
// Navigation follows a Forward Deployed Engineer's day.
const routes = [
  ["home", "Home", () => viewHome()], ["dashboard", "Dashboard", () => viewDashboard()], ["engagements", "Engagements", () => viewEngagements("")],
  ["environments", "Where things are", viewEnvironments], ["approvals", "Approvals", viewApprovals], ["releases", "Releases", viewReleases], ["runs", "Pipelines", () => viewPipelines()],
  ["repos", "Repositories", viewRepos], ["modules", "Modules", () => viewModules("")], ["explorer", "Data explorer", () => viewExplorer("")], ["audit", "Audit trail", viewAudit],
  ["databases", "Databases", () => viewDatabases([])], ["datadash", "Dashboards", () => viewDataDash("")],
];
// The menu has seven sections; a section with several pages shows them as
// tabs at the top of each page.
const SECTIONS = [
  ["Home", ["home"]], ["Engagements", ["engagements", "dashboard"]], ["Code", ["repos", "modules"]],
  ["Releases", ["environments", "releases", "runs"]], ["Approvals", ["approvals"]], ["Data", ["databases", "datadash"]], ["Admin", ["settings", "teams", "audit", "explorer"]],
];
const pageOK = (k) => routes.some((r) => r[0] === k) && (features.engagements || !["home", "dashboard", "engagements"].includes(k)) && (!features.customer || CUSTOMER_PAGES.includes(k)) && (k !== "teams" || features.rbac) && (!["databases", "datadash"].includes(k) || features.connections);
const sectionOf = (k) => SECTIONS.find(([, pages]) => pages.includes(k));
const routeLabel = (k) => (routes.find((r) => r[0] === k) || [k, k])[1];
// Built-in repositories are stored as hosted:owner/name; people see owner/name.
const repoName = (s) => String(s || "").replace(/^hosted:/, "");
// A plain word, with the technical term on hover for engineers and auditors.
const term = (plain, tech) => h("span", { class: "term", title: tech, tabindex: "0" }, plain);
function setBadge(n) { const b = document.getElementById("apprBadge"); if (b) { b.textContent = n; b.style.display = n ? "inline-block" : "none"; } }
function renderNav(cur) {
  const here = sectionOf(cur);
  document.getElementById("nav").replaceChildren(...SECTIONS.map(([label, pages]) => {
    const ok = pages.filter(pageOK);
    if (!ok.length) return "";
    // A section with one page left for this account is named after that page.
    const name = ok.length === 1 && pages.length > 1 ? routeLabel(ok[0]) : label;
    return h("a", { href: "#/" + ok[0], class: here && here[0] === label ? "on" : "" }, name,
      label === "Approvals" ? h("span", { class: "badge", id: "apprBadge", style: "display:none" }, "0") : null);
  }), h("a", { href: "#", class: "navsignout", onclick: (ev) => { ev.preventDefault(); signOut(); } }, `Sign out (${me})`));
}
// subTabs: the other pages of the current section.
function subTabs(cur) {
  const sec = sectionOf(cur);
  const ok = sec ? sec[1].filter(pageOK) : [];
  if (ok.length < 2) return null;
  return h("div", { class: "etabs subtabs" }, ...ok.map((k) => h("a", { href: "#/" + k, class: k === cur ? "on" : "" }, routeLabel(k))));
}
// Customer accounts see their engagements and what waits for their sign-off.
const CUSTOMER_PAGES = ["home", "engagements", "approvals", "audit"];
async function signOut() {
  try { await fetch("/auth/logout", { method: "POST" }); } finally { location.href = "/"; }
}
async function route() {
  const [path, query] = location.hash.replace(/^#\/?/, "").split("?");
  const parts = path.split("/").filter(Boolean);
  const top = parts[0] || (features.engagements ? "home" : "environments");
  renderNav(top);
  document.querySelector("header").classList.remove("open");
  $main.className = "";
  perms = await api("/api/permissions").catch(() => null);
  // The corner assistant shows only to people who may ask it somewhere.
  const fab = document.querySelector(".chatfab");
  if (fab && perms) fab.style.display = !Object.values(perms.engagements || {}).some((a) => a.includes("assistant.ask")) && Object.keys(perms.engagements || {}).length > 0 ? "none" : "";
  try {
    if (features.customer && sectionOf(top) && !CUSTOMER_PAGES.includes(top) && !(top === "releases" && parts[1]))
      return page("This page is for the delivery team", "Your account can see your engagements, what waits for your sign-off and the audit trail.", h("a", { class: "btn", href: "#/home" }, "Go to Home"));
    if (top === "releases" && parts[1]) await viewRelease(parts[1]);
    else if (top === "runs" && parts[1]) await viewRun(parts[1]);
    else if (top === "engagements" && parts[1]) await viewEngagement(decodeURIComponent(parts[1]), parts[2]);
    else if (top === "engagements") await viewEngagements(query);
    else if (top === "repos" && parts[2]) await viewCode(parts[1], parts[2], query);
    else if (top === "teams" && parts[1]) await viewTeams(decodeURIComponent(parts[1]));
    else if (top === "explorer") await viewExplorer(query);
    else if (top === "databases") await viewDatabases(parts.slice(1));
    else if (top === "datadash") await viewDataDash(query);
    else if (top === "modules") await viewModules(query);
    else if (routes.some((r) => r[0] === top)) await routes.find((r) => r[0] === top)[2]();
    else page("Page not found", "There is no page at this address. Use the menu above, or go back to the start.", h("a", { class: "btn", href: "#/" }, "Go to the start"));
    const tabs = parts.length === 1 && subTabs(top);
    if (tabs) $main.prepend(tabs);
    if (features.lifecycles && top !== "approvals") api("/api/approvals").then((i) => setBadge((i || []).filter((x) => x.canDecide).length)).catch(() => {});
  } catch (e) {
    if (e.status === 403) page("Not open to your account", e.message + ". Ask the person who runs this engagement if you need it.", h("a", { class: "btn", href: "#/home" }, "Go to Home"));
    else if (e.status === 404) page("Not found", e.message, h("a", { class: "btn", href: "#/home" }, "Go to Home"));
    else page("Something went wrong", e.message);
  }
}
(async () => {
  try { me = (await api("/api/me")).login; features = await api("/api/features"); } catch (e) { return; }
  people = await api("/api/people").catch(() => people);
  document.getElementById("who").replaceChildren(personName(me), " ", h("button", { class: "signout", type: "button", onclick: signOut }, "Sign out"));
  // Narrow screens: the menu opens from a button instead of scrolling out of sight.
  const head = document.querySelector("header");
  head.insertBefore(h("button", { class: "menubtn", type: "button", "aria-label": "Menu", "aria-controls": "nav",
    onclick: (ev) => { const open = head.classList.toggle("open"); ev.currentTarget.setAttribute("aria-expanded", String(open)); } }, "☰ Menu"), document.getElementById("nav"));
  if (features.assistant && features.engagements) mountChat();
  window.addEventListener("hashchange", route);
  route();
})();
