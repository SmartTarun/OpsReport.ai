// FDE workspace: the Forward Deployed Engineer's day. Customer engagements
// with their documents, business requirements, the engagement assistant
// (local model), drafted deliverables with signed sign-off, the engagement
// map from the data layer, and the compliance evidence pack.
// Uses h(), api(), toast(), page(), short(), when(), chip() from app.js and
// dot(), lbl(), exHref() and TYPE_COLORS from explorer.js. Values go through
// textContent only.
"use strict";

const STAGES = ["discovery", "build", "go-live", "hypercare", "closed"];
const DOC_CATS = [["sow", "Statement of work"], ["requirements", "Requirements"], ["contract", "Contract or lease"], ["architecture", "Architecture"], ["meeting-notes", "Meeting notes"], ["runbook", "Runbook"], ["other", "Other"]];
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
function kpi(n, label, href) {
  // "1 documents" reads wrong: labels given as "one|many" pick the form.
  if (label.includes("|")) { const [one, many] = label.split("|"); label = n === 1 ? one : many; }
  return h(href ? "a" : "div", { class: "kpibox", href }, h("div", { class: "kpin" }, n), h("div", { class: "kpil" }, label));
}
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
  const cust = features.customer;
  const active = t.engagements.filter((e) => e.stage !== "closed");
  const soon = active.filter((e) => e.daysToGoLive != null && e.daysToGoLive >= 0 && e.daysToGoLive <= 30);
  const mine = t.approvals.filter((a) => a.canDecide);
  const drafts = active.reduce((n, e) => n + e.draftDeliverables, 0);
  const scopeAsk = (e) => e.scope && e.scope.pending && e.requirements > 0;
  const forYou = active.reduce((n, e) => n + e.awaitingCustomer + (scopeAsk(e) && e.signOffRequestedAt ? 1 : 0), 0);
  const hour = new Date().getHours();
  const todo = [
    ...mine.map((a) => h("a", { class: "todo", href: "#/approvals" }, h("span", { class: "chip awaiting_approval" }, "approve"),
      h("span", { class: "grow" }, `Approve ${a.release.repo.replace(/^hosted:/, "")} @ ${short(a.release.commit, 7)} into ${a.deployment.environment}`))),
    ...(cust ? active.filter((e) => scopeAsk(e) && e.signOffRequestedAt).map((e) => h("a", { class: "todo", href: engHref(e.id, "requirements") },
      h("span", { class: "chip awaiting_approval" }, "agree"), h("span", { class: "grow" }, `Agree the scope for ${e.name} (${nItems(e.requirements, "requirement")})`)))
      : active.filter((e) => scopeAsk(e) && !e.signOffRequestedAt && features.customerAccounts && !e.sample).map((e) => (e.sponsors || []).length
        ? h("a", { class: "todo", href: engHref(e.id, "requirements") }, h("span", { class: "chip" }, "send"), h("span", { class: "grow" }, `Send the scope to ${e.customer} for agreement`))
        : h("a", { class: "todo", href: engHref(e.id) }, h("span", { class: "chip" }, "invite"), h("span", { class: "grow" }, `Invite the sponsor at ${e.customer}`)))),
    ...active.filter((e) => e.draftDeliverables && !cust).map((e) => h("a", { class: "todo", href: engHref(e.id, "deliverables") }, h("span", { class: "chip queued" }, "review"),
      h("span", { class: "grow" }, `${nItems(e.draftDeliverables, "draft")} to review for ${e.customer}`))),
    ...active.filter((e) => cust ? e.awaitingCustomer : e.unsent).map((e) => h("a", { class: "todo", href: engHref(e.id, "requirements") },
      h("span", { class: "chip awaiting_approval" }, cust ? "sign off" : "send"),
      h("span", { class: "grow" }, cust ? `Sign off ${nItems(e.awaitingCustomer, "delivered item")} for ${e.name}` : `Send ${nItems(e.unsent, "delivered item")} to ${e.customer} for sign-off`))),
    ...active.filter((e) => e.mustOpen && !cust).map((e) => h("a", { class: "todo", href: engHref(e.id, "requirements") }, h("span", { class: "chip" }, "deliver"),
      h("span", { class: "grow" }, `${nItems(e.mustOpen, "must-have requirement")} open for ${e.customer}`))),
  ];
  // The delivery team sees its own engagements first; anyone can show all.
  const onTeam = active.filter((e) => (e.team || []).includes(me));
  const SHOW = "oprelease.home.show";
  const showAll = cust || !onTeam.length || localStorage.getItem(SHOW) === "all";
  const shown = showAll ? active : onTeam;
  const cards = shown.map((e) => h("a", { class: "card ecard", href: engHref(e.id) },
    h("div", { class: "row" }, h("div", { class: "grow" }, h("div", { class: "small mute" }, e.customer), h("b", {}, e.name)), stageChip(e.stage)),
    h("div", { class: "row small", style: "margin-top:8px" }, golive(e), h("span", { class: "mute" }, nItems(e.documents, "document")),
      h("span", { class: "mute" }, `${e.signedOff}/${e.requirements} requirements signed off`)),
    progress(e.signedOff, e.requirements)));
  const filter = !cust && onTeam.length && onTeam.length < active.length ? h("span", { class: "seg" },
    h("button", { type: "button", class: showAll ? "" : "on", onclick: () => { localStorage.setItem(SHOW, "mine"); route(); } }, `Mine (${onTeam.length})`),
    h("button", { type: "button", class: showAll ? "on" : "", onclick: () => { localStorage.setItem(SHOW, "all"); route(); } }, `All (${active.length})`)) : null;
  const runs = t.runs.map((r) => h("tr", {}, h("td", { class: "nw" }, r.repo.replace(/^hosted:/, "")), h("td", {}, r.environment || "–"),
    h("td", { class: "mono" }, short(r.commit, 7)), h("td", {}, chip(r.status)), h("td", { class: "small mute", style: "white-space:nowrap" }, new Date(r.createdAt).toLocaleDateString())));
  page(`Good ${hour < 12 ? "morning" : hour < 18 ? "afternoon" : "evening"}, ${personName(me)}`,
    cust ? "Your engagements with the delivery team, and what waits for your agreement or sign-off." : "Customer engagements, what is waiting on you, and what shipped.",
    h("div", { class: "kpis" }, kpi(active.length, "active engagement|active engagements", "#/engagements"), kpi(soon.length, "go-live in 30 days|go-lives in 30 days"),
      cust ? kpi(forYou, "waiting for your sign-off") : kpi(mine.length, "approval waiting for you|approvals waiting for you", "#/approvals"),
      cust ? kpi(active.reduce((n, e) => n + e.decks, 0), "presentation|presentations") : kpi(drafts, "draft to review|drafts to review")),
    h("div", { class: "homegrid" },
      h("div", {}, h("div", { class: "row", style: "margin-bottom:8px" }, h("b", { class: "grow" }, "Engagements by go-live"), filter,
        cust || (perms && !perms.createEngagement) ? null : h("a", { class: "btn", href: "#/engagements?new=1" }, "+ New engagement")),
        cards.length ? h("div", {}, firstSteps(active), h("div", { class: "ecards" }, cards)) : welcome()),
      h("div", {},
        h("div", { class: "card" }, h("b", {}, "Waiting on you"), todo.length ? h("div", { class: "todos" }, todo) : h("div", { class: "mute small", style: "margin-top:6px" }, "Nothing. Nice.")),
        h("div", { class: "card" }, h("div", { class: "row" }, h("b", { class: "grow" }, "Engagement assistant"), aiBadge(t.assistant)),
          h("p", { class: "small mute" }, cust ? "Ask about your engagement: scope, documents, what is left before go-live. It answers from the engagement's records and shows its sources."
            : "Reads your customer documents, requirements and live delivery data. Runs on a local model through Ollama: no data leaves this machine and there is no per-token cost."),
          ...active.filter((e) => e.documents).slice(0, 2).map((e) => h("a", { class: "btn", style: "margin-right:6px", href: engHref(e.id, "assistant") }, `Ask about ${cust ? e.name : e.customer}`))),
        cust ? null : h("div", { class: "card" }, h("b", {}, "Latest deployments"), runs.length ? h("table", {}, ...runs) : h("div", { class: "mute small" }, "No deployments yet.")))));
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
    ["Agree the scope with the customer", !!(e.scope && e.scope.agreed) || !!e.signOffRequestedAt || e.signedOff > 0, engHref(e.id, "requirements")],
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
  const sponsorPick = sponsorPicker([]);
  const split = (s) => s.split(",").map((x) => x.trim()).filter(Boolean);
  const form = h("form", { class: "card formgrid", style: q.get("new") ? "" : "display:none", onsubmit: async (ev) => {
    ev.preventDefault();
    try {
      const e = await api("/api/engagements", { method: "POST", body: { name: f.name.value, customer: f.customer.value, goLive: f.golive.value,
        repos: split(f.repos.value), environments: split(f.envs.value), summary: f.summary.value, sponsors: sponsorPick.value() } });
      location.hash = engHref(e.id);
    } catch (err) { toast(err.message); }
  } }, h("label", {}, "Customer", f.customer), h("label", {}, "Engagement", f.name), h("label", {}, "Go-live date", f.golive),
    h("label", {}, "Repositories", f.repos), h("label", {}, "Environments", f.envs), h("label", { class: "span2" }, "Summary", f.summary),
    h("div", { class: "span2" }, h("div", { class: "small" }, "Customer sponsors"), sponsorPick.el, h("div", { class: "small mute" }, "They see this engagement, agree the scope and sign off delivered work. They see nothing else on this server.")),
    h("div", {}, h("button", { class: "primary" }, "Create engagement")));
  const rows = list.map((e) => h("tr", {}, h("td", {}, h("a", { href: engHref(e.id) }, e.name), h("div", { class: "small mute" }, e.customer)),
    h("td", {}, stageChip(e.stage)), h("td", {}, golive(e), h("div", { class: "small mute" }, e.goLive || "")),
    h("td", { style: "min-width:140px" }, h("div", { class: "small" }, `${e.signedOff}/${e.requirements} signed off`), progress(e.signedOff, e.requirements)),
    h("td", { class: "small" }, (e.repos || []).join(", ") || "–"), h("td", { class: "small mute" }, (e.team || []).map(personName).join(", "))));
  page("Engagements", "One workspace per customer engagement: documents, business requirements, deliverables, deployments and evidence.",
    features.customer || (perms && !perms.createEngagement) ? null : h("div", { class: "row", style: "margin-bottom:12px" }, h("button", { class: "primary", onclick: () => { form.style.display = ""; f.customer.focus(); } }, "+ New engagement")),
    features.customer ? null : form, h("div", { class: "card" }, list.length ? h("table", {}, h("tr", {}, ...["Engagement", "Stage", "Go-live", "Requirements", "Repositories", "Team"].map((x) => h("th", {}, x))), ...rows)
      : h("div", { class: "empty" }, features.customer ? "No engagements are shared with you yet." : "No engagements yet.")));
}

