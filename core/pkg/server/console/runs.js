// Pipelines: the two CI/CD pipelines (infrastructure and application), each
// run's stages, and the Terraform state lock or deploy lock it held.
// h(), api(), page(), chip(), when(), short(), term() and repoName() come from app.js.
"use strict";

const PIPELINE_KINDS = {
  infra: { title: "Infrastructure CI/CD", what: "Terraform: plan, signed policy and cost checks, approvals, then apply under the state lock.",
    lock: "Terraform state lock",
    stages: [
      ["checkout", "Checkout", ["checkout"]], ["checks", "Checks", ["check", "module.vendored"]], ["plan", "Plan", ["terraform.init", "terraform.plan"]],
      ["gates", "Policy and cost (signed)", ["cost.estimated", "bundle.sealed"]], ["approvals", "Approvals", ["release.config", "approvals", "preflight"]],
      ["lock", "State lock", []], ["apply", "Apply", ["terraform.apply", "lock.recovered"]], ["verify", "Verify", ["verify.started", "verify.healthy", "verify.unhealthy"]],
    ] },
  app: { title: "Application CI/CD", what: "Code: build and test, a signed package fingerprint, approvals, then deploy under the deploy lock.",
    lock: "Deploy lock",
    stages: [
      ["checkout", "Checkout", ["checkout"]], ["build", "Build and test", ["build", "package.reused"]], ["package", "Package (signed)", ["package.sealed", "package.reused", "build.attested"]],
      ["approvals", "Approvals", ["release.config", "approvals"]], ["lock", "Deploy lock", []], ["deploy", "Deploy", ["deploy.started", "deploy.succeeded", "deploy.failed"]],
      ["verify", "Verify", ["verify.started", "verify.healthy", "verify.unhealthy"]],
    ] },
};
const runNo = (id) => "#" + parseInt(String(id).split("-").pop(), 10);
const kindOf = (r) => (r.kind === "app" ? "app" : "infra");
const finished = (r) => !["queued", "running"].includes(r.status);

