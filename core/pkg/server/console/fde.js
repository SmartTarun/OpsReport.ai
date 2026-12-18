// FDE workspace: the Forward Deployed Engineer's day. Customer engagements
// with their documents, business requirements, the engagement assistant
// (local model), drafted deliverables with signed sign-off, the engagement
// map from the data layer, and the compliance evidence pack.
// Uses h(), api(), toast(), page(), short(), when(), chip() from app.js and
// lineageSVG() from explorer.js. Values go through textContent only.
"use strict";

const STAGES = ["discovery", "build", "go-live", "hypercare", "closed"];
const DOC_CATS = [["sow", "Statement of work"], ["requirements", "Requirements"], ["architecture", "Architecture"], ["meeting-notes", "Meeting notes"], ["runbook", "Runbook"], ["other", "Other"]];
const REQ_STATUS = ["proposed", "agreed", "in-progress", "delivered"];
const engHref = (id, tab) => `#/engagements/${encodeURIComponent(id)}${tab ? "/" + tab : ""}`;
const stageChip = (s) => h("span", { class: "chip st-" + s }, s);
const golive = (c) => c.daysToGoLive == null ? h("span", { class: "mute small" }, "no go-live date")
  : h("span", { class: "chip " + (c.daysToGoLive < 0 ? "" : c.daysToGoLive <= 14 ? "failed" : c.daysToGoLive <= 45 ? "queued" : "succeeded") },
    c.daysToGoLive < 0 ? "live" : c.daysToGoLive === 0 ? "go-live today" : `go-live in ${c.daysToGoLive} days`);
function progress(done, total) {
  const pct = total ? Math.round((100 * done) / total) : 0;
  return h("div", { class: "prog", title: `${done} of ${total} signed off` }, h("div", { class: "progbar", style: `width:${pct}%` }));
}
function kpi(n, label, href) { return h(href ? "a" : "div", { class: "kpibox", href }, h("div", { class: "kpin" }, n), h("div", { class: "kpil" }, label)); }
function aiBadge(st) {
  if (!st || st.mode === "off") return h("span", { class: "chip" }, "assistant off");
  return h("span", { class: "chip " + (st.mode === "model" ? "succeeded" : "queued"), title: st.detail || "" },
    st.mode === "model" ? st.model : "offline mode");
}

// ---------- My day ----------
async function viewHome() {
  if (!features.engagements) return viewEnvironments();
  const t = await api("/api/fde/today");
  t.engagements ||= []; t.approvals ||= []; t.runs ||= [];
  const active = t.engagements.filter((e) => e.stage !== "closed");
  const soon = active.filter((e) => e.daysToGoLive != null && e.daysToGoLive >= 0 && e.daysToGoLive <= 30);
  const mine = t.approvals.filter((a) => a.canDecide);
  const drafts = active.reduce((n, e) => n + e.draftDeliverables, 0);
  const hour = new Date().getHours();
  const todo = [
    ...mine.map((a) => h("a", { class: "todo", href: "#/approvals" }, h("span", { class: "chip awaiting_approval" }, "sign-off"),
      h("span", { class: "grow" }, `Approve ${a.release.repo.replace(/^hosted:/, "")} @ ${short(a.release.commit, 7)} into ${a.deployment.environment}`))),
    ...active.filter((e) => e.draftDeliverables && !features.customer).map((e) => h("a", { class: "todo", href: engHref(e.id, "deliverables") }, h("span", { class: "chip queued" }, "review"),
      h("span", { class: "grow" }, `${e.draftDeliverables} draft deliverable${e.draftDeliverables > 1 ? "s" : ""} for ${e.customer}`))),
    ...active.filter((e) => e.awaitingCustomer && (features.customer || !e.signOffRequestedAt)).map((e) => h("a", { class: "todo", href: engHref(e.id, "requirements") },
      h("span", { class: "chip awaiting_approval" }, features.customer ? "sign-off" : "send"),
      h("span", { class: "grow" }, features.customer ? `Sign off ${nItems(e.awaitingCustomer, "delivered item")} for ${e.name}` : `Send ${nItems(e.awaitingCustomer, "delivered item")} to ${e.customer} for sign-off`))),
    ...active.filter((e) => e.mustOpen && !features.customer).map((e) => h("a", { class: "todo", href: engHref(e.id, "requirements") }, h("span", { class: "chip" }, "deliver"),
      h("span", { class: "grow" }, `${e.mustOpen} must-have requirement${e.mustOpen > 1 ? "s" : ""} open for ${e.customer}`))),
  ];
  const cards = active.map((e) => h("a", { class: "card ecard", href: engHref(e.id) },
    h("div", { class: "row" }, h("div", { class: "grow" }, h("div", { class: "small mute" }, e.customer), h("b", {}, e.name)), stageChip(e.stage)),
    h("div", { class: "row small", style: "margin-top:8px" }, golive(e), h("span", { class: "mute" }, `${e.documents} docs`),
      h("span", { class: "mute" }, `${e.signedOff}/${e.requirements} requirements signed off`)),
    progress(e.signedOff, e.requirements)));
  const runs = t.runs.map((r) => h("tr", {}, h("td", { class: "nw" }, r.repo.replace(/^hosted:/, "")), h("td", {}, r.environment || "–"),
    h("td", { class: "mono" }, short(r.commit, 7)), h("td", {}, chip(r.status)), h("td", { class: "small mute", style: "white-space:nowrap" }, new Date(r.createdAt).toLocaleDateString())));
  page(`Good ${hour < 12 ? "morning" : hour < 18 ? "afternoon" : "evening"}, ${me}`, "Your customer engagements, what is waiting on you, and what shipped.",
    h("div", { class: "kpis" }, kpi(active.length, "active engagements", "#/engagements"), kpi(soon.length, "go-lives in 30 days"),
      kpi(mine.length, "sign-offs waiting for you", "#/approvals"), kpi(drafts, "drafts to review")),
    h("div", { class: "homegrid" },
      h("div", {}, h("div", { class: "row", style: "margin-bottom:8px" }, h("b", { class: "grow" }, "Engagements by go-live"),
        h("a", { class: "btn", href: "#/engagements?new=1" }, "+ New engagement")),
        cards.length ? h("div", {}, firstSteps(active), h("div", { class: "ecards" }, cards)) : welcome()),
      h("div", {},
        h("div", { class: "card" }, h("b", {}, "Waiting on you"), todo.length ? h("div", { class: "todos" }, todo) : h("div", { class: "mute small", style: "margin-top:6px" }, "Nothing. Nice.")),
        h("div", { class: "card" }, h("div", { class: "row" }, h("b", { class: "grow" }, "Engagement assistant"), aiBadge(t.assistant)),
          h("p", { class: "small mute" }, "Reads your customer documents, requirements and live delivery data. Runs on a local model through Ollama: no data leaves this machine and there is no per-token cost."),
          ...active.filter((e) => e.documents).slice(0, 2).map((e) => h("a", { class: "btn", style: "margin-right:6px", href: engHref(e.id, "assistant") }, `Ask about ${e.customer}`))),
        h("div", { class: "card" }, h("b", {}, "Latest deployments"), runs.length ? h("table", {}, ...runs) : h("div", { class: "mute small" }, "No deployments yet.")))));
}