// sponsorPicker chooses the customer accounts invited to an engagement: tick
// boxes for the server's customer accounts, or a list of logins.
function sponsorPicker(current) {
  const all = [...new Set([...(people.customers || []), ...current])];
  if (!all.length) {
    const input = h("input", { placeholder: "customer logins, comma separated", value: current.join(", ") });
    return { el: input, value: () => input.value.split(",").map((x) => x.trim()).filter(Boolean) };
  }
  const boxes = all.map((l) => [l, h("input", { type: "checkbox", checked: current.includes(l) })]);
  return { el: h("div", { class: "row sponsors" }, ...boxes.map(([l, b]) => h("label", { class: "small" }, b, " ", personName(l), personName(l) !== l ? h("span", { class: "mute" }, ` (${l})`) : null))),
    value: () => boxes.filter(([, b]) => b.checked).map(([l]) => l) };
}

const TABS = [["overview", "Overview"], ["documents", "Documents"], ["requirements", "Scope"], ["assistant", "Assistant"],
  ["deliverables", "Deliverables"], ["cloud", "Cloud agent"], ["map", "Engagement map"], ["evidence", "Evidence pack"]];

async function viewEngagement(id, tab) {
  tab = tab || "overview";
  let e;
  try { e = await api(`/api/engagements/${encodeURIComponent(id)}`); }
  catch (err) {
    if (/no such engagement/i.test(err.message)) return page("Engagement not found", "It does not exist, or it is not shared with you.", h("a", { class: "btn", href: "#/engagements" }, "See your engagements"));
    throw err;
  }
  const body = h("div", {});
  const stage = h("select", { onchange: async () => {
    try { await api(`/api/engagements/${e.id}`, { method: "PUT", body: { ...strip(e), stage: stage.value } }); toast("Stage updated"); route(); } catch (err) { toast(err.message); }
  } }, ...STAGES.map((s) => h("option", { value: s, selected: s === e.stage }, s)));
  $main.replaceChildren(...[
    h("div", { class: "small mute" }, h("a", { href: "#/engagements" }, "Engagements"), " / ", e.customer),
    h("div", { class: "row", style: "margin:2px 0 4px" }, h("h1", { class: "grow", style: "margin:0" }, e.name), golive(e), h("label", { class: "small mute" }, "Stage ", stage)),
    h("p", { class: "sub" }, e.summary || `Customer: ${e.customer}`),
    e.sample ? h("div", { class: "card row samplebar" }, h("span", { class: "grow" }, "This is a sample engagement with made-up data. Explore freely: nothing here reaches a real customer."),
      features.customer ? null : h("button", { type: "button", onclick: async () => {
        if (!confirm("Delete the sample engagement and everything in it?")) return;
        try { await api(`/api/engagements/${encodeURIComponent(e.id)}`, { method: "DELETE" }); toast("Sample deleted"); location.hash = "#/home"; } catch (err) { toast(err.message); }
      } }, "Delete the sample")) : null,
    h("div", { class: "etabs" }, ...TABS.map(([k, label]) => h("a", { href: engHref(e.id, k), class: tab === k ? "on" : "" }, label))), body].filter(Boolean));
  const views = { overview: tabOverview, documents: tabDocuments, requirements: tabRequirements, assistant: tabAssistant, deliverables: tabDeliverables, cloud: tabCloudAgent, map: tabMap, evidence: tabEvidence };
  // People whose role only reads this engagement (viewers, approvers) see
  // no edit controls; approvers can still ask the assistant.
  const viewOnly = !features.customer && !canEngagement(e.id, "engagement.edit") && !((tab === "assistant" || tab === "cloud") && canEngagement(e.id, "assistant.ask"));
  if (viewOnly) {
    stage.disabled = true;
    readOnly("engro", "Your role does not allow changes to this engagement.");
  }
  await (views[tab] || tabOverview)(body, e);
  if (viewOnly) lockFields(body);
}
// lockFields makes a view-only page's fields read-only, and drops the
// cards that exist only to add something.
function lockFields(root) {
  for (const card of root.querySelectorAll(".card")) {
    const fields = [...card.querySelectorAll("input:not([type=checkbox]), textarea")];
    const addOnly = fields.length && fields.every((f) => !f.value);
    const actionOnly = !fields.length && card.querySelector("button") && !card.querySelector(".chip, ul, ol, pre, a[href]");
    if ((addOnly || actionOnly) && !card.querySelector("table, .chatlog")) card.style.display = "none";
  }
  root.querySelectorAll("input, textarea, select").forEach((f) => { f.disabled = true; });
}
const strip = (e) => ({ name: e.name, customer: e.customer, summary: e.summary, stage: e.stage, goLive: e.goLive, repos: e.repos, environments: e.environments, team: e.team, sponsors: e.sponsors || [] });

