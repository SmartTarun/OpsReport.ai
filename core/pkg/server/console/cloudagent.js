// Cloud agent tab on an engagement: hosting advice from the BRD (with an
// email to the customer), security / vulnerability / cost / anomaly scans
// with a signed report, questions over the engagement's documents, and the
// agent's memory. Uses h(), api(), toast(), when(), personName() from
// app.js. Values go through textContent only.
"use strict";

const caMoney = (v, cur) => `${(v || 0).toLocaleString(undefined, { minimumFractionDigits: 2, maximumFractionDigits: 2 })} ${cur || "USD"}`;
const sevChip = (s) => h("span", { class: "chip " + ({ critical: "failed", high: "failed", medium: "queued", low: "", info: "" }[s] || "") }, s);
const readFileB64 = (f) => new Promise((res, rej) => { const r = new FileReader(); r.onload = () => res(String(r.result).split(",")[1] || ""); r.onerror = rej; r.readAsDataURL(f); });
const readFileText = (f) => new Promise((res, rej) => { const r = new FileReader(); r.onload = () => res(String(r.result)); r.onerror = rej; r.readAsText(f); });

async function tabCloudAgent(body, e) {
  if (features.customer) {
    body.append(h("div", { class: "card empty" }, "The cloud agent is used by the delivery team. Its recommendations reach you as emails and documents to review."));
    return;
  }
  const base = `/api/engagements/${e.id}/cloud-agent/`;
  const [st, docs] = await Promise.all([api(base + "status"), api(`/api/engagements/${e.id}/documents`)]);
  const out = h("div", {});
  const modelLine = st.model.mode === "model" ? `Explanations and emails are written by ${st.model.model}${st.model.detail ? " (" + st.model.detail.replace(/\.$/, "") + ")" : ""}.`
    : "No model is answering, so text comes from templates. Every check, estimate and score is the same either way: they are rules, not AI.";

  // ---- 1. BRD -> hosting advice
  const pick = h("select", {}, h("option", { value: "" }, "Pick a document…"),
    ...docs.map((d) => h("option", { value: d.id, selected: /brd|requirement/i.test(d.name) || d.category === "requirements" }, d.name)));
  const file = h("input", { type: "file", accept: ".pdf,.docx,.md,.txt" });
  const refine = h("input", { type: "checkbox" });
  const advise = async (ev) => {
    ev.target.disabled = true;
    try {
      const req = file.files[0] ? { name: file.files[0].name, base64: await readFileB64(file.files[0]) } : { documentId: pick.value };
      req.refine = refine.checked;
      if (!req.base64 && !req.documentId) throw new Error("Pick a document or choose a file");
      showAdvice(out, e, base, await api(base + "advise", { method: "POST", body: req }));
    } catch (err) { toast(err.message); }
    ev.target.disabled = false;
  };

  // ---- 2. scan
  const plans = h("input", { type: "file", multiple: true, accept: ".json" });
  const scanners = h("input", { type: "file", multiple: true, accept: ".json,.sarif" });
  const series = h("input", { type: "file", accept: ".json" });
  const envName = h("input", { value: "prod", size: 8 });
  const prod = h("input", { type: "checkbox", checked: true });
  // The plan the pipeline already made for a release: no Terraform by hand.
  const rels = h("select", {}, h("option", { value: "" }, "a release's plan…"));
  if (features.lifecycles) api("/api/releases").then((rs) => {
    const mine = new Set((e.repos || []).map((x) => x.replace(/^hosted:/, "")));
    rs.filter((r) => mine.has(r.repo.replace(/^hosted:/, ""))).reverse().slice(0, 20)
      .forEach((r) => rels.append(h("option", { value: r.id }, `${r.id} · ${r.repo.replace(/^hosted:/, "")} · ${r.commit.slice(0, 7)}`)));
  }).catch(() => {});
  const scan = async (ev) => {
    ev.target.disabled = true;
    try {
      const body = { environment: { name: envName.value, production: prod.checked }, plans: {}, scanners: [] };
      if (rels.value) body.release = rels.value;
      for (const f of plans.files) body.plans[f.name.replace(/\.json$/, "")] = JSON.parse(await readFileText(f));
      for (const f of scanners.files) body.scanners.push({ name: f.name, data: JSON.parse(await readFileText(f)) });
      if (series.files[0]) body.series = JSON.parse(await readFileText(series.files[0]));
      if (!body.release && !Object.keys(body.plans).length && !body.scanners.length) throw new Error("Choose a release, a Terraform plan (terraform show -json) or a scanner report");
      showScan(out, e, base, await api(base + "scan", { method: "POST", body }));
    } catch (err) { toast(err.message); }
    ev.target.disabled = false;
  };

  // ---- 3. ask
  const q = h("input", { type: "search", class: "grow", placeholder: "Ask about this engagement's documents, e.g. What RPO did the customer ask for?" });
  const ask = async (ev) => {
    ev.preventDefault();
    try {
      const a = await api(base + "ask", { method: "POST", body: { question: q.value } });
      out.replaceChildren(h("div", { class: "card" }, h("b", {}, "Answer"), h("p", { style: "white-space:pre-wrap" }, a.answer),
        ...(a.sources || []).map((s) => h("div", { class: "hit" }, h("b", {}, `[${s.label}] ${s.doc}`), h("div", { class: "small" }, s.text.slice(0, 400))))));
    } catch (err) { toast(err.message); }
  };

  body.append(
    h("div", { class: "card" }, h("div", { class: "row" }, h("b", { class: "grow" }, "Cloud agent"), aiBadge(st.model)),
      h("p", { class: "small mute", style: "margin:4px 0 0" }, modelLine, " The agent is read-only: it never changes infrastructure or sends email.")),
    h("div", { class: "card" }, h("b", {}, "1. Hosting advice from the BRD"),
      h("p", { class: "small mute" }, "Reads the requirements (load, availability, regions, compliance, budget, stack) and recommends the cloud, architecture and region, with a monthly estimate for AWS, Azure and Google Cloud and ways to pay less."),
      h("div", { class: "row" }, pick, h("span", { class: "mute small" }, "or"), file,
        h("label", { class: "small" }, refine, " let the AI fill gaps (marked for checking)"), h("button", { class: "primary", onclick: advise }, "Recommend hosting"))),
    h("div", { class: "card" }, h("b", {}, "2. Security, vulnerability, cost and anomaly scan"),
      h("p", { class: "small mute" }, "Terraform plan or state JSON for AWS, Azure or GCP; optional Trivy, Grype or SARIF (Checkov, tfsec) reports; optional metric series. The report is signed so it can go into the release bundle."),
      h("div", { class: "row" }, h("label", { class: "small" }, "Release ", rels), h("span", { class: "mute small" }, "or"), h("label", { class: "small" }, "Plans ", plans), h("label", { class: "small" }, "Scanner reports ", scanners), h("label", { class: "small" }, "Metrics ", series)),
      h("div", { class: "row" }, h("label", { class: "small" }, "Environment ", envName), h("label", { class: "small" }, prod, " production"), h("button", { class: "primary", onclick: scan }, "Scan"))),
    h("form", { class: "card row", onsubmit: ask }, q, h("button", {}, "Ask")),
    out,
    h("details", { class: "card", ontoggle: async (ev) => { if (ev.target.open) memory(ev.target.querySelector(".mem"), base); } },
      h("summary", {}, h("b", {}, "Agent memory for this engagement")), h("div", { class: "mem" })));
}