const nItems = (n, one, many) => `${n} ${n === 1 ? one : many || one + "s"}`;

// firstSteps is the five-step checklist that takes a new FDE from an empty
// engagement to scope the customer has been asked to sign. Each step ticks
// itself when the record exists; the FDE can hide it.
const HIDE_STEPS = "oprelease.firstSteps.hidden";
function firstSteps(active) {
  if (features.customer || localStorage.getItem(HIDE_STEPS)) return "";
  const real = active.filter((e) => !e.sample);
  const e = (real.length ? real : active).slice().sort((a, b) => String(b.createdAt).localeCompare(String(a.createdAt)))[0];
  if (!e) return "";
  const steps = [
    ["Create an engagement", true, "#/engagements?new=1"],
    ["Upload the statement of work", e.documents > 0, engHref(e.id, "documents")],
    ["Write down the scope", e.requirements > 0, engHref(e.id, "requirements")],
    ["Send it for the customer's sign-off", !!e.signOffRequestedAt || e.signedOff > 0, engHref(e.id, "requirements")],
    ["Link a repository", (e.repos || []).length > 0, engHref(e.id)],
  ];
  const done = steps.filter((x) => x[1]).length;
  if (done === steps.length) return "";
  const box = h("div", { class: "card steps" },
    h("div", { class: "row" }, h("b", { class: "grow" }, `Get ${e.customer} going: ${done} of ${steps.length} done`),
      h("button", { type: "button", class: "linkish small", onclick: () => { localStorage.setItem(HIDE_STEPS, "1"); box.remove(); } }, "Hide")),
    progressBar(done, steps.length),
    h("ol", {}, ...steps.map(([label, ok, href], i) => h("li", { class: ok ? "ok" : (steps.findIndex((x) => !x[1]) === i ? "now" : "") },
      h("span", { class: "tick" }, ok ? "✓" : String(i + 1)), ok ? h("span", {}, label) : h("a", { href }, label)))));
  return box;
}
function progressBar(done, total) {
  return h("div", { class: "prog" }, h("div", { class: "progbar", style: `width:${total ? Math.round((100 * done) / total) : 0}%` }));
}

// welcome is the empty Home: what the product does and two ways to begin.
function welcome() {
  if (features.customer) return h("div", { class: "card empty" }, "No engagements are shared with you yet. Your delivery team will add you when one starts.");
  const explore = async (ev) => {
    ev.target.disabled = true;
    try { const e = await api("/api/engagements/sample", { method: "POST", body: {} }); location.hash = engHref(e.id); }
    catch (err) { ev.target.disabled = false; toast(err.message); }
  };
  return h("div", { class: "card welcome" }, h("b", {}, "Welcome to Ops-release.ai"),
    h("p", {}, "Take a customer engagement from signed scope to an audited go-live: upload the statement of work, agree the scope with your customer, build and release with approvals, and hand over a signed evidence pack."),
    h("div", { class: "row" }, h("a", { class: "btn primary", href: "#/engagements?new=1" }, "Start your first engagement"),
      h("button", { type: "button", onclick: explore }, "Explore a sample engagement")),
    h("p", { class: "small mute" }, "The sample uses made-up data and can be deleted in one click."));
}

// ---------- Engagements ----------
async function viewEngagements(query) {
  const q = new URLSearchParams(query || "");
  const list = await api("/api/engagements");
  const f = { name: h("input", { placeholder: "Payments platform", required: true }), customer: h("input", { placeholder: "Acme Bank", required: true }),
    golive: h("input", { type: "date" }), repos: h("input", { placeholder: "owner/repo, owner/repo" }), envs: h("input", { value: "dev, qa, prod" }),
    summary: h("textarea", { rows: 2, placeholder: "What the customer is buying, in one or two sentences" }) };
  const split = (s) => s.split(",").map((x) => x.trim()).filter(Boolean);
  const form = h("form", { class: "card formgrid", style: q.get("new") ? "" : "display:none", onsubmit: async (ev) => {
    ev.preventDefault();
    try {
      const e = await api("/api/engagements", { method: "POST", body: { name: f.name.value, customer: f.customer.value, goLive: f.golive.value,
        repos: split(f.repos.value), environments: split(f.envs.value), summary: f.summary.value } });
      location.hash = engHref(e.id);
    } catch (err) { toast(err.message); }
  } }, h("label", {}, "Customer", f.customer), h("label", {}, "Engagement", f.name), h("label", {}, "Go-live date", f.golive),
    h("label", {}, "Repositories", f.repos), h("label", {}, "Environments", f.envs), h("label", { class: "span2" }, "Summary", f.summary),
    h("div", {}, h("button", { class: "primary" }, "Create engagement")));
  const rows = list.map((e) => h("tr", {}, h("td", {}, h("a", { href: engHref(e.id) }, e.name), h("div", { class: "small mute" }, e.customer)),
    h("td", {}, stageChip(e.stage)), h("td", {}, golive(e), h("div", { class: "small mute" }, e.goLive || "")),
    h("td", { style: "min-width:140px" }, h("div", { class: "small" }, `${e.signedOff}/${e.requirements} signed off`), progress(e.signedOff, e.requirements)),
    h("td", { class: "small" }, (e.repos || []).join(", ") || "–"), h("td", { class: "small mute" }, (e.team || []).join(", "))));
  page("Engagements", "One workspace per customer engagement: documents, business requirements, deliverables, deployments and evidence.",
    h("div", { class: "row", style: "margin-bottom:12px" }, h("button", { class: "primary", onclick: () => { form.style.display = ""; f.customer.focus(); } }, "+ New engagement")),
    form, h("div", { class: "card" }, list.length ? h("table", {}, h("tr", {}, ...["Engagement", "Stage", "Go-live", "Requirements", "Repositories", "Team"].map((x) => h("th", {}, x))), ...rows)
      : h("div", { class: "empty" }, "No engagements yet.")));
}

