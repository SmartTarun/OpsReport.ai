// Teams and roles: the organisation admin's view of every FDE team, and a
// team admin's page for their own team. Who may do what is decided by the
// server; this page only shows what the signed-in person may change.
"use strict";

const ROLE_HELP = {
  admin: "Everything, in every team", "team-admin": "Runs one team: members, roles, engagements",
  "delivery-lead": "Engagements, code, promotions, approvals, rollbacks", fde: "Engagements, code and promotions",
  approver: "Approves releases, usually for one environment", viewer: "Reads, changes nothing", customer: "Customer sponsor: reads, asks, signs off",
};
const subjectLabel = (s) => (s.startsWith("group:") ? h("span", {}, h("span", { class: "chip" }, "group"), " ", s.slice(6)) : personName(s));
const scopeLabel = (b, teams, engs) => {
  const parts = [];
  if (b.team) parts.push("team " + ((teams.find((t) => t.id === b.team) || {}).name || b.team));
  if (b.engagement) parts.push("engagement " + ((engs.find((e) => e.id === b.engagement) || {}).name || b.engagement));
  if (b.environment) parts.push(b.environment + " environment");
  return parts.length ? parts.join(", ") : "whole organisation";
};

async function viewTeams(teamID) {
  const d = await api("/api/rbac");
  const roleName = (r) => (d.roles.find((x) => x.role === r) || { label: r }).label;
  const canManage = (team) => d.me.orgAdmin || (d.me.adminOf || []).includes(team);
  const reload = () => route();
  const act = async (fn, ok) => { try { await fn(); toast(ok); reload(); } catch (e) { toast(e.message); } };

  // One role assignment form, fixed to a team when given.
  const grantForm = (team) => {
    const who = h("input", { placeholder: "login, email or group:<name>", list: "rbac-people", required: true, maxlength: "200", style: "min-width:280px" });
    const roles = d.roles.filter((r) => (team ? r.role !== "admin" : d.me.orgAdmin));
    const role = h("select", {}, ...roles.map((r) => h("option", { value: r.role, selected: r.role === "fde" }, r.label)));
    const name = h("input", { placeholder: "Their name (optional), e.g. Jordan Hale", maxlength: "100", style: "min-width:220px" });
    const eng = h("select", {}, h("option", { value: "" }, team ? "All of this team's engagements" : "Every engagement"),
      ...d.engagements.filter((e) => !team || e.team === team).map((e) => h("option", { value: e.id }, e.name)));
    const env = h("select", {}, h("option", { value: "" }, "Every environment"), ...d.environments.map((e) => h("option", { value: e }, e)));
    const teamSel = team ? null : h("select", {}, h("option", { value: "" }, "No team (organisation)"), ...d.teams.map((t) => h("option", { value: t.id }, t.name)));
    const help = h("div", { class: "small mute" });
    const sync = () => { help.textContent = ROLE_HELP[role.value] || ""; };
    role.addEventListener("change", sync); sync();
    const submit = (ev) => { ev.preventDefault();
      act(() => api("/api/rbac/bindings", { method: "POST", body: { subject: who.value.trim(), role: role.value,
        team: team || (teamSel && teamSel.value) || "", engagement: eng.value, environment: env.value,
        ...(name.value.trim() && !who.value.trim().startsWith("group:") ? { name: name.value.trim() } : {}) } }), "Role given: they can sign in now"); };
    return h("form", { class: "card", onsubmit: submit }, h("b", {}, "Give someone a role"),
      h("div", { class: "row", style: "margin-top:8px;flex-wrap:wrap" }, who, name, role, teamSel, eng, env, h("button", { class: "primary" }, "Give role")), help,
      h("div", { class: "small mute" }, "A person given a role can sign in straight away, customers too: no server change or restart. Groups come from your sign-in provider (Entra ID, Okta, Google, Keycloak); everyone in the group gets the role when they sign in."));
  };
  const bindingTable = (rows) => rows.length ? h("div", { class: "card tablewrap" }, h("table", {},
    h("tr", {}, ...["Who", "Role", "Where", "Given by", ""].map((x) => h("th", {}, x))),
    ...rows.map((b) => h("tr", {}, h("td", {}, subjectLabel(b.subject)), h("td", {}, roleName(b.role)),
      h("td", { class: "small" }, scopeLabel(b, d.teams, d.engagements)),
      h("td", { class: "small mute" }, b.source === "env" ? "server settings" : personName(b.by) + ", " + when(b.at)),
      h("td", {}, canManage(b.team || (d.engagements.find((e) => e.id === b.engagement) || {}).team) || d.me.orgAdmin
        ? h("button", { class: "danger", onclick: () => confirm(`Remove ${roleName(b.role)} from ${b.subject}?`) && act(() => api("/api/rbac/bindings/" + b.id, { method: "DELETE" }), "Role removed") }, "Remove") : null)))))
    : h("div", { class: "card empty" }, "Nobody has a role here yet.");
  const people = h("datalist", { id: "rbac-people" }, ...d.people.map((p) => h("option", { value: p })));

  // A single team's page.
  if (teamID) {
    const t = d.teams.find((x) => x.id === teamID);
    if (!t) return page("Team not found", "This team does not exist, or you are not one of its members.", h("a", { class: "btn", href: "#/teams" }, "All teams"));
    const mine = canManage(t.id);
    const engBoxes = d.engagements.filter((e) => d.me.orgAdmin || !e.team || e.team === t.id).map((e) =>
      h("label", { class: "row small" }, h("input", { type: "checkbox", value: e.id, checked: t.engagements.includes(e.id), disabled: !mine }), e.name,
        e.team && e.team !== t.id ? h("span", { class: "mute" }, " (moves from " + e.team + ")") : null));
    const repos = h("input", { value: t.repos.join(", "), placeholder: "owner/name, owner/name", disabled: !mine, style: "min-width:320px" });
    const save = (ev) => { ev.preventDefault();
      act(() => api("/api/rbac/teams/" + t.id, { method: "PUT", body: { engagements: engBoxes.map((l) => l.querySelector("input")).filter((i) => i.checked).map((i) => i.value),
        repos: repos.value.split(",").map((s) => s.trim()).filter(Boolean) } }), "Team saved"); };
    const rows = d.bindings.filter((b) => b.team === t.id || t.engagements.includes(b.engagement));
    return page(t.name, mine ? "You run this team: give its people roles, and choose its engagements and repositories. Changes here stay inside the team." : "Your team, its people and its work.",
      h("a", { href: "#/teams" }, "← All teams"), people,
      h("h2", {}, "People and roles"), bindingTable(rows), mine ? grantForm(t.id) : null,
      h("h2", {}, "Engagements and repositories"),
      h("form", { class: "card", onsubmit: save }, h("b", {}, "Engagements this team delivers"),
        engBoxes.length ? h("div", { class: "grid2" }, ...engBoxes) : h("div", { class: "mute" }, "No engagements yet."),
        h("div", { style: "margin-top:10px" }, h("b", {}, "Repositories "), repos),
        mine ? h("div", { style: "margin-top:10px" }, h("button", { class: "primary" }, "Save")) : null));
  }

  // All teams (organisation admin) or my teams.
  const name = h("input", { placeholder: "Team name, e.g. Payments FDEs", required: true, maxlength: "80", style: "min-width:300px" });
  const create = (ev) => { ev.preventDefault(); act(() => api("/api/rbac/teams", { method: "POST", body: { name: name.value } }), "Team created"); };
  const count = (t) => d.bindings.filter((b) => b.team === t.id).length;
  const teamCards = d.teams.map((t) => h("div", { class: "card" },
    h("div", { class: "row" }, h("a", { href: "#/teams/" + t.id }, h("b", {}, t.name)), !d.me.orgAdmin && canManage(t.id) ? h("span", { class: "chip succeeded" }, "you run it") : null,
      d.me.orgAdmin ? h("button", { class: "danger", style: "margin-left:auto", onclick: () => confirm(`Delete team ${t.name}? Its roles are removed; its engagements stay.`) && act(() => api("/api/rbac/teams/" + t.id, { method: "DELETE" }), "Team deleted") }, "Delete") : null),
    h("div", { class: "small mute" }, `${nItems(count(t), "role", "roles")} · ${nItems(t.engagements.length, "engagement", "engagements")} · ${nItems(t.repos.length, "repository", "repositories")}`),
    h("div", { class: "small" }, "Team admins: ", d.bindings.filter((b) => b.team === t.id && b.role === "team-admin").map((b) => b.subject.startsWith("group:") ? b.subject : personName(b.subject)).join(", ") || "none yet")));
  const orgRows = d.bindings.filter((b) => !b.team);
  return page(d.me.orgAdmin ? "Teams and roles" : "My teams",
    d.me.orgAdmin ? "Create an FDE team for each group of engineers, give each a team admin, and set organisation-wide roles. Every change is in the audit trail."
      : "The teams you belong to. A team admin manages its people and work.",
    people,
    d.me.orgAdmin ? h("form", { class: "card row", onsubmit: create }, h("b", {}, "New team"), name, h("button", { class: "primary" }, "Create team")) : null,
    d.teams.length ? h("div", { class: "grid2" }, ...teamCards) : h("div", { class: "card empty" }, d.me.orgAdmin ? "No teams yet. Create one above." : "You are not in a team."),
    d.me.orgAdmin ? [h("h2", {}, "Organisation roles"), h("p", { class: "sub" }, "Roles that are not tied to one team, such as admins, approvers for an environment and customer sponsors." +
      (d.default ? ` Anyone signed in without a role is treated as ${roleName(d.default)}.` : " Anyone signed in without a role can do nothing until given one.")),
      bindingTable(orgRows), grantForm("")] : null,
    d.me.orgAdmin || (d.me.adminOf || []).length ? [h("h2", {}, "Role changes"), await roleAudit()] : null);
}

async function roleAudit() {
  const a = await api("/api/rbac/audit");
  const words = { "rbac.role.granted": "Role given", "rbac.role.revoked": "Role removed", "rbac.team.created": "Team created", "rbac.team.deleted": "Team deleted", "rbac.team.items": "Team work changed" };
  return a.length ? h("div", { class: "card tablewrap" }, h("table", {}, h("tr", {}, ...["Time", "What", "Who", "Detail"].map((x) => h("th", {}, x))),
    ...a.slice(0, 50).map((e) => h("tr", {}, h("td", { class: "small" }, when(e.time)), h("td", {}, words[e.kind] || e.kind), h("td", {}, personName(e.detail.actor)),
      h("td", { class: "small" }, Object.entries(e.detail).filter(([k, v]) => k !== "actor" && v).map(([k, v]) => `${k}=${v}`).join("  "))))))
    : h("div", { class: "card empty" }, "No changes yet.");
}

routes.push(["teams", "Teams and roles", () => viewTeams("")]);