function showAdvice(out, e, base, adv) {
  const r = adv.requirements || {};
  const fld = (label, f) => f ? h("tr", {}, h("td", {}, label), h("td", {}, f.value), h("td", { class: "small mute" }, (f.source || "").startsWith("model") ? "from AI, check: " + (f.evidence || "") : f.evidence || "")) : null;
  const list = (label, fs) => fs && fs.length ? h("tr", {}, h("td", {}, label), h("td", {}, fs.map((x) => x.value).join(", ")), h("td", {})) : null;
  const opt = (o, i) => h("div", { class: "card" + (i === 0 ? " pick" : "") },
    h("div", { class: "row" }, h("b", { class: "grow" }, `${i === 0 ? "Recommended: " : ""}${o.label} · ${o.pattern} · ${o.region}`),
      h("span", {}, caMoney(o.monthly, adv.currency), " on demand · ", h("b", {}, caMoney(o.monthlyOptimized, adv.currency)), " after savings")),
    o.why && o.why.length ? h("div", { class: "small" }, "Why: " + o.why.join("; ")) : null,
    h("table", {}, h("tr", {}, ...["Role", "Service", "Size", "N", "Monthly"].map((x) => h("th", {}, x))),
      ...o.components.map((c) => h("tr", {}, h("td", {}, c.role), h("td", {}, c.service), h("td", { class: "small" }, c.size || ""), h("td", {}, c.count), h("td", {}, caMoney(c.monthly, adv.currency))))),
    h("div", { class: "small", style: "margin-top:6px" }, h("b", {}, "Ways to save"),
      h("ul", {}, ...o.savings.map((s) => h("li", {}, h("b", {}, s.title), ": ", s.detail, s.monthly ? ` (about ${caMoney(s.monthly, adv.currency)} a month)` : "")))),
    o.watchOuts && o.watchOuts.length ? h("div", { class: "small mute" }, "Watch out: " + o.watchOuts.join("; ")) : null);
  out.replaceChildren(
    h("div", { class: "card" }, h("b", {}, "Recommendation"), h("p", {}, adv.summary),
      adv.model ? h("div", { class: "small mute" }, "Written by " + adv.model + "; the numbers are rule-based.") : null,
      emailButton(out, base, { kind: "hosting", advice: adv }, e)),
    h("details", { class: "card" }, h("summary", {}, h("b", {}, "What the agent read in " + (r.document || "the document"))),
      h("table", {}, fld("Application", r.application), fld("Users", r.users), fld("Peak requests/s", r.peakRps), fld("Availability %", r.availability),
        fld("RTO", r.rto), fld("RPO", r.rpo), list("Regions", r.regions), list("Compliance", r.compliance), list("Preferred cloud", r.preferredClouds),
        fld("Budget a month", r.budgetMonthly), fld("Database", r.database), fld("Data (GB)", r.storageGb), fld("Peak event", r.peakEvent), list("Stack", r.stack), fld("Go-live", r.goLive)),
      r.missing && r.missing.length ? h("p", { class: "small" }, h("b", {}, "Not in the document: "), r.missing.join("; ")) : null,
      h("p", { class: "small mute" }, "Sizing assumptions: " + (adv.sizing.assumptions || []).join("; ") + ".")),
    ...adv.options.map(opt),
    h("p", { class: "small mute" }, adv.priceSource));
}