const TABS = [["overview", "Overview"], ["documents", "Documents"], ["requirements", "Scope"], ["assistant", "Assistant"],
  ["deliverables", "Deliverables"], ["map", "Engagement map"], ["evidence", "Evidence pack"]];

async function viewEngagement(id, tab) {
  tab = tab || "overview";
  const e = await api(`/api/engagements/${encodeURIComponent(id)}`);
  const body = h("div", {});
  const stage = h("select", { onchange: async () => {
    try { await api(`/api/engagements/${e.id}`, { method: "PUT", body: { ...strip(e), stage: stage.value } }); toast("Stage updated"); route(); } catch (err) { toast(err.message); }
  } }, ...STAGES.map((s) => h("option", { value: s, selected: s === e.stage }, s)));
  $main.replaceChildren(
    h("div", { class: "small mute" }, h("a", { href: "#/engagements" }, "Engagements"), " / ", e.customer),
    h("div", { class: "row", style: "margin:2px 0 4px" }, h("h1", { class: "grow", style: "margin:0" }, e.name), golive(e), h("label", { class: "small mute" }, "Stage ", stage)),
    h("p", { class: "sub" }, e.summary || `Customer: ${e.customer}`),
    e.sample ? h("div", { class: "card row samplebar" }, h("span", { class: "grow" }, "This is a sample engagement with made-up data. Explore freely: nothing here reaches a real customer."),
      features.customer ? null : h("button", { type: "button", onclick: async () => {
        if (!confirm("Delete the sample engagement and everything in it?")) return;
        try { await api(`/api/engagements/${encodeURIComponent(e.id)}`, { method: "DELETE" }); toast("Sample deleted"); location.hash = "#/home"; } catch (err) { toast(err.message); }
      } }, "Delete the sample")) : null,
    h("div", { class: "etabs" }, ...TABS.map(([k, label]) => h("a", { href: engHref(e.id, k), class: tab === k ? "on" : "" }, label))), body);
  const views = { overview: tabOverview, documents: tabDocuments, requirements: tabRequirements, assistant: tabAssistant, deliverables: tabDeliverables, map: tabMap, evidence: tabEvidence };
  await (views[tab] || tabOverview)(body, e);
}
const strip = (e) => ({ name: e.name, customer: e.customer, summary: e.summary, stage: e.stage, goLive: e.goLive, repos: e.repos, environments: e.environments, team: e.team });

async function tabOverview(body, e) {
  const [ov, reqs, decks] = await Promise.all([features.lifecycles ? api("/api/overview") : [], api(`/api/engagements/${e.id}/requirements`), api(`/api/engagements/${e.id}/decks`)]);
  const mine = (ov || []).filter((r) => e.repos.includes(r.repo.replace(/^hosted:/, "")));
  body.append(nextStep(e, reqs), h("div", { class: "kpis" }, kpi(e.documents, "documents", engHref(e.id, "documents")), kpi(`${e.signedOff}/${e.requirements}`, "requirements signed off", engHref(e.id, "requirements")),
    kpi(e.mustOpen, "must-haves still open", engHref(e.id, "requirements")), kpi(e.awaitingApproval, "deployments awaiting sign-off", "#/approvals"),
    kpi(e.draftDeliverables, "drafts to review", engHref(e.id, "deliverables"))),
  h("div", { class: "homegrid" },
    h("div", { class: "card" }, h("b", {}, "Delivery: what is live where"),
      mine.length ? mine.map((r) => h("div", { style: "margin-top:10px" }, h("div", { class: "small mute" }, r.repo.replace(/^hosted:/, "")),
        h("div", { class: "lane" }, r.environments.map((es) => h("div", { class: "env" }, h("h3", {}, es.environment),
          es.current ? h("div", {}, h("span", { class: "mono" }, short(es.current.commit, 7)), " ", chip("succeeded")) : h("div", { class: "mute small" }, "not yet"),
          es.latest && (!es.current || es.latest.id !== es.current.id) ? h("div", { class: "small" }, "next: ", chip(es.latest.status)) : null)))))
        : h("p", { class: "mute small" }, "No deployments yet for this engagement's repositories.")),
    h("div", { class: "card" }, h("b", {}, "Engagement"),
      h("table", { class: "props" }, ...[["Customer", e.customer], ["Go-live", e.goLive || "not set"], ["Repositories", (e.repos || []).join(", ") || "none"],
        ["Environments", (e.environments || []).join(" → ")], ["Team", (e.team || []).join(", ")], ["Created", when(e.createdAt) + " by " + e.createdBy]]
        .map(([k, v]) => h("tr", {}, h("th", {}, k), h("td", {}, v)))),
      ...(e.repos || []).map((r) => h("a", { class: "btn", style: "margin:8px 6px 0 0", href: `#/repos/${r}` }, "Open " + r)))),
  clientDecks(e, decks));
}

async function setStage(e, stage) {
  try { await api(`/api/engagements/${e.id}`, { method: "PUT", body: { ...strip(e), stage } }); toast(`Moved to ${stage}`); route(); } catch (err) { toast(err.message); }
}
async function linkRepo(e) {
  const r = (prompt("Repository to link (owner/name):") || "").trim();
  if (!r) return;
  try { await api(`/api/engagements/${e.id}`, { method: "PUT", body: { ...strip(e), repos: [...(e.repos || []), r] } }); toast("Linked " + r); route(); } catch (err) { toast(err.message); }
}
async function requestSignOff(e) {
  try { const r = await api(`/api/engagements/${e.id}/signoff-request`, { method: "POST", body: {} }); toast(`Sent ${nItems(r.requirements, "item")} to ${e.customer} for sign-off`); route(); }
  catch (err) { toast(err.message); }
}
const DECKS = [["scope-review", "Scope review"], ["golive-readiness", "Go-live readiness"], ["handover", "Hand-over"]];
const deckFor = (stage) => stage === "go-live" ? "golive-readiness" : stage === "hypercare" || stage === "closed" ? "handover" : "scope-review";
async function makeDeck(e, btn, kind = "scope-review", notes) {
  const label = btn && btn.textContent;
  if (btn) { btn.disabled = true; btn.textContent = "Making the deck…"; }
  try {
    const d = await api(`/api/engagements/${e.id}/decks`, { method: "POST", body: { kind, notes: notes || [] } });
    toast(`Deck ready: ${d.slides} slides`);
    location.href = `/api/engagements/${e.id}/decks/${d.id}/file`;
    setTimeout(route, 400);
  } catch (err) { toast(err.message); if (btn) { btn.disabled = false; btn.textContent = label; } }
}