async function tabOverview(body, e) {
  const cust = features.customer;
  const [ov, reqs, decks] = await Promise.all([features.lifecycles && !cust ? api("/api/overview") : [], api(`/api/engagements/${e.id}/requirements`), api(`/api/engagements/${e.id}/decks`)]);
  const mine = (ov || []).filter((r) => e.repos.includes(r.repo.replace(/^hosted:/, "")));
  const sponsors = sponsorPicker(e.sponsors || []);
  const saveSponsors = async () => {
    try { await api(`/api/engagements/${e.id}`, { method: "PUT", body: { ...strip(e), sponsors: sponsors.value() } }); toast("Customer sponsors saved"); route(); } catch (err) { toast(err.message); }
  };
  body.append(nextStep(e, reqs), cust
    ? h("div", { class: "kpis" }, kpi(`${e.signedOff}/${e.requirements}`, "requirements signed off", engHref(e.id, "requirements")),
      kpi(e.awaitingCustomer + (e.scope && e.scope.pending && e.signOffRequestedAt ? 1 : 0), "waiting for your sign-off", engHref(e.id, "requirements")),
      kpi(e.documents, "document|documents", engHref(e.id, "documents")), kpi(e.decks, "presentation|presentations"))
    : h("div", { class: "kpis" }, kpi(e.documents, "document|documents", engHref(e.id, "documents")), kpi(`${e.signedOff}/${e.requirements}`, "requirements signed off", engHref(e.id, "requirements")),
      kpi(e.mustOpen, "must-have still open|must-haves still open", engHref(e.id, "requirements")), kpi(e.awaitingApproval, "deployment waiting for approval|deployments waiting for approval", "#/approvals"),
      kpi(e.draftDeliverables, "draft to review|drafts to review", engHref(e.id, "deliverables"))),
  h("div", { class: "homegrid" },
    cust ? null : h("div", { class: "card" }, h("b", {}, "Delivery: what is live where"),
      mine.length ? mine.map((r) => h("div", { style: "margin-top:10px" }, h("div", { class: "small mute" }, r.repo.replace(/^hosted:/, "")),
        h("div", { class: "lane" }, r.environments.map((es) => h("div", { class: "env" }, h("h3", {}, es.environment),
          es.current ? h("div", {}, h("span", { class: "mono" }, short(es.current.commit, 7)), " ", chip("succeeded")) : h("div", { class: "mute small" }, "not yet"),
          es.latest && (!es.current || es.latest.id !== es.current.id) ? h("div", { class: "small" }, "next: ", chip(es.latest.status)) : null)))))
        : h("p", { class: "mute small" }, "No deployments yet for this engagement's repositories.")),
    h("div", { class: "card" }, h("b", {}, "Engagement"),
      h("table", { class: "props" }, ...[["Customer", e.customer], ["Go-live", e.goLive || "not set"], ["Repositories", (e.repos || []).join(", ") || "none"],
        ["Environments", (e.environments || []).join(" → ")], ["Delivery team", (e.team || []).map(personName).join(", ")],
        ["Customer sponsors", (e.sponsors || []).map(personName).join(", ") || "none invited yet"], ["Created", when(e.createdAt) + " by " + personName(e.createdBy)]]
        .filter(([k]) => !cust || (k !== "Repositories" && k !== "Environments"))
        .map(([k, v]) => h("tr", {}, h("th", {}, k), h("td", {}, v)))),
      cust ? null : [...(e.repos || []).map((r) => h("a", { class: "btn", style: "margin:8px 6px 0 0", href: `#/repos/${r}` }, "Open " + r)),
        h("button", { type: "button", style: "margin:8px 6px 0 0", onclick: () => linkRepo(e) }, "Link a repository"),
        h("details", { class: "sponsoredit" }, h("summary", { class: "small" }, "Invite or remove customer sponsors"), sponsors.el,
          h("button", { type: "button", onclick: saveSponsors }, "Save sponsors")),
        handoverEdit(e)])),
  clientDecks(e, decks));
}

