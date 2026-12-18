// Dashboard: every customer engagement's requirements, sign-offs, waiting
// approvals and cost on one page. Read only; each item opens the page where
// it is worked on. Uses h(), api(), page(), short(), when() from app.js and
// engHref(), stageChip(), golive(), kpi() from fde.js.
"use strict";

const STORY_STATUS = [["proposed", "proposed"], ["agreed", "agreed"], ["in-progress", "in progress"], ["delivered", "delivered"], ["signed-off", "signed off"]];
const AGREEMENT_STATE = { invalid: ["signature invalid", "failed"], waiting: ["waiting for sign-off", "queued"], rejected: ["sent back", "failed"], "on-file": ["on file", ""], signed: ["signed", "succeeded"] };
const AGREEMENT_KIND = { sow: ["Statement of work", "documents"], requirement: ["Story", "requirements"], deliverable: ["Deliverable", "deliverables"] };
const DASH_ROWS = 6; // longer lists link to the full page
let dashCustomer = "";

const ditem = (href, text, sub, ...chips) => h("a", { class: "ditem", href }, h("span", { class: "grow" }, text, sub ? h("div", { class: "small mute" }, sub) : null), ...chips);
const dhead = (title, count, href, link) => h("h3", {}, title, h("span", { class: "mute" }, count), href ? h("a", { href }, link) : null);
const money = (n, cur) => `${cur} ${n.toLocaleString(undefined, { maximumFractionDigits: 2 })}`;
const plural = (n, one, many) => `${n} ${n === 1 ? one : many}`;

function dashStories(b) {
  const n = b.stories.length, used = STORY_STATUS.filter(([k]) => b.storyCounts[k]);
  // Unfinished must-haves first, finished stories last.
  const rank = (s) => (s.status === "signed-off" ? 10 : 0) + ["must", "should", "could"].indexOf(s.priority);
  const list = b.stories.slice().sort((x, y) => rank(x) - rank(y));
  return h("section", {}, dhead("Requirements", n, engHref(b.id, "requirements"), n > DASH_ROWS ? `See all ${n}` : "Open"),
    n ? [h("div", { class: "sbar", role: "img", "aria-label": used.map(([k, l]) => `${b.storyCounts[k]} ${l}`).join(", ") },
      ...used.map(([k]) => h("i", { class: "s-" + k, style: `flex:${b.storyCounts[k]}` }))),
    h("div", { class: "skey" }, ...used.map(([k, l]) => h("span", {}, h("i", { class: "s-" + k }), `${b.storyCounts[k]} ${l}`))),
    ...list.slice(0, DASH_ROWS).map((s) => ditem(engHref(b.id, "requirements"), s.title, (STORY_STATUS.find(([k]) => k === s.status) || [0, s.status])[1],
      h("span", { class: "chip pri-" + s.priority }, s.priority)))]
      : h("div", { class: "mute small" }, "No requirements yet."));
}

function dashAgreements(b) {
  const n = b.agreements.length;
  return h("section", {}, dhead("Signed documents and sign-offs", n, engHref(b.id, "evidence"), n > DASH_ROWS ? "See all sign-offs" : "Evidence"),
    b.agreements.some((a) => a.kind === "sow") ? null : h("div", { class: "small mute", style: "margin-bottom:6px" }, "No statement of work uploaded. ", h("a", { href: engHref(b.id, "documents") }, "Add it")),
    ...b.agreements.slice(0, DASH_ROWS).map((a) => {
      const [label, cls] = AGREEMENT_STATE[a.state] || [a.state, ""], [kind, tab] = AGREEMENT_KIND[a.kind];
      const sub = a.by ? `${kind} · ${a.by}, ${new Date(a.at).toLocaleDateString()}` : a.state === "on-file" ? `${kind} · added ${new Date(a.at).toLocaleDateString()}` : kind;
      return ditem(engHref(b.id, tab), a.title, sub, h("span", { class: "chip " + cls }, label));
    }));
}