// nextStep tells the FDE the one thing that moves this engagement forward,
// stage by stage, from the statement of work to the hand-over.
function nextStep(e, reqs) {
  const path = h("div", { class: "stagepath" }, ...STAGES.map((s) => h("span", { class: s === e.stage ? "on" : STAGES.indexOf(s) < STAGES.indexOf(e.stage) ? "past" : "" }, s)));
  const proposed = reqs.filter((r) => r.status === "proposed").length;
  const btn = (label, onclick, primary = true) => h("button", { type: "button", class: primary ? "primary" : "", onclick }, label);
  const go = (label, href) => h("a", { class: "btn primary", href }, label);
  let step;
  if (features.customer) {
    step = e.awaitingCustomer ? [`${nItems(e.awaitingCustomer, "delivered item")} ${e.awaitingCustomer === 1 ? "waits" : "wait"} for your sign-off`, "Read each one and sign it off, or send it back with a comment.", go("Open the scope", engHref(e.id, "requirements"))]
      : ["Nothing is waiting for you", "Your delivery team will ask when something needs your sign-off.", null];
  } else switch (e.stage) {
    case "discovery":
      step = !e.documents ? ["Upload the statement of work", "The assistant reads it to suggest the scope, and it is kept as the agreed starting point.", go("Upload documents", engHref(e.id, "documents"))]
        : !e.requirements ? ["Write down the scope", "Turn the statement of work into requirements the customer can sign. The assistant can list the ones it implies.", go("Open the scope", engHref(e.id, "requirements"))]
        : proposed ? [`Agree the scope with ${e.customer}`, `${nItems(proposed, "requirement is", "requirements are")} still proposed. Walk the customer through the scope with a review deck in their colours, then mark what they accept as agreed.`,
          h("span", { class: "row" }, btn("Make scope review deck", (ev) => makeDeck(e, ev.target)), go("Open the scope", engHref(e.id, "requirements")))]
        : ["Start the build", "The scope is agreed. Move to build to start delivering it.", btn("Move to build", () => setStage(e, "build"))];
      break;
    case "build":
      step = !(e.repos || []).length ? ["Link a repository", "Work is released from a repository through your release path, with approvals on record.", btn("Link a repository", () => linkRepo(e))]
        : e.awaitingCustomer && !e.signOffRequestedAt ? [`Send ${nItems(e.awaitingCustomer, "delivered item")} for sign-off`, `${e.customer} sees them on their Home and signs each one.`, btn("Send for sign-off", () => requestSignOff(e))]
        : e.mustOpen ? [`Deliver ${nItems(e.mustOpen, "must-have")}`, "Mark each one delivered when it is done, then send it for the customer's sign-off.", go("Open the scope", engHref(e.id, "requirements"))]
        : e.awaitingCustomer ? [`Waiting for ${e.customer}`, `${nItems(e.awaitingCustomer, "item")} sent for sign-off ${when(e.signOffRequestedAt)}.`, btn("Send a reminder", () => requestSignOff(e), false)]
        : ["Get ready to go live", "The must-haves are delivered. Move to go-live to release to production.", btn("Move to go-live", () => setStage(e, "go-live"))];
      break;
    case "go-live":
      step = e.awaitingApproval ? [`Approve ${nItems(e.awaitingApproval, "deployment")}`, "Production changes need the named approvers before they run.", go("Open approvals", "#/approvals")]
        : e.draftDeliverables ? [`Review ${nItems(e.draftDeliverables, "draft")}`, "Finish the go-live plan and runbook before the cut-over.", go("Open deliverables", engHref(e.id, "deliverables"))]
        : ["Go live, then watch it", "Walk the customer through the readiness deck for the go or no-go. When production is live, move to hypercare.",
          h("span", { class: "row" }, btn("Make readiness deck", (ev) => makeDeck(e, ev.target, "golive-readiness")), btn("Move to hypercare", () => setStage(e, "hypercare"), false))];
      break;
    case "hypercare":
      step = ["Hand over", "Download the evidence pack: every signature, approval and audit entry, checked. Close the engagement when the customer has it.",
        h("span", { class: "row" }, btn("Make hand-over deck", (ev) => makeDeck(e, ev.target, "handover")), go("Open the evidence pack", engHref(e.id, "evidence")), btn("Close the engagement", () => setStage(e, "closed"), false))];
      break;
    default:
      step = ["This engagement is closed", "The evidence pack and every record stay here.", go("Open the evidence pack", engHref(e.id, "evidence"))];
  }
  return h("div", { class: "card nextstep" }, path, h("div", { class: "small mute", style: "margin-top:10px" }, "Next step"),
    h("b", { class: "nexttitle" }, step[0]), h("p", { class: "small", style: "margin:4px 0 10px" }, step[1]), step[2] || "");
}