// Hand-over details: what the hand-over deck tells the customer.
function handoverEdit(e) {
  const ho = e.handover || {};
  const care = h("input", { value: ho.hypercare || "", placeholder: "e.g. 4 weeks after go-live, weekdays 8:00-18:00, support@…", class: "grow", maxlength: "500" });
  const owners = h("textarea", { rows: 3, placeholder: "One per line, e.g. Lease engine: Finance systems (Pat Lee)" }, (ho.owners || []).join("\n"));
  const save = async () => {
    try { await api(`/api/engagements/${e.id}`, { method: "PUT", body: { ...strip(e), handover: { hypercare: care.value.trim(), owners: owners.value.split("\n").map((x) => x.trim()).filter(Boolean) } } });
      toast("Hand-over details saved"); route(); } catch (err) { toast(err.message); }
  };
  return h("details", { class: "sponsoredit" }, h("summary", { class: "small" }, ho.hypercare ? "Hand-over details" : "Add hand-over details (hypercare, system owners)"),
    h("label", { class: "small" }, "Hypercare ", care), h("label", { class: "small" }, "System owners on the customer's side", owners),
    h("button", { type: "button", onclick: save }, "Save hand-over details"));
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
  try { await api(`/api/engagements/${e.id}/signoff-request`, { method: "POST", body: {} }); toast(`Sent to ${e.customer}: they see it on their Home`); route(); }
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
  const sc = e.scope || {};
  if (features.customer) {
    step = sc.pending && e.requirements && e.signOffRequestedAt ? ["Agree the scope", `Your delivery team asks you to agree ${nItems(e.requirements, "requirement")}. Read them, then agree the scope or send it back with a comment.`, go("Open the scope", engHref(e.id, "requirements"))]
      : e.awaitingCustomer ? [`${nItems(e.awaitingCustomer, "delivered item")} ${e.awaitingCustomer === 1 ? "waits" : "wait"} for your sign-off`, "Read each one and sign it off, or send it back with a comment.", go("Open the scope", engHref(e.id, "requirements"))]
      : ["Nothing is waiting for you", "Your delivery team will ask when something needs your sign-off.", null];
  } else switch (e.stage) {
    case "discovery":
      step = !e.documents ? ["Upload the statement of work", "The assistant reads it to suggest the scope, and it is kept as the agreed starting point.", go("Upload documents", engHref(e.id, "documents"))]
        : !e.requirements ? ["Write down the scope", "Turn the statement of work into requirements the customer can sign. The assistant can list the ones it implies.", go("Open the scope", engHref(e.id, "requirements"))]
        : features.customerAccounts && !e.sample && !(e.sponsors || []).length ? ["Invite the customer's sponsor", `The sponsor at ${e.customer} agrees the scope and signs off delivered work. They see this engagement and nothing else.`,
          btn("Invite a sponsor", () => { const d = document.querySelector(".sponsoredit"); if (d) { d.open = true; d.scrollIntoView({ behavior: "smooth", block: "center" }); } })]
        : features.customerAccounts && sc.pending && !e.signOffRequestedAt ? [`Send the scope to ${e.customer}`, `${nItems(e.requirements, "requirement")} ready. Walk the sponsor through it with the scope review deck, then send it for their signed agreement.`,
          h("span", { class: "row" }, btn("Send the scope for agreement", () => requestSignOff(e)), btn("Make scope review deck", (ev) => makeDeck(e, ev.target), false))]
        : features.customerAccounts && sc.pending ? [`Waiting for ${e.customer} to agree the scope`, sc.signOff && sc.signOff.decision === "reject" ? `Sent back: “${sc.signOff.comment || "no comment"}”. Change the scope, then send it again.` : `Sent ${when(e.signOffRequestedAt)}.`,
          btn("Send again", () => requestSignOff(e), false)]
        : sc.agreed ? ["Start the build", `${e.customer} agreed the scope. Move to build to start delivering it.`, btn("Move to build", () => setStage(e, "build"))]
        : proposed ? [`Agree the scope with ${e.customer}`, `${nItems(proposed, "requirement is", "requirements are")} still proposed. Walk the customer through the scope with a review deck in their colours, then mark what they accept as agreed.`,
          h("span", { class: "row" }, btn("Make scope review deck", (ev) => makeDeck(e, ev.target)), go("Open the scope", engHref(e.id, "requirements")))]
        : ["Start the build", "The scope is agreed. Move to build to start delivering it.", btn("Move to build", () => setStage(e, "build"))];
      break;
    case "build":
      step = !(e.repos || []).length ? ["Link a repository", "Work is released from a repository through your release path, with approvals on record.", btn("Link a repository", () => linkRepo(e))]
        : e.unsent ? [`Send ${nItems(e.unsent, "delivered item")} for sign-off`, `${e.customer} sees them on their Home and signs each one.`, btn("Send for sign-off", () => requestSignOff(e))]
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
    ...decks.map((d) => h("tr", {}, h("td", {}, d.title), h("td", {}, d.slides), h("td", { class: "small mute" }, `${personName(d.createdBy)} · ${when(d.createdAt)}`),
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
    h("td", { class: "small" }, `${Math.ceil(d.size / 1024)} KB · ${d.chars.toLocaleString()} chars`), h("td", { class: "small mute" }, `${personName(d.uploadedBy)} · ${when(d.uploadedAt)}`),
    h("td", {}, h("code", { class: "mute", title: d.digest }, short(d.digest, 10)))));
  body.append(features.customer ? "" : h("div", { class: "card row" }, h("b", {}, "Upload"), file, cat, h("button", { class: "primary", onclick: upload }, "Upload"),
    h("span", { class: "small mute" }, "PDF, Word, Markdown, text, CSV, YAML, Terraform, up to 10 MB. Text is extracted on this server for search and the assistant.")),
  h("form", { class: "card row", onsubmit: async (ev) => {
    ev.preventDefault();
    const hits = await api(`/api/engagements/${e.id}/search?q=${encodeURIComponent(search.value)}`);
    results.replaceChildren(...(hits.length ? hits.map((x) => h("div", { class: "hit" }, h("b", {}, x.title), h("div", { class: "small" }, x.text.slice(0, 320))))
      : [h("div", { class: "mute small" }, "No match.")]));
  } }, search, h("button", {}, "Search"), results),
  h("div", { class: "card" }, docs.length ? h("table", {}, h("tr", {}, ...["Document", "Category", "Size", "Uploaded", "Digest"].map((x) => h("th", {}, x))), ...rows)
    : h("div", { class: "empty" }, "No documents yet. Upload the SOW, business requirements and discovery notes.")), contractTerms(e), viewer);
}

// Key terms of each contract, read clause by clause: hover a value to see
// the clause it came from. Flags are what a person should check.
function contractTerms(e) {
  const box = h("div", {});
  api(`/api/engagements/${e.id}/abstracts`).then((abs) => {
    if (!abs || !abs.length) return;
    const fields = ["tenant", "premises", "area", "expiry", "base_rent", "escalation", "cam_share", "cam_cap", "notice_deadline", "holdover"];
    const labels = { tenant: "Tenant", premises: "Space", area: "Area", expiry: "Expiry", base_rent: "Base rent", escalation: "Escalation", cam_share: "CAM share",
      cam_cap: "CAM cap", notice_deadline: "Notice by", holdover: "Holdover" };
    const cell = (a, f) => { const t = a.terms.find((x) => x.field === f); return h("td", { class: "small", title: t ? "Clause: " + t.clause : "not stated" }, t ? t.value : h("span", { class: "mute" }, "—")); };
    const leases = abs.filter((a) => a.kind !== "agreement"), deals = abs.filter((a) => a.kind === "agreement");
    box.append(h("div", { class: "card" }, h("b", {}, "Contract terms"),
      h("p", { class: "small mute", style: "margin:4px 0 8px" }, "Read from each contract on this server. Hover a value to see its clause. The assistant answers contract questions from these terms and works out notice dates, penalties and credits from them."),
      leases.length ? h("div", { style: "overflow-x:auto" }, h("table", {}, h("tr", {}, h("th", {}, "Lease"), ...fields.map((f) => h("th", {}, labels[f]))),
        ...leases.map((a) => h("tr", {}, h("td", { class: "small" }, a.document), ...fields.map((f) => cell(a, f)))))) : null,
      ...deals.map((a) => h("details", { open: deals.length <= 3, style: "margin-top:8px" }, h("summary", {}, h("b", {}, a.document)),
        h("table", { class: "props" }, ...a.terms.map((t) => h("tr", {}, h("th", { class: "small" }, t.label), h("td", { class: "small", title: "Clause: " + t.clause }, t.value)))),
        (a.missing || []).length ? h("div", { class: "small mute" }, "Not stated: " + a.missing.join(", ")) : null)),
      ...abs.flatMap((a) => (a.flags || []).map((f) => h("div", { class: "small", style: "margin-top:6px" }, h("span", { class: "chip queued" }, "check"), " ", a.document, ": ", f)))));
  }).catch(() => {});
  return box;
}

// What delivered a requirement: releases (with where they are now), tests,
// documents. A requirement linked to a release becomes delivered when that
// release is live in its last environment.
function deliveryLine(e, r) {
  const links = r.delivery || [];
  const label = (l) => l.kind === "release" ? h("a", { href: "#/releases/" + l.ref }, l.ref) : l.kind === "url" ? h("a", { href: l.ref, target: "_blank", rel: "noopener" }, l.ref) : h("span", {}, l.ref);
  const add = async () => {
    const ref = prompt("Link the proof: a release id (rel-000013), a test name, a document name or a https:// link");
    if (!ref || !ref.trim()) return;
    const v = ref.trim(), kind = /^rel-\d+$/.test(v) ? "release" : /^https?:\/\//.test(v) ? "url" : /\.(md|pdf|docx|txt)$/i.test(v) ? "document" : /^[\w.-]+\/[\w.-]+$/.test(v) ? "repo" : "test";
    try { await api(`/api/engagements/${e.id}/requirements/${r.id}`, { method: "PUT", body: { ...r, delivery: [...links.map(({ kind, ref, note }) => ({ kind, ref, note })), { kind, ref: v }] } }); route(); }
    catch (err) { toast(err.message); }
  };
  if (!links.length && (features.customer || r.status === "signed-off")) return null;
  return h("div", { class: "small", style: "margin-top:6px" }, h("span", { class: "mute" }, "Delivered by: "),
    links.length ? links.map((l, i) => h("span", {}, i ? " · " : "", h("span", { class: "mute" }, l.kind + " "), label(l),
      l.status ? h("span", { class: "chip " + (l.live ? "succeeded" : "queued"), style: "margin-left:4px" }, l.status) : null)) : h("span", { class: "mute" }, "nothing linked yet"),
    !features.customer && r.status !== "signed-off" ? h("button", { type: "button", class: "link", style: "margin-left:8px", onclick: add }, "+ link proof") : null);
}

async function tabRequirements(body, e) {
  const reqs = await api(`/api/engagements/${e.id}/requirements`);
  const cust = features.customer;
  // Four-eyes: the delivery team does not sign off its own requirements.
  // Where the server has customer accounts, only they sign off.
  const canSign = cust || (!features.customerAccounts && !(e.team || []).includes(me));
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
    return h("tr", {}, cust ? null : h("td", { class: "mono small mute" }, r.id), h("td", {}, h("b", {}, r.title), r.detail ? h("div", { class: "small" }, r.detail) : null,
      (r.acceptance || []).length ? h("ul", { class: "acc" }, ...r.acceptance.map((a) => h("li", {}, a))) : null,
      deliveryLine(e, r)),
    h("td", {}, h("span", { class: "chip pri-" + r.priority }, r.priority)), h("td", {}, st),
    h("td", {}, r.signOff ? h("div", { class: "small" }, r.signOff.decision === "approve" ? h("span", { class: "lock" }, "✓") : h("span", { class: "lock no" }, "✗"),
        ` ${r.signOff.decision === "approve" ? "Signed off" : "Sent back"} by ${personName(r.signOff.by)}`, r.signOff.comment ? h("div", {}, "“" + r.signOff.comment + "”") : null, h("div", { class: "mute" }, when(r.signOff.at)))
      : r.status !== "delivered" ? h("span", { class: "mute small" }, "after delivery")
      : canSign ? h("div", { class: "row" }, h("button", { class: "primary", onclick: () => signoff(r, "approve") }, "Sign off"), h("button", { class: "danger", onclick: () => signoff(r, "reject") }, "Send back"))
      : h("span", { class: "mute small" }, "Waiting for the customer's sign-off")));
  });
  const waiting = reqs.filter((r) => r.status === "delivered" && !(r.signOff && r.signOff.decision === "approve")).length;
  const sc = e.scope || {};
  const scopeDecide = async (decision) => {
    const comment = decision === "reject" ? prompt("What should change in the scope?") || "" : "";
    if (decision === "reject" && !comment) return;
    try { await api(`/api/engagements/${e.id}/scope/signoff`, { method: "POST", body: { decision, comment } }); toast(decision === "approve" ? "Scope agreed and signed" : "Scope sent back"); route(); }
    catch (err) { toast(err.message); }
  };
  const so = sc.signOff;
  const scopeLine = sc.agreed ? h("span", {}, h("span", { class: "chip succeeded" }, "scope agreed"), ` by ${personName(so.by)}, ${when(so.at)}`)
    : sc.changed ? h("span", {}, h("span", { class: "chip queued" }, "scope changed"), " since the customer agreed it: ask them to agree again")
    : so && so.decision === "reject" ? h("span", {}, h("span", { class: "chip failed" }, "scope sent back"), ` by ${personName(so.by)}: “${so.comment || ""}”`)
    : reqs.length ? h("span", {}, h("span", { class: "chip" }, "scope not agreed yet")) : null;
  const scopeCard = !reqs.length || !features.customerAccounts ? "" : cust
    ? (sc.pending ? h("div", { class: "card waitbar scopeask" }, h("b", {}, "Do you agree this scope?"),
      h("p", { class: "small", style: "margin:4px 0 8px" }, `${nItems(reqs.length, "requirement")} below, with how you will check each one. Agreeing signs the scope as it is today; if it changes, you are asked again.`),
      so && so.decision === "reject" ? h("p", { class: "small mute" }, `You sent it back on ${when(so.at)}: “${so.comment || ""}”`) : null,
      h("div", { class: "row" }, h("button", { class: "primary", onclick: () => scopeDecide("approve") }, "Agree the scope"), h("button", { class: "danger", onclick: () => scopeDecide("reject") }, "Send it back with a comment")))
      : h("div", { class: "card row waitbar" }, scopeLine))
    : h("div", { class: "card row waitbar" }, scopeLine);
  const bar = cust
    ? (waiting ? h("div", { class: "card row waitbar" }, h("span", { class: "chip awaiting_approval" }, "your sign-off"), h("span", { class: "grow" }, `${nItems(waiting, "delivered item")} ${waiting === 1 ? "waits" : "wait"} for your sign-off. Read each one, then sign it off or send it back.`)) : "")
    : h("div", { class: "card row waitbar" },
      waiting ? h("span", { class: "chip awaiting_approval" }, `Waiting for customer: ${waiting}`) : h("span", { class: "chip" }, "Nothing delivered is waiting for the customer"),
      h("span", { class: "grow small mute" }, e.unsent ? `${nItems(e.unsent, "item")} not sent yet.` : e.signOffRequestedAt ? `Last sent to the customer ${when(e.signOffRequestedAt)}.` : waiting || sc.pending ? "Not sent yet." : "Mark a requirement delivered, then send it for the customer's sign-off."),
      waiting || (sc.pending && features.customerAccounts) ? h("button", { type: "button", class: e.unsent || !e.signOffRequestedAt ? "primary" : "", onclick: () => requestSignOff(e) },
        e.unsent ? "Send for sign-off" : e.signOffRequestedAt ? "Send a reminder" : waiting ? "Send for sign-off" : "Send the scope for agreement") : null,
      h("button", { type: "button", onclick: (ev) => makeDeck(e, ev.target) }, "Make scope review deck"));
  // Suggestions: the requirements the documents imply, to add in one click.
  const suggestBox = h("div", {});
  const suggest = async (ev) => {
    const b = ev && ev.target; const label = b && b.textContent;
    if (b) { b.disabled = true; b.textContent = "Reading the documents… up to a minute"; }
    try {
      const r = await api(`/api/engagements/${e.id}/requirements/suggest`, { method: "POST", body: {} });
      if (!r.suggestions.length) { suggestBox.replaceChildren(h("div", { class: "card small mute" }, e.documents ? "No new requirements found in the documents." : "Upload the statement of work first.")); return; }
      const rows = r.suggestions.map((x) => ({ x, on: h("input", { type: "checkbox", checked: true }), pri: h("select", {}, ...["must", "should", "could"].map((p) => h("option", { value: p, selected: p === x.priority }, p))) }));
      const add = async (ev2) => {
        ev2.target.disabled = true;
        let n = 0;
        for (const row of rows.filter((y) => y.on.checked)) {
          try { await api(`/api/engagements/${e.id}/requirements`, { method: "POST", body: { title: row.x.title, priority: row.pri.value, acceptance: row.x.acceptance || [], sourceDoc: row.x.source } }); n++; }
          catch (err) { toast(err.message); }
        }
        toast(`Added ${nItems(n, "requirement")} to the scope`); route();
      };
      suggestBox.replaceChildren(h("div", { class: "card suggestions" },
        h("div", { class: "row" }, h("b", { class: "grow" }, `${nItems(rows.length, "requirement")} the documents imply`), h("span", { class: "small mute" }, r.by === "rules" ? "read from the documents" : `by ${r.by}`)),
        h("table", {}, ...rows.map((y) => h("tr", {}, h("td", {}, y.on), h("td", {}, h("b", {}, y.x.title), (y.x.acceptance || []).length ? h("ul", { class: "acc" }, ...y.x.acceptance.map((a) => h("li", {}, a))) : null,
          h("div", { class: "small mute" }, "from " + y.x.source)), h("td", {}, y.pri)))),
        h("div", { class: "row" }, h("button", { type: "button", class: "primary", onclick: add }, "Add the ticked ones to the scope"),
          h("button", { type: "button", class: "linkish", onclick: () => suggestBox.replaceChildren() }, "Cancel"))));
    } catch (err) { toast(err.message); }
    finally { if (b && b.isConnected) { b.disabled = false; b.textContent = label; } }
  };
  const suggestRow = cust || !features.assistant ? "" : h("div", { class: "card row" }, h("span", { class: "grow small" }, "Let the assistant read the documents and list the requirements they imply. You choose which ones to add."),
    h("button", { type: "button", onclick: suggest }, "Suggest requirements from the documents"));
  if (!cust && sessionStorage.getItem("oprelease.suggest") === e.id) { sessionStorage.removeItem("oprelease.suggest"); setTimeout(() => suggest(), 0); }
  body.append(scopeCard, bar, suggestRow, suggestBox, features.customer ? "" : h("form", { class: "card formgrid", onsubmit: async (ev) => {
    ev.preventDefault();
    try { await api(`/api/engagements/${e.id}/requirements`, { method: "POST", body: { title: f.title.value, detail: f.detail.value, priority: f.priority.value,
      acceptance: f.acc.value.split("\n").map((x) => x.trim()).filter(Boolean) } }); route(); } catch (err) { toast(err.message); }
  } }, h("label", { class: "span2" }, "Business requirement", f.title), h("label", {}, "Priority", f.priority), h("label", { class: "span2" }, "Detail", f.detail),
    h("label", { class: "span2" }, "Acceptance criteria", f.acc), h("div", {}, h("button", { class: "primary" }, "Add requirement"))),
  h("div", { class: "card" }, h("p", { class: "small mute", style: "margin-top:0" }, ["Each sign-off is ", term("signed and tamper-proof", "Ed25519 signature over the exact wording"), ". Changing the wording cancels it and asks for a new sign-off."]),
    reqs.length ? h("table", {}, h("tr", {}, ...[cust ? null : "Id", "Requirement", "Priority", "Status", "Customer sign-off"].filter(Boolean).map((x) => h("th", {}, x))), ...rows)
      : h("div", { class: "empty" }, "No business requirements yet.")));
}