function dashDelivery(b) {
  const repo = (r) => r.replace(/^hosted:/, "");
  return h("section", {}, dhead("Approvals waiting", b.approvals.length, features.lifecycles ? "#/approvals" : null, "Open"),
    b.approvals.length ? b.approvals.map(({ deployment: d, canDecide }) => ditem("#/approvals", `${repo(d.repo)} @ ${short(d.commit, 7)} into ${d.environment}`,
      `${(d.approvers || []).length} of ${d.requiredApprovals} approvals` + (canDecide ? "" : " · needs someone else"),
      h("span", { class: "chip awaiting_approval" }, canDecide ? "needs you" : "waiting")))
      : h("div", { class: "mute small" }, "No deployment is waiting."),
    h("div", { style: "height:16px" }), dhead("Monthly cost of what is live", ""),
    b.costs.length ? b.costs.map((c) => ditem(`#/repos/${c.repo}`, c.environment, c.repo,
      h("span", { class: "small" }, money(c.monthly, c.currency) + (c.limit ? ` of ${money(c.limit, c.currency)}` : "")),
      c.limit ? h("span", { class: "chip " + (c.monthly > c.limit ? "failed" : "succeeded") }, c.monthly > c.limit ? "over budget" : "in budget") : h("span", { class: "chip" }, "no limit set")))
      : h("div", { class: "mute small" }, "No cost estimate yet."));
}

async function viewDashboard() {
  const all = await api("/api/fde/dashboard");
  const customers = [...new Set(all.map((b) => b.customer))].sort();
  if (!customers.includes(dashCustomer)) dashCustomer = "";
  const pick = h("select", { onchange: () => { dashCustomer = pick.value; draw(); } }, h("option", { value: "" }, "All customers"),
    ...customers.map((c) => h("option", { value: c, selected: c === dashCustomer }, c)));
  const body = h("div", {});
  const draw = () => {
    const mine = all.filter((b) => !dashCustomer || b.customer === dashCustomer);
    const list = mine.filter((b) => b.stage !== "closed"), closed = mine.length - list.length;
    const sum = (f) => list.reduce((n, b) => n + f(b), 0);
    const stories = sum((b) => b.stories.length), invalid = sum((b) => b.agreementCounts.invalid);
    body.replaceChildren(
      h("div", { class: "kpis" }, kpi(`${sum((b) => b.storyCounts["signed-off"])} of ${stories}`, "requirements signed off"),
        kpi(sum((b) => b.mustOpen), "must-haves not delivered"),
        kpi(sum((b) => b.agreementCounts.waiting), "sign-offs waiting for the customer"),
        invalid ? kpi(invalid, "signatures invalid") : null,
        kpi(sum((b) => b.approvals.length), "deployment approvals waiting", features.lifecycles ? "#/approvals" : null),
        kpi(sum((b) => b.costs.filter((c) => c.limit && c.monthly > c.limit).length), "environments over budget")),
      ...list.map((b) => h("div", { class: "card" },
        h("div", { class: "row" }, h("div", { class: "grow" }, h("div", { class: "small mute" }, b.customer), h("a", { href: engHref(b.id) }, h("b", {}, b.name))), golive(b), stageChip(b.stage)),
        h("div", { class: "dgrid" }, dashStories(b), dashAgreements(b), dashDelivery(b)))),
      list.length ? "" : h("div", { class: "card empty" }, "No active engagements. ", h("a", { href: "#/engagements?new=1" }, "Create one")),
      closed ? h("p", { class: "small mute" }, `${plural(closed, "closed engagement is", "closed engagements are")} not shown. `, h("a", { href: "#/engagements" }, "See all engagements")) : "");
  };
  page("Dashboard", "Requirements, sign-offs, approvals and cost for every customer engagement.",
    customers.length > 1 ? h("div", { class: "row", style: "margin-bottom:12px" }, h("label", { class: "small mute" }, "Customer ", pick)) : "", body);
  draw();
}