// clientDecks: decks for presenting to the customer, built on this server
// from the engagement in the customer's colours and logo.
function clientDecks(e, decks) {
  const b = e.brand || {};
  const list = decks.length ? h("table", {}, h("tr", {}, ...["Deck", "Slides", "Made", ""].map((x) => h("th", {}, x))),
    ...decks.map((d) => h("tr", {}, h("td", {}, d.title), h("td", {}, d.slides), h("td", { class: "small mute" }, `${d.createdBy} · ${when(d.createdAt)}`),
      h("td", {}, h("a", { class: "btn", href: `/api/engagements/${e.id}/decks/${d.id}/file` }, "Download .pptx")))))
    : h("p", { class: "mute small" }, "No decks yet.");
  if (features.customer) return h("div", { class: "card" }, h("b", {}, "Presentations"), list);
  const primary = h("input", { type: "color", value: "#" + (b.primary || "1F3A93") });
  const accent = h("input", { type: "color", value: "#" + (b.accent || "F08C00") });
  const credit = h("input", { type: "checkbox", checked: !b.hideCredit });
  const logo = h("input", { type: "file", accept: "image/png,image/jpeg" });
  const save = async () => {
    try {
      await api(`/api/engagements/${e.id}/brand`, { method: "PUT", body: { primary: primary.value, accent: accent.value, hideCredit: !credit.checked } });
      const f = logo.files[0];
      if (f) {
        const b64 = await new Promise((res, rej) => { const r = new FileReader(); r.onload = () => res(String(r.result).split(",")[1] || ""); r.onerror = rej; r.readAsDataURL(f); });
        await api(`/api/engagements/${e.id}/brand/logo`, { method: "PUT", body: { contentBase64: b64 } });
      }
      toast("Customer look saved"); route();
    } catch (err) { toast(err.message); }
  };
  const kind = h("select", {}, ...DECKS.map(([k, l]) => h("option", { value: k, selected: k === deckFor(e.stage) }, l)));
  const notesBox = h("div", {});
  const prepare = async (useModel, ev) => {
    const b = ev && ev.target; const label = b && b.textContent;
    if (b) { b.disabled = true; b.textContent = useModel ? "The assistant is writing… up to a minute" : "Preparing…"; }
    try {
      const o = await api(`/api/engagements/${e.id}/decks/outline`, { method: "POST", body: { kind: kind.value, assistant: useModel } });
      const areas = o.slides.map((x) => h("textarea", { rows: 3 }, x.notes));
      notesBox.replaceChildren(h("div", { class: "notesed" },
        h("div", { class: "row" }, h("b", { class: "grow" }, `Speaker notes: ${(DECKS.find((d) => d[0] === kind.value) || [])[1]}`),
          useModel && !o.byModel ? h("span", { class: "small mute" }, "The assistant is not available; these are the drafted notes.") : null),
        ...o.slides.map((x, i) => h("label", { class: "small" }, `${i + 1}. ${x.title}`, areas[i])),
        h("div", { class: "row" }, h("button", { type: "button", class: "primary", onclick: (ev2) => makeDeck(e, ev2.target, kind.value, areas.map((a) => a.value)) }, "Make the deck"),
          features.assistant ? h("button", { type: "button", onclick: (ev2) => prepare(true, ev2) }, "Rewrite the notes with the assistant") : null,
          h("button", { type: "button", class: "linkish", onclick: () => notesBox.replaceChildren() }, "Cancel"))));
    } catch (err) { toast(err.message); }
    finally { if (b && b.isConnected) { b.disabled = false; b.textContent = label; } }
  };
  const template = h("input", { type: "file", accept: ".pptx,.potx" });
  template.onchange = async () => {
    const f = template.files[0]; if (!f) return;
    const b64 = await new Promise((res, rej) => { const r = new FileReader(); r.onload = () => res(String(r.result).split(",")[1] || ""); r.onerror = rej; r.readAsDataURL(f); });
    try { await api(`/api/engagements/${e.id}/brand/template`, { method: "PUT", body: { name: f.name, contentBase64: b64 } }); toast("Colours and font taken from " + f.name); route(); } catch (err) { toast(err.message); }
  };
  return h("div", { class: "card" }, h("div", { class: "row" }, h("b", { class: "grow" }, "Client presentation"), kind,
      h("button", { type: "button", class: "primary", onclick: (ev) => prepare(false, ev) }, "Prepare deck"),
      h("button", { type: "button", onclick: (ev) => makeDeck(e, ev.target, kind.value) }, "Make it now")),
    h("p", { class: "small mute" }, "PowerPoint decks in the customer's look, filled from this engagement: scope review, go-live readiness and hand-over. Prepare a deck to read and edit the speaker notes first. Made on this server; each deck is kept here as a record of what the customer was shown."),
    notesBox,
    h("div", { class: "row brandrow" }, h("label", { class: "small" }, "Main colour ", primary), h("label", { class: "small" }, "Accent ", accent),
      h("label", { class: "small" }, "Logo (PNG or JPEG) ", logo), b.logo ? h("img", { class: "logoprev", src: `/api/engagements/${e.id}/brand/logo?v=${Date.parse(e.updatedAt) || 0}`, alt: "Customer logo" }) : null,
      h("label", { class: "small" }, credit, " Show “Prepared with Ops-release.ai”"), h("button", { type: "button", onclick: save }, "Save look")),
    h("div", { class: "row brandrow" }, h("label", { class: "small" }, "Or use their PowerPoint template ", template),
      b.template ? h("span", { class: "small mute" }, `Look from ${b.template}${b.font ? ", font " + b.font : ""}`) : null),
    list);
}

async function tabDocuments(body, e) {
  const docs = await api(`/api/engagements/${e.id}/documents`);
  const file = h("input", { type: "file", multiple: true, accept: ".pdf,.docx,.md,.txt,.csv,.json,.yaml,.yml,.tf,.hcl,.rego,.sql,.log,.xml,.html" });
  const cat = h("select", {}, ...DOC_CATS.map(([k, l]) => h("option", { value: k }, l)));
  const viewer = h("div", {});
  const upload = async () => {
    for (const f of file.files) {
      const b64 = await new Promise((res, rej) => { const r = new FileReader(); r.onload = () => res(String(r.result).split(",")[1] || ""); r.onerror = rej; r.readAsDataURL(f); });
      try { await api(`/api/engagements/${e.id}/documents`, { method: "POST", body: { name: f.name, category: cat.value, contentBase64: b64 } }); toast("Uploaded " + f.name); }
      catch (err) { toast(f.name + ": " + err.message); }
    }
    route();
  };
  const search = h("input", { type: "search", placeholder: "Search documents and requirements…", class: "grow" });
  const results = h("div", {});
  const rows = docs.map((d) => h("tr", {}, h("td", {}, h("a", { href: "#", onclick: async (ev) => {
    ev.preventDefault();
    const t = await api(`/api/engagements/${e.id}/documents/${d.id}/text`);
    viewer.replaceChildren(h("div", { class: "card" }, h("div", { class: "row" }, h("b", { class: "grow" }, d.name),
      h("a", { class: "btn", href: `/api/engagements/${e.id}/documents/${d.id}/file` }, "Download original")), h("pre", { class: "doctext" }, t.text)));
    viewer.scrollIntoView({ behavior: "smooth" });
  } }, d.name)), h("td", {}, (DOC_CATS.find((c) => c[0] === d.category) || [0, d.category])[1]),
    h("td", { class: "small" }, `${Math.ceil(d.size / 1024)} KB · ${d.chars.toLocaleString()} chars`), h("td", { class: "small mute" }, `${d.uploadedBy} · ${when(d.uploadedAt)}`),
    h("td", {}, h("code", { class: "mute", title: d.digest }, short(d.digest, 10)))));
  body.append(h("div", { class: "card row" }, h("b", {}, "Upload"), file, cat, h("button", { class: "primary", onclick: upload }, "Upload"),
    h("span", { class: "small mute" }, "PDF, Word, Markdown, text, CSV, YAML, Terraform, up to 10 MB. Text is extracted on this server for search and the assistant.")),
  h("form", { class: "card row", onsubmit: async (ev) => {
    ev.preventDefault();
    const hits = await api(`/api/engagements/${e.id}/search?q=${encodeURIComponent(search.value)}`);
    results.replaceChildren(...(hits.length ? hits.map((x) => h("div", { class: "hit" }, h("b", {}, x.title), h("div", { class: "small" }, x.text.slice(0, 320))))
      : [h("div", { class: "mute small" }, "No match.")]));
  } }, search, h("button", {}, "Search"), results),
  h("div", { class: "card" }, docs.length ? h("table", {}, h("tr", {}, ...["Document", "Category", "Size", "Uploaded", "Digest"].map((x) => h("th", {}, x))), ...rows)
    : h("div", { class: "empty" }, "No documents yet. Upload the SOW, business requirements and discovery notes.")), viewer);
}