function msgView(m, e) {
  const mine = m.role === "user";
  const toScope = !mine && !features.customer && features.assistant && /requirement/i.test(m.text || "") && !m.deliverable;
  return h("div", { class: "msg " + (mine ? "me" : "ai") }, h("div", { class: "who small mute" }, mine ? personName(m.author) : `Assistant · ${m.mode === "offline" ? "offline search" : m.mode}`),
    h("div", { class: "bubble" }, m.text),
    m.sources && m.sources.length ? h("div", { class: "srcs" }, ...m.sources.map((s, i) => h("span", { class: "src", title: s.text.slice(0, 400) }, `${s.label || "D" + (i + 1)} · ${s.title}`))) : null,
    m.deliverable ? h("a", { class: "btn", href: engHref(e.id, "deliverables") }, "Review the draft →") : null,
    toScope ? h("a", { class: "btn", href: engHref(e.id, "requirements"), onclick: () => sessionStorage.setItem("oprelease.suggest", e.id) }, "Add requirements from the documents to the scope →") : null);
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
    const slow = setTimeout(() => { wait.firstChild.textContent = "Still thinking… the local model can take up to a minute, most of all for the first question."; }, 6000);
    try { const m = await api(`/api/engagements/${e.id}/chat`, { method: "POST", body: { question: text } }); wait.replaceWith(msgView(m, e)); }
    catch (err) { wait.replaceWith(h("div", { class: "msg ai" }, h("div", { class: "bubble" }, "Error: " + err.message))); }
    clearTimeout(slow); send.disabled = false; end();
  };
  const sugg = READY[e && e.stage] || READY.discovery;
  return { log, input, end, sugg: h("div", { class: "sugg" }, ...sugg.map((s) => h("button", { type: "button", onclick: () => ask(s) }, s))),
    form: h("form", { class: "row", onsubmit: (ev) => { ev.preventDefault(); ask(); } }, input, send) };
}