function showScan(out, e, base, res) {
  const r = res.report, s = r.summary;
  const sec = s.security || {}, vul = s.vulnerabilities || {};
  const accept = (f) => async (ev) => {
    const reason = prompt(`Accept the risk "${f.title}" on ${f.resource}? Give the reason (it is kept in the agent's memory):`);
    if (!reason) return;
    try { await api(base + "accept", { method: "POST", body: { findingId: f.id, reason } }); toast("Risk accepted: the next scan will not fail on it"); ev.target.disabled = true; }
    catch (err) { toast(err.message); }
  };
  out.replaceChildren(
    h("div", { class: "card" },
      h("div", { class: "row" }, h("b", { class: "grow" }, `Score ${r.score}/100 · ${r.resources} resources · ${(r.clouds || []).join(", ")}`),
        h("span", { class: "chip " + (res.gate.pass ? "succeeded" : "failed") }, res.gate.pass ? "gate passes" : "gate fails")),
      h("div", { class: "kpis" }, kpi((sec.critical || 0) + (sec.high || 0), "high or critical security"), kpi((vul.critical || 0) + (vul.high || 0), "high or critical vulnerabilities"),
        kpi(caMoney(s.monthlySavings, s.currency), "savings a month"), kpi(s.anomalies, "anomaly|anomalies"), kpi(s.new || 0, "new since last scan"), kpi(s.resolved || 0, "fixed since last scan")),
      res.gate.reasons && res.gate.reasons.length ? h("ul", { class: "small" }, ...res.gate.reasons.slice(0, 8).map((x) => h("li", {}, x))) : null,
      h("div", { class: "small mute" }, "Report ", h("code", {}, res.digest || ""), res.envelope ? " · signed" : " · unsigned"),
      h("div", { class: "row" }, emailButton(out, base, { kind: "scan", report: r }, e),
        h("button", { type: "button", onclick: () => download(`cloud-agent-${r.environment.name || "report"}.json`, res.envelope || r) }, res.envelope ? "Download signed report" : "Download report"))),
    res.vulnerabilities ? vulnCard(res) : null,
    h("div", { class: "card" }, h("table", {}, h("tr", {}, ...["Severity", "Type", "Finding", "Resource", "Fix", "Saves/month", ""].map((x) => h("th", {}, x))),
      ...r.findings.map((f) => h("tr", {}, h("td", {}, sevChip(f.severity), f.new ? h("span", { class: "chip queued" }, "new") : null), h("td", { class: "small" }, f.category),
        h("td", {}, h("b", {}, f.title), h("div", { class: "small mute" }, f.detail)), h("td", { class: "small" }, h("code", {}, f.resource || "")),
        h("td", { class: "small" }, f.fix), h("td", {}, f.monthlySaving ? caMoney(f.monthlySaving, s.currency) : ""),
        h("td", {}, f.accepted ? h("span", { class: "chip", title: "accepted by " + f.acceptedBy }, "accepted")
          : f.category === "security" || f.category === "vulnerability" ? h("button", { type: "button", onclick: accept(f) }, "Accept risk") : null))))));
}