async function tabRequirements(body, e) {
  const reqs = await api(`/api/engagements/${e.id}/requirements`);
  // Four-eyes: the delivery team does not sign off its own requirements.
  const canSign = !(e.team || []).includes(me);
  const f = { title: h("input", { placeholder: "e.g. Card payments stay available during the cut-over", required: true }), detail: h("textarea", { rows: 2, placeholder: "Business context" }),
    priority: h("select", {}, ...["must", "should", "could"].map((p) => h("option", { value: p }, p))), acc: h("textarea", { rows: 2, placeholder: "Acceptance criteria, one per line" }) };
  const signoff = async (r, decision) => {
    const comment = decision === "reject" ? prompt("Why is it rejected?") || "" : "";
    try { await api(`/api/engagements/${e.id}/requirements/${r.id}/signoff`, { method: "POST", body: { decision, comment } }); toast(decision === "approve" ? "Signed off" : "Sent back"); route(); }
    catch (err) { toast(err.message); }
  };
  const rows = reqs.map((r) => {
    const st = h("select", { disabled: r.status === "signed-off" || features.customer, onchange: async () => {
      try { await api(`/api/engagements/${e.id}/requirements/${r.id}`, { method: "PUT", body: { ...r, status: st.value } }); route(); } catch (err) { toast(err.message); }
    } }, ...[...REQ_STATUS, ...(r.status === "signed-off" ? ["signed-off"] : [])].map((s) => h("option", { value: s, selected: s === r.status }, s)));
    return h("tr", {}, h("td", { class: "mono small mute" }, r.id), h("td", {}, h("b", {}, r.title), r.detail ? h("div", { class: "small" }, r.detail) : null,
      (r.acceptance || []).length ? h("ul", { class: "acc" }, ...r.acceptance.map((a) => h("li", {}, a))) : null),
    h("td", {}, h("span", { class: "chip pri-" + r.priority }, r.priority)), h("td", {}, st),
    h("td", {}, r.signOff ? h("div", { class: "small" }, r.signOff.decision === "approve" ? h("span", { class: "lock" }, "✓") : h("span", { class: "lock no" }, "✗"),
        ` ${r.signOff.decision === "approve" ? "Signed off" : "Rejected"} by ${r.signOff.by}`, r.signOff.comment ? h("div", {}, "“" + r.signOff.comment + "”") : null, h("div", { class: "mute" }, when(r.signOff.at)))
      : r.status !== "delivered" ? h("span", { class: "mute small" }, "after delivery")
      : canSign ? h("div", { class: "row" }, h("button", { class: "primary", onclick: () => signoff(r, "approve") }, "Sign off"), h("button", { class: "danger", onclick: () => signoff(r, "reject") }, "Reject"))
      : h("span", { class: "mute small" }, "Waiting for the customer's sign-off")));
  });
  const waiting = reqs.filter((r) => r.status === "delivered" && !(r.signOff && r.signOff.decision === "approve")).length;
  const bar = features.customer
    ? (waiting ? h("div", { class: "card row waitbar" }, h("span", { class: "chip awaiting_approval" }, "your sign-off"), h("span", { class: "grow" }, `${nItems(waiting, "delivered item")} ${waiting === 1 ? "waits" : "wait"} for your sign-off. Read each one, then sign it off or send it back.`)) : "")
    : h("div", { class: "card row waitbar" },
      waiting ? h("span", { class: "chip awaiting_approval" }, `Waiting for customer: ${waiting}`) : h("span", { class: "chip" }, "Nothing waiting for the customer"),
      h("span", { class: "grow small mute" }, e.signOffRequestedAt ? `Last sent for sign-off ${when(e.signOffRequestedAt)}.` : waiting ? "Not sent yet." : "Mark a requirement delivered, then send it for the customer's sign-off."),
      waiting ? h("button", { type: "button", class: e.signOffRequestedAt ? "" : "primary", onclick: () => requestSignOff(e) }, e.signOffRequestedAt ? "Send again" : "Send for sign-off") : null,
      h("button", { type: "button", onclick: (ev) => makeDeck(e, ev.target) }, "Make scope review deck"));
  body.append(bar, features.customer ? "" : h("form", { class: "card formgrid", onsubmit: async (ev) => {
    ev.preventDefault();
    try { await api(`/api/engagements/${e.id}/requirements`, { method: "POST", body: { title: f.title.value, detail: f.detail.value, priority: f.priority.value,
      acceptance: f.acc.value.split("\n").map((x) => x.trim()).filter(Boolean) } }); route(); } catch (err) { toast(err.message); }
  } }, h("label", { class: "span2" }, "Business requirement", f.title), h("label", {}, "Priority", f.priority), h("label", { class: "span2" }, "Detail", f.detail),
    h("label", { class: "span2" }, "Acceptance criteria", f.acc), h("div", {}, h("button", { class: "primary" }, "Add requirement"))),
  h("div", { class: "card" }, h("p", { class: "small mute", style: "margin-top:0" }, ["Each sign-off is ", term("signed and tamper-proof", "Ed25519 signature over the exact wording"), ". Changing the wording cancels it and asks for a new sign-off."]),
    reqs.length ? h("table", {}, h("tr", {}, ...["Id", "Requirement", "Priority", "Status", "Customer sign-off"].map((x) => h("th", {}, x))), ...rows)
      : h("div", { class: "empty" }, "No business requirements yet.")));
}

function msgView(m, e) {
  const mine = m.role === "user";
  return h("div", { class: "msg " + (mine ? "me" : "ai") }, h("div", { class: "who small mute" }, mine ? m.author : `Assistant · ${m.mode === "offline" ? "offline search" : m.mode}`),
    h("div", { class: "bubble" }, m.text),
    m.sources && m.sources.length ? h("div", { class: "srcs" }, ...m.sources.map((s, i) => h("span", { class: "src", title: s.text.slice(0, 400) }, `${s.label || "D" + (i + 1)} · ${s.title}`))) : null,
    m.deliverable ? h("a", { class: "btn", href: engHref(e.id, "deliverables") }, "Review the draft →") : null);
}