async function tabAssistant(body, e) {
  const [msgs, st, cp] = await Promise.all([api(`/api/engagements/${e.id}/chat`), api(`/api/assistant/status?engagement=${encodeURIComponent(e.id)}`),
    features.customer ? null : api("/api/ai/copilot").catch(() => null)]);
  const c = chatBox(e, msgs);
  body.append(h("div", { class: "card chat" },
    h("div", { class: "row" }, h("b", { class: "grow" }, "Engagement assistant"), aiBadge(st)),
    h("p", { class: "small mute", style: "margin:4px 0 8px" }, st.mode === "model" ? `Answers come from ${st.model} (${st.detail}) and cite the documents [D], requirements [R] and live delivery data [L] they use.`
      : "No local model is answering, so answers come from search and live data. Start Ollama and run `ollama pull llama3.1:8b` for written answers." + (st.model ? ` (${st.detail})` : "")),
    copilotLine(e, cp),
    c.log, c.sugg, c.form,
    h("p", { class: "small mute", style: "margin:6px 0 0" }, "The assistant is read-only. Anything it drafts waits for a signed sign-off on the Deliverables tab.")));
  c.end();
}

// copilotLine says whether GitHub Copilot answers on this engagement, and
// lets an admin turn it off when the customer's documents must stay local.
function copilotLine(e, cp) {
  if (!cp || !cp.selected) return "";
  const blocked = (cp.blockedEngagements || []).includes(e.id);
  const toggle = async (ev) => {
    ev.target.disabled = true;
    try { await api(`/api/engagements/${e.id}/copilot`, { method: "PUT", body: { blocked: !blocked } }); toast(blocked ? "GitHub Copilot allowed for this engagement" : "GitHub Copilot turned off for this engagement"); route(); }
    catch (err) { toast(err.message); ev.target.disabled = false; }
  };
  const text = blocked ? "GitHub Copilot is turned off for this engagement: its documents stay with the local model."
    : cp.connection ? `GitHub Copilot answers here as ${cp.connection.githubLogin}, under your own Copilot licence.`
    : "GitHub Copilot is on for this server, but you have not connected your GitHub account, so the local model answers for you.";
  return h("div", { class: "row small", style: "margin:4px 0 8px" }, h("span", { class: "grow mute" }, text),
    !blocked && !cp.connection ? h("a", { class: "btn", href: "#/settings" }, "Connect GitHub") : null,
    features.admin ? h("button", { type: "button", onclick: toggle }, blocked ? "Allow Copilot here" : "Turn Copilot off here") : null);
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
      if (what === "apply") { const r = await api(`/api/engagements/${e.id}/deliverables/${d.id}/apply`, { method: "POST", body: {} }); toast(`Committed to ${r.appliedBranch} for review`); }
      else if (what === "merge") {
        const open = (d.checks || []).filter((c) => /^(Not in the documents|Differs from the documents)/.test(c));
        const warn = open.length ? `\n\nStill open in the draft:\n- ${open.join("\n- ")}\n\nThe release fails its checks until these are fixed.` : "";
        if (!confirm(`Merge ${d.appliedBranch} into the main branch of ${repo(d)}? This starts a release.${warn}`)) return;
        await api(`/api/engagements/${e.id}/deliverables/${d.id}/merge`, { method: "POST", body: {} }); toast("Merged into main: the release has started");
      }
      else await api(`/api/engagements/${e.id}/deliverables/${d.id}/signoff`, { method: "POST", body: { decision, comment: decision === "reject" ? prompt("Why?") || "" : "" } });
      route();
    } catch (err) { toast(err.message); }
  };
  const repo = d => d.repo || (e.repos || [])[0];
  body.append(features.customer ? "" : h("div", { class: "card row" }, h("b", { class: "grow" }, "Draft from the business requirements"),
    h("button", { onclick: (ev) => draft("pipeline", ev) }, "Draft pipeline (.oprelease.yml)"), h("button", { onclick: (ev) => draft("golive-plan", ev) }, "Draft go-live plan")),
  ...(list.length ? list.map((d) => h("div", { class: "card" },
    h("div", { class: "row" }, h("b", { class: "grow" }, d.title), h("span", { class: "chip " + ({ draft: "queued", "signed-off": "succeeded", applied: "queued", merged: "succeeded", rejected: "failed" }[d.status] || "") },
      { applied: "in review", merged: "merged" }[d.status] || d.status)),
    h("div", { class: "small mute" }, `${d.kind === "pipeline" ? "Pipeline file" : "Go-live plan"} · drafted by ${d.generatedBy === "rules" ? "rules (no model)" : d.generatedBy} for ${personName(d.requestedBy)} · ${when(d.createdAt)}`,
      d.sources && d.sources.length ? " · traces to " + d.sources.join(", ") : ""),
    d.problems && d.problems.length ? h("div", { class: "probs" }, ...d.problems.map((p) => h("div", { class: "problem" }, h("span", { class: "chip failed" }, "problem"), p)))
      : d.kind === "pipeline" ? h("div", { class: "small", style: "margin-top:6px" }, h("span", { class: "chip succeeded" }, "valid"), " checked against the pipeline schema and module catalog") : null,
    d.checks && d.checks.length ? h("div", { class: "checks" }, h("div", { class: "small mute" }, "Checked against the documents"),
      ...d.checks.map((c) => { const warn = /^(Not in the documents|Differs from the documents)/.test(c);
        return h("div", { class: "small check" + (warn ? " warn" : "") }, h("span", { class: warn ? "lock no" : "lock" }, warn ? "!" : "✓"), " ", c); })) : null,
    d.kind === "golive-plan" ? mdView(d.content) : h("pre", {}, d.content),
    d.signOff ? h("div", { class: "small" }, h("span", { class: "lock" }, "✓"), ` ${d.signOff.decision === "approve" ? "Signed off" : "Rejected"} by ${personName(d.signOff.by)} · ${when(d.signOff.at)} · `, term("fingerprint", "content digest"), " ", h("code", {}, short(d.digest, 12))) : null,
    d.appliedBranch ? h("div", { class: "small" }, "Committed for review to ", h("a", { href: `#/repos/${repo(d)}?ref=${encodeURIComponent(d.appliedBranch)}` }, `${repo(d)} · ${d.appliedBranch}`), " at ", h("code", {}, short(d.appliedCommit, 8))) : null,
    d.mergedCommit ? h("div", { class: "small" }, h("span", { class: "lock" }, "✓"), ` Merged into main by ${personName(d.mergedBy)} at `, h("code", {}, short(d.mergedCommit, 8)), ". ", h("a", { href: "#/runs" }, "See the release run")) : null,
    h("div", { class: "row", style: "margin-top:8px" },
      d.status === "draft" && d.requestedBy === me ? h("span", { class: "small mute" }, "You asked for this draft, so someone else signs it off.") : null,
      d.status === "draft" && d.requestedBy !== me ? [h("button", { class: "primary", disabled: !!(d.problems && d.problems.length), onclick: () => act(d, "signoff", "approve") }, "Sign off"),
        h("button", { class: "danger", onclick: () => act(d, "signoff", "reject") }, "Reject")] : null,
      d.status === "signed-off" && !features.customer ? h("button", { class: "primary", onclick: () => act(d, "apply") }, `Commit to ${repo(d)} for review`) : null,
      d.status === "applied" && !features.customer ? [h("a", { class: "btn", href: `#/repos/${repo(d)}?ref=${encodeURIComponent(d.appliedBranch)}` }, "Review the change"),
        h("button", { class: "primary", onclick: () => act(d, "merge") }, "Merge into main")] : null)))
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
  body.append(h("div", { class: "card" },
    h("div", { class: "row" }, h("b", { class: "grow" }, "Engagement map"),
      h("a", { class: "btn", href: exHref({ type: "engagement", id: e.id }) }, "Open in Data explorer (history, properties)")),
    h("p", { class: "small mute", style: "margin:2px 0 0" }, "Where the work comes from on the left, what delivers it on the right. Point at a record to see what it is linked to; click it to open its history."),
    engagementMap(sub, e)));
}

// MAP_LANES groups the engagement's records: the customer, their documents
// and the agreed scope on the left; deliverables, code, environments and
// people on the right.
const MAP_LANES = [["left", "customer", "Customer"], ["left", "document", "Documents"], ["left", "requirement", "Scope"],
  ["right", "deliverable", "Deliverables"], ["right", "repository", "Code"], ["right", "environment", "Environments"], ["right", "person", "People"]];

// engagementMap draws the engagement in the middle and its records in
// labelled lanes, so no label sits on another. One line joins the
// engagement to each lane. Pointing at (or tabbing to) a record draws its
// own links and fades everything it is not linked to.
function engagementMap(sub, e) {
  const NS = "http://www.w3.org/2000/svg";
  const key = (r) => r.type + "\u0000" + r.id;
  const rootKey = key(sub.root);
  const links = new Map();
  const link = (a, b, rel) => (links.get(a) || links.set(a, []).get(a)).push({ k: b, rel });
  for (const l of sub.links) { const a = key(l.from), b = key(l.to); if (a !== b) { link(a, b, l.rel); link(b, a, l.rel); } }
  const team = new Set(e.team || []), sponsors = new Set(e.sponsors || []);
  const name = (o) => (o.type === "person" ? personName(o.label || o.id) : lbl(o.label));
  const note = (o) => o.type !== "person" ? "" : sponsors.has(o.id) || sponsors.has(o.label) ? "customer sponsor" : team.has(o.id) || team.has(o.label) ? "delivery team" : "";
  const chips = new Map(), lanes = [];
  const svg = document.createElementNS(NS, "svg");
  svg.setAttribute("class", "emlines"); svg.setAttribute("aria-hidden", "true");
  const root = sub.objects.find((o) => key(o) === rootKey) || { type: "engagement", label: e.name };
  const center = h("div", { class: "emcenter" }, dot("engagement"), h("b", {}, e.name), h("div", { class: "small mute" }, `${e.customer} · ${e.stage}`));
  const wrap = h("div", { class: "emap" }, svg);
  const col = (side) => h("div", { class: "emcol " + side }, ...MAP_LANES.filter((l) => l[0] === side).map(([, type, title]) => {
    const os = sub.objects.filter((o) => o.type === type && key(o) !== rootKey).sort((a, b) => name(a).localeCompare(name(b)));
    const lane = h("div", { class: "emlane", style: `--c:${TYPE_COLORS[type]}` },
      h("h4", {}, dot(type), title, h("span", { class: "emcount" }, String(os.length))),
      h("div", { class: "emchips" }, ...(os.length ? os.map((o) => {
        const k = key(o), n = note(o);
        const c = h("a", { class: "emchip", href: exHref({ type: o.type, id: o.id }), style: `--c:${TYPE_COLORS[type]}`, title: `${o.type}: ${o.label}` },
          dot(type), h("span", { class: "t" }, name(o)), n ? h("small", {}, n) : null);
        c.addEventListener("mouseenter", () => focus(k)); c.addEventListener("mouseleave", () => focus(null));
        c.addEventListener("focus", () => focus(k)); c.addEventListener("blur", () => focus(null));
        chips.set(k, c);
        return c;
      }) : [h("span", { class: "small mute" }, "none yet")])));
    lanes.push([side, type, lane]);
    return lane;
  }));
  wrap.append(col("left"), center, col("right"));
  let active = null;
  const path = (d, color, cls) => { const p = document.createElementNS(NS, "path"); p.setAttribute("d", d); p.setAttribute("stroke", color); p.setAttribute("class", cls); svg.append(p); };
  const curve = (x1, y1, x2, y2) => { const dx = Math.max(40, Math.abs(x2 - x1) / 2) * Math.sign(x2 - x1 || 1); return `M${x1} ${y1}C${x1 + dx} ${y1},${x2 - dx} ${y2},${x2} ${y2}`; };
  function draw() {
    if (!wrap.isConnected) return;
    const W = wrap.getBoundingClientRect(), box = (el) => { const r = el.getBoundingClientRect(); return { l: r.left - W.left, r: r.right - W.left, t: r.top - W.top, b: r.bottom - W.top, y: (r.top + r.bottom) / 2 - W.top, x: (r.left + r.right) / 2 - W.left }; };
    svg.replaceChildren(); svg.setAttribute("viewBox", `0 0 ${W.width} ${W.height}`);
    const c = box(center), wide = W.width >= 760;
    if (wide) for (const [side, type, lane] of lanes) { const b = box(lane); side === "left" ? path(curve(c.l, c.y, b.r, b.y), TYPE_COLORS[type], "lane") : path(curve(c.r, c.y, b.l, b.y), TYPE_COLORS[type], "lane"); }
    if (!active) return;
    const a = active === rootKey ? center : chips.get(active); if (!a) return;
    const A = box(a);
    for (const { k } of links.get(active) || []) {
      const t = k === rootKey ? center : chips.get(k); if (!t) continue;
      const B = box(t), o = chips.get(k) ? sub.objects.find((x) => key(x) === k) : root;
      const fromRight = B.x > A.x;
      path(curve(fromRight ? A.r : A.l, A.y, fromRight ? B.l : B.r, B.y), TYPE_COLORS[o.type] || "#888", "hot");
    }
  }
  function focus(k) {
    active = k;
    wrap.classList.toggle("focus", !!k);
    const near = new Set(k ? [k, ...(links.get(k) || []).map((x) => x.k)] : []);
    for (const [ck, c] of chips) c.classList.toggle("on", near.has(ck));
    center.classList.toggle("on", near.has(rootKey));
    draw();
  }
  center.addEventListener("mouseenter", () => focus(rootKey)); center.addEventListener("mouseleave", () => focus(null));
  if (window.ResizeObserver) new ResizeObserver(() => draw()).observe(wrap);
  let tries = 0;
  requestAnimationFrame(function wait() { if (wrap.isConnected) draw(); else if (tries++ < 120) requestAnimationFrame(wait); });
  return wrap;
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
    h("span", { class: "mute small grow" }, `${nItems(ev.signOffs.length, "signed decision")} · ${nItems(ev.outstanding.length, "requirement")} without sign-off · ${nItems(ev.audit.length, "audit entry", "audit entries")} · generated ${when(ev.generatedAt)}`),
    h("a", { class: "btn primary", href: `/api/engagements/${e.id}/evidence?download=1` }, "Download evidence pack (JSON file)")),
  h("div", { class: "card" }, h("b", {}, "Customer sign-offs"), so.length ? h("table", {}, h("tr", {}, ...["Kind", "Item", "Decision", "By", "Signature"].map((x) => h("th", {}, x))), ...so) : h("div", { class: "mute small" }, "None yet.")),
  h("div", { class: "card" }, h("b", {}, "Deployment approvals"), deps.length ? h("table", {}, h("tr", {}, ...["Repository", "Environment", "Commit", "Status", "Approved by"].map((x) => h("th", {}, x))), ...deps) : h("div", { class: "mute small" }, "No deployments yet.")),
  h("div", { class: "card" }, h("b", {}, term("Signed policy checks", "signed policy attestations")), runs.length ? h("table", {}, h("tr", {}, ...["Run", "Environment", "Status", "Policies", "Signed bundle"].map((x) => h("th", {}, x))), ...runs) : h("div", { class: "mute small" }, "No signed bundles yet.")),
  h("div", { class: "card" }, h("b", {}, "Audit trail"), h("table", {}, ...ev.audit.slice().reverse().map((a) => h("tr", {}, h("td", { class: "mono small" }, "#" + a.seq), h("td", { class: "small" }, when(a.time)),
    h("td", {}, h("b", {}, a.kind)), h("td", { class: "small" }, a.holder || (a.detail && a.detail.actor) || ""), h("td", {}, h("code", { class: "mute" }, short(a.hash, 10))))))));
}