// Plain words for each lock event.
const LOCK_WORDS = {
  "lease.acquired": "Lock taken", "recovery.lease_takeover": "Took over an expired lock", "recovery.force_unlock": "Cleared a stale Terraform lock",
  "apply.started": "Terraform apply started", "apply.succeeded": "Apply succeeded", "apply.failed": "Apply failed",
  "apply.interrupted": "Apply interrupted", "apply.skipped": "Already applied, skipped",
  "deploy.started": "Deploy started", "deploy.succeeded": "Deploy succeeded", "deploy.failed": "Deploy failed",
  "rollback.started": "Rolling back, still holding the lock", "rollback.succeeded": "Rolled back to the last good release", "rollback.failed": "Rollback failed",
  "lease.released": "Lock released",
};
const lockTone = (k, d) => (d && d.phase === "rollback" && k !== "lease.released" ? "warn" : null) || (/failed|interrupted/.test(k) ? "fail" : k === "lease.released" ? "free" : /takeover|force_unlock|rollback/.test(k) ? "warn" : "ok");
const lockName = (key) => String(key || "").replace(/^tfstate\//, "").replace(/^deploy\//, "").replace(/hosted:/g, "");
const secsLeft = (t, now) => Math.max(0, Math.round((new Date(t) - now) / 1000));

// stageStates works out each stage from the run's steps and lock events.
function stageStates(r) {
  const k = PIPELINE_KINDS[kindOf(r)];
  const steps = r.steps || [], locks = r.locks || [];
  const out = k.stages.map(([id, title, names]) => {
    const mine = steps.filter((s) => names.includes(s.name));
    let st = mine.some((s) => s.status === "fail") ? "fail" : mine.length ? "ok" : "todo";
    let note = mine.length ? String(mine[mine.length - 1].detail || "").replace(/hosted:/g, "") : "";
    if (id === "approvals" && /^0 signed/.test(note)) note = "none needed in " + (r.environment || "this environment");
    if (id === "approvals" && /^\d+ signed approval/.test(note)) note = note.replace(/ verified: \[(.*)\]/, ": $1");
    if (id === "lock") {
      const taken = locks.find((l) => l.kind === "lease.acquired");
      const freed = [...locks].reverse().find((l) => l.kind === "lease.released");
      const last = locks[locks.length - 1];
      if (taken && last && last.kind !== "lease.released") { st = "run"; note = "held · token " + taken.token; }
      else if (taken) { st = locks.some((l) => /failed/.test(l.kind)) ? "warn" : "ok"; note = "taken and released" + (freed ? " " + new Date(freed.time).toLocaleTimeString() : ""); }
    }
    if (id === "approvals" && !mine.length && finished(r) && !r.deploymentId) note = "no approvals needed";
    if (id === "build" && steps.some((s) => s.name === "package.reused")) note = "not rebuilt: the package tested upstream";
    return { id, title, st, note };
  });
  // The first unfinished stage of a running run is in progress.
  if (!finished(r)) { const i = out.findIndex((s) => s.st === "todo"); if (i >= 0 && !out.some((s) => s.st === "run")) out[i].st = "run"; }
  else out.forEach((s) => { if (s.st === "todo") s.st = "skip"; });
  return out;
}

function stageStrip(r) {
  const icon = { ok: "✓", fail: "✗", run: "●", warn: "!", todo: "○", skip: "–" };
  const end = r.status === "succeeded" ? ["ok", "Known-good", "verified healthy"] : r.status === "rolled_back" ? ["warn", "Rolled back", "last good release restored"]
    : finished(r) ? ["fail", r.status.replace(/_/g, " "), ""] : ["todo", "Known-good", ""];
  return h("div", { class: "pstrip" }, ...stageStates(r).map((s) => h("div", { class: "pst " + s.st, title: s.note },
    h("span", { class: "pi" }, icon[s.st]), h("b", {}, s.title), s.note ? h("span", { class: "pn" }, s.note) : null)),
  h("div", { class: "pst end " + end[0] }, h("span", { class: "pi" }, icon[end[0]]), h("b", {}, end[1]), end[2] ? h("span", { class: "pn" }, end[2]) : null));
}

// lockCard: the live state of the run's lock and every event, in order.
function lockCard(r, live) {
  const k = PIPELINE_KINDS[kindOf(r)], locks = r.locks || [], now = new Date(live.now || Date.now());
  const keys = [...new Set(locks.map((l) => l.resource))];
  const held = (live.locks || []).filter((l) => keys.includes(l.key));
  const head = held.length
    ? held.map((l) => h("div", { class: "lockline " + (l.state === "held" ? "held" : "expired") }, h("span", { class: "lk" }, "🔒"),
        h("b", {}, lockName(l.key)), l.state === "held"
          ? [" held by ", h("code", {}, l.holder), ` · token ${l.token} · renews every few seconds, expires in ${secsLeft(l.expiresAt, now)} s if the runner stops`]
          : [" expired: its runner stopped. The next run takes it over and clears the stale Terraform lock."]))
    : locks.length ? [h("div", { class: "lockline free" }, h("span", { class: "lk" }, "🔓"), h("b", {}, "Released. "),
        locks.some((l) => /failed|rollback/.test(l.kind)) || /rolled_back|failed/.test(r.status) ? "The run failed or rolled back, and the lock was still released, as on every path." : "Released as soon as the work was done.")]
      : [h("div", { class: "mute small" }, finished(r) ? "This run never reached the lock." : "Not taken yet: the lock is taken right before " + (kindOf(r) === "app" ? "the deploy." : "the apply."))];
  const rows = locks.map((l) => h("tr", { class: "lev " + lockTone(l.kind, l.detail) }, h("td", { class: "small mute nw" }, new Date(l.time).toLocaleTimeString()),
    h("td", {}, l.detail && l.detail.phase === "rollback" ? h("b", {}, "Rollback: ") : null, LOCK_WORDS[l.kind] || l.kind, l.detail && l.detail.previousHolder ? h("span", { class: "mute small" }, " from " + l.detail.previousHolder) : null,
      l.detail && l.detail.lockId ? h("span", { class: "mute small" }, " " + l.detail.lockId) : null),
    h("td", { class: "small mono" }, lockName(l.resource)), h("td", { class: "small" }, l.token ? "token " + l.token : ""),
    h("td", { class: "small mute" }, l.kind === "lease.acquired" && l.expiresAt ? "lease " + (l.detail && l.detail.ttl || "") : "")));
  return h("div", { class: "card lockcard" }, h("div", { class: "row" }, h("b", { class: "grow" }, k.lock),
    h("span", { class: "small mute" }, term("one runner at a time", "fenced lease with a monotonic token; Terraform's own DynamoDB lock is cleared only by the lease holder"))),
  ...head, rows.length ? h("table", { class: "locktable" }, h("tr", {}, ...["Time", "Event", "Lock", "Fencing", ""].map((t) => h("th", {}, t))), ...rows) : null);
}

function runDetails(r) {
  if (kindOf(r) === "app") {
    const p = r.package || {};
    return h("div", { class: "card" }, h("b", {}, "Build and package"),
      p.steps && p.steps.length ? h("table", {}, h("tr", {}, ...["Step", "Result", "Time", "Output"].map((t) => h("th", {}, t))),
        ...p.steps.map((s) => h("tr", {}, h("td", {}, s.name), h("td", {}, chip(s.status === "ok" ? "succeeded" : "failed")), h("td", { class: "small" }, s.seconds + " s"),
          h("td", { class: "small mono mute" }, s.output || "")))) : null,
      p.digest ? h("div", { class: "small", style: "margin-top:8px" }, "Package ", h("code", {}, short(p.digest, 16)), ` · ${p.files} files, ${p.bytes} bytes`,
        p.reused ? " · built and tested upstream, not rebuilt" : "") : null,
      r.bundleDigest ? h("div", { class: "small" }, term("Signed build attestation", "DSSE envelope, in-toto statement"), " ", h("code", {}, short(r.bundleDigest, 16))) : null);
  }
  const pol = r.policies || [];
  return h("div", { class: "card" }, h("b", {}, "Plan, policy and cost"),
    pol.length ? h("div", { class: "small", style: "margin:6px 0" }, ...pol.map((p) => h("span", { class: "chip " + (p.decision === "allow" ? "succeeded" : "failed"), style: "margin:0 6px 4px 0" }, p.id))) : null,
    r.cost ? h("div", { class: "small" }, `Monthly cost ${fmtMoney(r.cost.monthlyBefore)} → ${fmtMoney(r.cost.monthlyAfter)}`) : null,
    (r.applies || []).map((a) => h("div", { class: "small" }, "Apply ", h("code", {}, lockName(a.workspace)), " ", chip(a.status === "applied" ? "succeeded" : a.status), a.error ? h("span", { class: "mute" }, " " + a.error) : null)),
    r.bundleDigest ? h("div", { class: "small" }, term("Sealed release bundle", "signed policy attestations"), " ", h("code", {}, short(r.bundleDigest, 16))) : null);
}

let pipeTimer = null;
function refreshWhile(hash, fn, ms) {
  clearTimeout(pipeTimer);
  pipeTimer = setTimeout(() => { if (location.hash === hash) fn().catch(() => {}); }, ms);
}

async function viewPipelines() {
  const hash = location.hash;
  const [runs, live] = await Promise.all([api("/api/runs").then((x) => x || []), api("/api/pipeline/locks").catch(() => ({ locks: [] }))]);
  const real = runs.filter((r) => r.kind || !["ignored", "awaiting_approval"].includes(r.status));
  const now = new Date(live.now || Date.now());
  const lockNow = h("div", { class: "card" }, h("b", {}, "Locks held right now"),
    live.locks.length ? live.locks.map((l) => h("div", { class: "lockline " + (l.state === "held" ? "held" : "expired") }, h("span", { class: "lk" }, "🔒"),
      h("b", {}, lockName(l.key)), " ", h("span", { class: "small mute" }, l.key.startsWith("tfstate/") ? "Terraform state" : "deploy"),
      l.state === "held" ? ` · held by ${l.holder} · token ${l.token} · ${secsLeft(l.expiresAt, now)} s left` : " · expired, the next run takes it over"))
      : h("div", { class: "lockline free" }, h("span", { class: "lk" }, "🔓"), "No lock is held. Every apply and deploy released its lock."));
  const section = (kind) => {
    const k = PIPELINE_KINDS[kind], mine = real.filter((r) => kindOf(r) === kind);
    return h("div", { class: "card" }, h("div", { class: "row" }, h("b", { class: "grow" }, k.title), h("span", { class: "small mute" }, kind === "app" ? "kind: app" : "kind: infra")),
      h("p", { class: "small mute", style: "margin:4px 0 8px" }, k.what),
      h("div", { class: "stagepath" }, ...k.stages.map((s) => h("span", {}, s[1])), h("span", {}, "Known-good, or roll back")),
      mine.length ? h("table", { style: "margin-top:10px" }, h("tr", {}, ...["Run", "Repository", "Environment", "Commit", "Status", "Started"].map((t) => h("th", {}, t))),
        ...mine.slice(0, 25).map((r) => h("tr", {}, h("td", { class: "mono small" }, h("a", { href: "#/runs/" + r.id }, "Run " + runNo(r.id))), h("td", { class: "nw" }, repoName(r.repo)),
          h("td", {}, r.environment || "–"), h("td", { class: "mono" }, short(r.commit, 7)), h("td", {}, chip(r.status)), h("td", { class: "small mute nw" }, when(r.createdAt)))))
        : h("div", { class: "mute small", style: "margin-top:8px" }, kind === "app" ? "No application runs yet. Push a repository whose .oprelease.yml says kind: app." : "No infrastructure runs yet."));
  };
  page("Pipelines", "Two CI/CD pipelines with the same signed approvals and audit trail: one for infrastructure, one for application code.",
    lockNow, section("infra"), section("app"));
  refreshWhile(hash, viewPipelines, 4000);
}

async function viewRun(id) {
  const hash = location.hash;
  const [r, live] = await Promise.all([api("/api/runs/" + id), api("/api/pipeline/locks").catch(() => ({ locks: [] }))]);
  const k = PIPELINE_KINDS[kindOf(r)];
  page(k.title + " · Run " + runNo(r.id), h("span", {}, h("a", { href: "#/runs" }, "Pipelines"), " / ", repoName(r.repo), r.environment ? " → " + r.environment : "",
    " · commit ", h("code", {}, short(r.commit, 8)), " · pushed by ", personName(r.pusher), " · ", chip(r.status)),
  stageStrip(r), r.reason ? h("div", { class: "card small" }, r.reason) : null, lockCard(r, live), runDetails(r),
  h("details", { class: "card" }, h("summary", {}, `Every step (${(r.steps || []).length})`),
    h("table", {}, ...(r.steps || []).map((s) => h("tr", {}, h("td", { class: "small mute nw" }, new Date(s.at).toLocaleTimeString()), h("td", { class: "small" }, s.name),
      h("td", {}, chip(s.status === "ok" ? "succeeded" : s.status === "fail" ? "failed" : s.status)), h("td", { class: "small mono" }, s.detail || "")))),
    h("a", { class: "small", href: "/api/runs/" + r.id, target: "_blank" }, "Full run record (JSON)")));
  if (!finished(r) || (live.locks || []).some((l) => (r.locks || []).some((e) => e.resource === l.key))) refreshWhile(hash, () => viewRun(id), 1500);
}