// Ready questions for the assistant follow the engagement's stage.
const READY = {
  discovery: ["Summarise the statement of work in five lines", "What is the customer's monthly budget?", "What is the deadline?", "Which requirements does the statement of work imply?"],
  build: ["Which requirements are still open?", "Draft the pipeline for this engagement", "What risks should I raise with the customer?"],
  "go-live": ["Are we ready for go-live?", "What still blocks go-live?", "Prepare the go-live plan"],
  hypercare: ["What went live and when?", "Which sign-offs and approvals are on record?", "Summarise the engagement for the hand-over"],
};
READY.closed = READY.hypercare;

// chatBox is one engagement's conversation: the log, suggested questions and
// the question form. The Assistant tab and the corner chat both use it.
function chatBox(e, msgs) {
  const log = h("div", { class: "chatlog", role: "log", "aria-live": "polite" }, ...(msgs.length ? msgs.map((m) => msgView(m, e)) : [h("div", { class: "empty" }, "Ask about the customer's documents, requirements, budget, go-live readiness, approvals or costs.")]));
  const input = h("textarea", { rows: 2, placeholder: "Ask the assistant…", class: "grow", "aria-label": "Question for the assistant", onkeydown: (ev) => {
    if (ev.key === "Enter" && !ev.shiftKey && !ev.isComposing) { ev.preventDefault(); ask(); }
  } });
  const send = h("button", { class: "primary" }, "Ask");
  const end = () => { log.scrollTop = log.scrollHeight; };
  const ask = async (text) => {
    text = (text || input.value).trim();
    if (!text || send.disabled) return;
    send.disabled = true;
    input.value = ""; if (log.querySelector(".empty")) log.replaceChildren();
    log.append(msgView({ role: "user", author: me, text }, e));
    const wait = h("div", { class: "msg ai" }, h("div", { class: "bubble mute" }, "Thinking…"));
    log.append(wait); end();
    try { const m = await api(`/api/engagements/${e.id}/chat`, { method: "POST", body: { question: text } }); wait.replaceWith(msgView(m, e)); }
    catch (err) { wait.replaceWith(h("div", { class: "msg ai" }, h("div", { class: "bubble" }, "Error: " + err.message))); }
    send.disabled = false; end();
  };
  const sugg = READY[e && e.stage] || READY.discovery;
  return { log, input, end, sugg: h("div", { class: "sugg" }, ...sugg.map((s) => h("button", { type: "button", onclick: () => ask(s) }, s))),
    form: h("form", { class: "row", onsubmit: (ev) => { ev.preventDefault(); ask(); } }, input, send) };
}

async function tabAssistant(body, e) {
  const [msgs, st] = await Promise.all([api(`/api/engagements/${e.id}/chat`), api("/api/assistant/status")]);
  const c = chatBox(e, msgs);
  body.append(h("div", { class: "card chat" },
    h("div", { class: "row" }, h("b", { class: "grow" }, "Engagement assistant"), aiBadge(st)),
    h("p", { class: "small mute", style: "margin:4px 0 8px" }, st.mode === "model" ? `Answers come from ${st.model} (${st.detail}) and cite the documents [D], requirements [R] and live delivery data [L] they use.`
      : "No local model is answering, so answers come from search and live data. Start Ollama and run `ollama pull llama3.1:8b` for written answers." + (st.model ? ` (${st.detail})` : "")),
    c.log, c.sugg, c.form,
    h("p", { class: "small mute", style: "margin:6px 0 0" }, "The assistant is read-only. Anything it drafts waits for a signed sign-off on the Deliverables tab.")));
  c.end();
}

async function tabDeliverables(body, e) {
  const list = await api(`/api/engagements/${e.id}/deliverables`);
  // Drafting asks the model and can take a while: show it, and block a
  // second click from making a duplicate draft.
  let drafting = false;
  const draft = async (kind, ev) => {
    if (drafting) return;
    drafting = true;
    const btns = [...ev.target.parentNode.querySelectorAll("button")], label = ev.target.textContent;
    btns.forEach((b) => { b.disabled = true; });
    ev.target.textContent = "Drafting… this can take up to a minute";
    try { await api(`/api/engagements/${e.id}/deliverables`, { method: "POST", body: { kind } }); toast("Draft created"); route(); }
    catch (err) { toast(err.message); btns.forEach((b) => { b.disabled = false; }); ev.target.textContent = label; }
    finally { drafting = false; }
  };
  const act = async (d, what, decision) => {
    try {
      if (what === "apply") { const r = await api(`/api/engagements/${e.id}/deliverables/${d.id}/apply`, { method: "POST", body: {} }); toast(`Committed to ${r.appliedBranch}`); }
      else await api(`/api/engagements/${e.id}/deliverables/${d.id}/signoff`, { method: "POST", body: { decision, comment: decision === "reject" ? prompt("Why?") || "" : "" } });
      route();
    } catch (err) { toast(err.message); }
  };
  const repo = d => d.repo || (e.repos || [])[0];
  body.append(h("div", { class: "card row" }, h("b", { class: "grow" }, "Draft from the business requirements"),
    h("button", { onclick: (ev) => draft("pipeline", ev) }, "Draft pipeline (.oprelease.yml)"), h("button", { onclick: (ev) => draft("golive-plan", ev) }, "Draft go-live plan")),
  ...(list.length ? list.map((d) => h("div", { class: "card" },
    h("div", { class: "row" }, h("b", { class: "grow" }, d.title), h("span", { class: "chip " + ({ draft: "queued", "signed-off": "succeeded", applied: "succeeded", rejected: "failed" }[d.status] || "") }, d.status)),
    h("div", { class: "small mute" }, `${d.kind === "pipeline" ? "Pipeline file" : "Go-live plan"} · drafted by ${d.generatedBy === "rules" ? "rules (no model)" : d.generatedBy} for ${d.requestedBy} · ${when(d.createdAt)}`,
      d.sources && d.sources.length ? " · traces to " + d.sources.join(", ") : ""),
    d.problems && d.problems.length ? h("div", { class: "probs" }, ...d.problems.map((p) => h("div", { class: "problem" }, h("span", { class: "chip failed" }, "problem"), p)))
      : d.kind === "pipeline" ? h("div", { class: "small", style: "margin-top:6px" }, h("span", { class: "chip succeeded" }, "valid"), " checked against the pipeline schema and module catalog") : null,
    h("pre", {}, d.content),
    d.signOff ? h("div", { class: "small" }, h("span", { class: "lock" }, "✓"), ` ${d.signOff.decision === "approve" ? "Signed off" : "Rejected"} by ${d.signOff.by} · ${when(d.signOff.at)} · `, term("fingerprint", "content digest"), " ", h("code", {}, short(d.digest, 12))) : null,
    d.appliedBranch ? h("div", { class: "small" }, "Committed to ", h("a", { href: `#/repos/${repo(d)}?ref=${encodeURIComponent(d.appliedBranch)}` }, `${repo(d)} · ${d.appliedBranch}`), " at ", h("code", {}, short(d.appliedCommit, 8))) : null,
    h("div", { class: "row", style: "margin-top:8px" },
      d.status === "draft" && d.requestedBy === me ? h("span", { class: "small mute" }, "You asked for this draft, so someone else signs it off.") : null,
      d.status === "draft" && d.requestedBy !== me ? [h("button", { class: "primary", disabled: !!(d.problems && d.problems.length), onclick: () => act(d, "signoff", "approve") }, "Sign off"),
        h("button", { class: "danger", onclick: () => act(d, "signoff", "reject") }, "Reject")] : null,
      d.status === "signed-off" ? h("button", { class: "primary", onclick: () => act(d, "apply") }, `Commit to ${repo(d)} for review`) : null)))
    : [h("div", { class: "card empty" }, "No deliverables yet. Draft one here, or ask the assistant to \"draft the pipeline\".")]));
}