// mdView shows a Markdown document (a drafted plan) as formatted text:
// headings, paragraphs, lists, task boxes, tables and bold. Text goes
// through textContent only.
function mdView(src) {
  const inline = (t) => t.split(/\*\*/).map((part, i) => (i % 2 ? h("b", {}, part) : part.replace(/__/g, "")));
  const out = []; let list = null, table = null, para = [];
  const flush = () => {
    if (para.length) { out.push(h("p", {}, ...inline(para.join(" ")))); para = []; }
    if (list) { out.push(list); list = null; }
    if (table) { out.push(h("div", { class: "tablewrap" }, table)); table = null; }
  };
  for (const raw of String(src || "").split("\n")) {
    const line = raw.replace(/\s+$/, "");
    let m;
    if (!line.trim()) { flush(); continue; }
    if ((m = line.match(/^(#{1,4})\s+(.*)$/))) { flush(); out.push(h("h" + Math.min(6, m[1].length + 2), {}, ...inline(m[2]))); continue; }
    if (/^\s*\|/.test(line)) {
      if (/^\s*\|[\s:|-]+\|\s*$/.test(line)) continue;
      const cells = line.trim().replace(/^\||\|$/g, "").split("|").map((c) => c.trim());
      if (!table) { if (para.length || list) flush(); table = h("table", {}, h("tr", {}, ...cells.map((c) => h("th", {}, ...inline(c))))); }
      else table.append(h("tr", {}, ...cells.map((c) => h("td", {}, ...inline(c)))));
      continue;
    }
    if ((m = line.match(/^\s*(?:[-*+]|(\d+)[.)])\s+(?:\[([ xX])\]\s+)?(.*)$/))) {
      if (para.length || table) flush();
      if (!list) list = h(m[1] ? "ol" : "ul", { class: "md" });
      list.append(h("li", { class: m[2] == null ? "" : m[2].trim() ? "done" : "todo" }, m[2] == null ? null : h("span", { class: "box" }, m[2].trim() ? "☑ " : "☐ "), ...inline(m[3])));
      continue;
    }
    if (list || table) flush();
    para.push(line.trim());
  }
  flush();
  return h("div", { class: "mdview" }, ...out);
}