function emailButton(out, base, req, e) {
  return h("button", { type: "button", onclick: async (ev) => {
    ev.target.disabled = true;
    try {
      const to = prompt("Who is the email for? (their first name)", "") || "";
      const m = await api(base + "email", { method: "POST", body: { ...req, to, customer: e.customer } });
      const subj = h("input", { value: m.subject, class: "grow" });
      const text = h("textarea", { rows: 14, style: "width:100%" }, m.body);
      out.prepend(h("div", { class: "card" }, h("div", { class: "row" }, h("b", { class: "grow" }, "Draft email"), m.model ? h("span", { class: "small mute" }, "written by " + m.model) : h("span", { class: "small mute" }, "template")),
        h("div", { class: "row" }, h("span", {}, "Subject"), subj), text,
        h("div", { class: "row" }, h("button", { type: "button", onclick: () => { navigator.clipboard.writeText(`Subject: ${subj.value}\n\n${text.value}`); toast("Copied: paste it into your email"); } }, "Copy"),
          h("a", { class: "btn", href: `mailto:?subject=${encodeURIComponent(subj.value)}&body=${encodeURIComponent(text.value)}` }, "Open in your email app"),
          h("span", { class: "small mute" }, "Review it first. The agent never sends email."))));
    } catch (err) { toast(err.message); }
    ev.target.disabled = false;
  } }, "Draft email to the customer");
}