async function tabMap(body, e) {
  if (!features.graph) return body.append(h("div", { class: "card empty" }, "The data layer is turned off on this server."));
  await api("/api/graph/sync", { method: "POST", body: {} }).catch(() => {});
  const full = await api(`/api/graph/lineage?type=engagement&id=${encodeURIComponent(e.id)}&depth=2&limit=400`);
  // The business view: the engagement's own records and what delivers them.
  // Release-level detail (commits, deployments, approvals) is one click away
  // in the Data explorer.
  const keep = new Set(["customer", "engagement", "document", "requirement", "deliverable", "repository", "environment", "person"]);
  const k = (r) => r.type + "\u0000" + r.id;
  const objs = full.objects.filter((o) => keep.has(o.type) && (o.type !== "engagement" || o.id === e.id));
  const ids = new Set(objs.map(k));
  const sub = { root: full.root, objects: objs, links: full.links.filter((l) => ids.has(k(l.from)) && ids.has(k(l.to))) };
  const byType = {};
  for (const o of sub.objects) (byType[o.type] ||= []).push(o);
  body.append(h("div", { class: "xgrid" },
    h("div", { class: "card" }, h("b", {}, "Engagement map"), h("span", { class: "mute small" }, "  the customer, documents, requirements, deliverables, repositories and environments, linked in the data layer"),
      lineageSVG(sub), h("a", { class: "btn", href: exHref({ type: "engagement", id: e.id }) }, "Open in Data explorer (history, properties)")),
    h("div", { class: "card" }, h("b", {}, "Linked records"), ...Object.entries(byType).map(([t, os]) => h("div", { class: "lgroup" }, h("div", { class: "small mute" }, `${t} (${os.length})`),
      ...os.map((o) => h("a", { class: "lchip", href: exHref({ type: o.type, id: o.id }) }, dot(o.type), lbl(o.label))))))));
}

async function tabEvidence(body, e) {
  const p = await api(`/api/engagements/${e.id}/evidence`);
  const ev = p.evidence;
  const so = ev.signOffs.map((s) => h("tr", {}, h("td", {}, s.kind), h("td", {}, s.title, h("div", { class: "mono small mute" }, s.id)), h("td", {}, chip(s.decision)),
    h("td", { class: "small" }, s.by, h("div", { class: "mute" }, when(s.at))), h("td", {}, h("span", { class: "chip " + (s.verified ? "succeeded" : "failed"), title: s.problem || "" }, s.verified ? "signature checked" : "signature does not match"))));
  const deps = p.deployments.map((d) => h("tr", {}, h("td", {}, d.repo.replace(/^hosted:/, "")), h("td", {}, d.environment), h("td", { class: "mono" }, short(d.commit, 7)),
    h("td", {}, chip(d.status)), h("td", { class: "small" }, (d.approvers || []).join(", ") || "–")));
  const runs = (p.runs || []).map((r) => h("tr", {}, h("td", { class: "mono small" }, r.ID), h("td", {}, r.Environment || "–"), h("td", {}, chip(r.Status)),
    h("td", { class: "small" }, (r.Policies || []).map((x) => `${x.id}: ${x.decision}`).join(" · ")), h("td", {}, h("code", { class: "mute" }, short(r.BundleDigest, 12)))));
  body.append(h("div", { class: "card row" },
    h("span", { class: "chip " + (ev.auditIntact ? "succeeded" : "failed") }, ev.auditIntact ? "audit trail intact" : "audit trail has been changed"),
    h("span", { class: "mute small grow" }, `${ev.signOffs.length} signed sign-offs · ${ev.outstanding.length} requirements without sign-off · ${ev.audit.length} audit entries · generated ${when(ev.generatedAt)}`),
    h("a", { class: "btn primary", href: `/api/engagements/${e.id}/evidence?download=1` }, "Download evidence pack (JSON file)")),
  h("div", { class: "card" }, h("b", {}, "Customer sign-offs"), so.length ? h("table", {}, h("tr", {}, ...["Kind", "Item", "Decision", "By", "Signature"].map((x) => h("th", {}, x))), ...so) : h("div", { class: "mute small" }, "None yet.")),
  h("div", { class: "card" }, h("b", {}, "Deployment approvals"), deps.length ? h("table", {}, h("tr", {}, ...["Repository", "Environment", "Commit", "Status", "Approved by"].map((x) => h("th", {}, x))), ...deps) : h("div", { class: "mute small" }, "No deployments yet.")),
  h("div", { class: "card" }, h("b", {}, term("Signed policy checks", "signed policy attestations")), runs.length ? h("table", {}, h("tr", {}, ...["Run", "Environment", "Status", "Policies", "Signed bundle"].map((x) => h("th", {}, x))), ...runs) : h("div", { class: "mute small" }, "No signed bundles yet.")),
  h("div", { class: "card" }, h("b", {}, "Audit trail"), h("table", {}, ...ev.audit.slice().reverse().map((a) => h("tr", {}, h("td", { class: "mono small" }, "#" + a.seq), h("td", { class: "small" }, when(a.time)),
    h("td", {}, h("b", {}, a.kind)), h("td", { class: "small" }, a.holder || (a.detail && a.detail.actor) || ""), h("td", {}, h("code", { class: "mute" }, short(a.hash, 10))))))));
}