// The vulnerability report: SLA, overdue items and the upgrades that close the most.
function vulnCard(res) {
  const v = res.vulnerabilities, env = v.environment || "report";
  const day = (t) => t && !t.startsWith("0001") ? new Date(t).toLocaleDateString(undefined, { day: "numeric", month: "short", year: "numeric" }) : "-";
  return h("div", { class: "card" },
    h("div", { class: "row" }, h("b", { class: "grow" }, "Vulnerability report"),
      v.overdue ? h("span", { class: "chip failed" }, `${v.overdue} overdue`) : h("span", { class: "chip succeeded" }, "nothing overdue")),
    h("div", { class: "kpis" }, kpi(v.total, "open"), kpi((v.bySeverity.critical || 0), "critical"), kpi((v.bySeverity.high || 0), "high"),
      kpi(v.fixable, "fix available"), kpi(v.noFix, "no fix yet"), kpi(v.accepted, "accepted risk|accepted risks")),
    h("p", { class: "small mute" }, `Days to fix from first seen: critical ${v.slaDays.critical}, high ${v.slaDays.high}, medium ${v.slaDays.medium}, low ${v.slaDays.low}.`),
    v.upgrades.length ? h("div", {}, h("b", {}, "Fix first"), h("table", {}, h("tr", {}, ...["Package", "From", "To", "Closes", "Worst"].map((x) => h("th", {}, x))),
      ...v.upgrades.slice(0, 8).map((u) => h("tr", {}, h("td", {}, h("code", {}, u.package)), h("td", {}, u.from || ""), h("td", {}, u.to), h("td", {}, String(u.fixes)), h("td", {}, sevChip(u.worst)))))) : null,
    h("table", {}, h("tr", {}, ...["ID", "Severity", "Package or check", "First seen", "Due", "Status"].map((x) => h("th", {}, x))),
      ...v.items.slice(0, 25).map((it) => h("tr", {}, h("td", {}, h("code", {}, it.id)), h("td", {}, sevChip(it.severity)),
        h("td", { class: "small" }, (it.kind !== "package" && it.where && it.where[0]) || [it.package, it.installed].filter(Boolean).join(" ") || it.kind), h("td", { class: "small" }, day(it.firstSeen)), h("td", { class: "small" }, day(it.dueBy)),
        h("td", {}, it.accepted ? h("span", { class: "chip" }, "accepted") : it.overdue ? h("span", { class: "chip failed" }, "overdue") : it.new ? h("span", { class: "chip queued" }, "new") : "open")))),
    v.items.length > 25 ? h("div", { class: "small mute" }, `and ${v.items.length - 25} more in the download`) : null,
    h("div", { class: "row" },
      h("button", { type: "button", onclick: () => downloadText(`vulnerability-report-${env}.md`, res.vulnerabilityMarkdown, "text/markdown") }, "Download vulnerability report"),
      res.vulnerabilityEnvelope ? h("button", { type: "button", onclick: () => download(`vulnerability-report-${env}.signed.json`, res.vulnerabilityEnvelope) }, "Download signed copy") : null));
}

function downloadText(name, text, type) {
  const a = h("a", { href: URL.createObjectURL(new Blob([text], { type })), download: name });
  document.body.append(a); a.click(); a.remove();
}

function download(name, obj) {
  const a = h("a", { href: URL.createObjectURL(new Blob([JSON.stringify(obj, null, 2)], { type: "application/json" })), download: name });
  document.body.append(a); a.click(); a.remove();
}

async function memory(el, base) {
  try {
    const es = await api(base + "memory");
    const what = (x) => {
      const b = x.body || {};
      switch (x.kind) {
        case "scan": return `Scan of ${b.environment && b.environment.name || "an environment"}: score ${b.score}`;
        case "advice": return `Hosting advice: ${b.recommended}`;
        case "email": return `Email drafted: ${b.subject}`;
        case "accept": return `Accepted risk ${b.findingId}: ${b.reason}`;
        case "revoke": return `Withdrew acceptance of ${b.findingId}`;
        case "note": return b.text;
      }
      return x.kind;
    };
    const note = h("input", { class: "grow", placeholder: "Tell the agent something to remember, e.g. prod must stay in eu-west-2" });
    el.replaceChildren(
      h("form", { class: "row", onsubmit: async (ev) => { ev.preventDefault(); try { await api(base + "memory/notes", { method: "POST", body: { text: note.value } }); toast("Remembered"); memory(el, base); } catch (err) { toast(err.message); } } }, note, h("button", {}, "Remember")),
      es.length ? h("table", {}, ...es.map((x) => h("tr", {}, h("td", { class: "small mute" }, when(x.at)), h("td", { class: "small" }, personName(x.actor)), h("td", {}, what(x)))))
        : h("div", { class: "empty" }, "Nothing yet."),
      h("p", { class: "small mute" }, "Memory is kept per engagement in the server's database, append-only and hash-chained, so any edit outside the agent is detected."));
  } catch (err) { el.replaceChildren(h("div", { class: "mute" }, err.message)); }
}
