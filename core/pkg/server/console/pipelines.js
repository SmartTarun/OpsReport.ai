// Pipelines tab (per repository) and the Modules catalog page.
// .oprelease.yml configures each stage of a fixed, safe release flow.
"use strict";

const fmtMoney = (v, cur = "USD") => (v == null ? "" : `${v < 0 ? "-" : ""}$${Math.abs(v).toLocaleString(undefined, { minimumFractionDigits: 2, maximumFractionDigits: 2 })}${cur !== "USD" ? " " + cur : ""}`);
const yamlVal = (v) => (typeof v === "object" ? JSON.stringify(v) : String(v));

function stage(title, icon, lines, tone) {
  return h("div", { class: "stage " + (tone || "") }, h("div", { class: "stage-h" }, h("span", { class: "stage-i" }, icon), title),
    ...(lines.length ? lines : [h("div", { class: "mute small" }, "not configured")]).map((l) => (l instanceof Node ? l : h("div", { class: "small" }, l))));
}

async function pipelinesView(body, repo, ref, link) {
  const d = await api(`/api/repos/${repo.owner}/${repo.name}/pipeline?ref=${encodeURIComponent(ref)}`);
  const p = d.pipeline, f = p.file;
  const head = h("div", { class: "row" }, h("h1", { class: "grow" }, "Pipeline"),
    p.exists ? h("a", { class: "btn", href: link({ view: "files", file: p.path }) }, "Edit " + p.path) : null);
  if (!p.exists) {
    const create = h("button", { class: "primary", onclick: async () => {
      create.disabled = true;
      try {
        await api(`/api/repos/${repo.owner}/${repo.name}/commits`, { method: "POST", body: { branch: ref, message: "Add .oprelease.yml pipeline", writes: { ".oprelease.yml": p.template } } });
        toast("Created .oprelease.yml"); location.hash = link({ view: "files", file: ".oprelease.yml" });
      } catch (e) { create.disabled = false; toast(e.message); }
    } }, "Create .oprelease.yml from the starter");
    body.append(head, h("p", { class: "sub" }, `No pipeline file on ${ref}. Add .oprelease.yml to define workspaces, checks, policies, cost budget, modules and monitoring.`),
      h("div", { class: "card" }, h("div", { class: "row" }, h("b", { class: "grow" }, "Starter file"), create), h("pre", {}, p.template)));
    return;
  }
  const status = p.valid ? h("span", { class: "chip succeeded" }, "valid") : h("span", { class: "chip failed" }, `${p.problems.length} problem${p.problems.length > 1 ? "s" : ""}`);
  body.append(head, h("p", { class: "sub" }, h("code", {}, p.path), " on ", h("b", {}, ref), "  ", status,
    h("span", { class: "mute small" }, "  ·  editor autocomplete: ", h("code", {}, "# yaml-language-server: $schema=" + p.schemaUrl))));
  if (!p.valid) {
    body.append(h("div", { class: "card" }, h("b", {}, "Fix these before the next release"),
      ...p.problems.map((x) => h("div", { class: "problem" }, x.line ? h("a", { href: link({ view: "files", file: p.path }), class: "mono" }, "line " + x.line) : h("span", { class: "mono" }, "file"),
        h("code", {}, x.path), " ", x.message))));
    return;
  }
  const envs = d.environments || [];
  if (f.kind === "app") return appPipelineView(body, f, envs, d.runs || []);
  const deps = Object.fromEntries(f.workspaces.map((w) => [w.name, w.dependsOn || []]));
  const tr = f.trigger || {};
  const flow = h("div", { class: "flow" },
    stage("Trigger", "⚑", [`branches: ${(tr.branches || ["default branch"]).join(", ")}`, tr.paths ? `paths: ${tr.paths.join(", ")}` : "any change"]),
    stage("Checks", "✓", (f.checks || []).map((c) => `${c.name}${c.terraform ? " · terraform " + c.terraform : " · run"}`)),
    stage("Modules", "⬡", (f.modules || []).map((m) => h("div", { class: "small" }, h("a", { href: "#/modules?name=" + m.name }, m.name), " " + m.version))),
    stage("Plan", "▤", d.pipeline.order.map((n) => `${n}${deps[n].length ? " ← " + deps[n].join(", ") : ""}`)),
    stage("Gates", "⛨", [...((f.policies || {}).rules || []).map((r) => `${r.category}: ${r.id}`),
      `cost: ${f.cost && (f.cost.maxIncrease || f.cost.monthlyLimit) ? [f.cost.maxIncrease ? "+" + fmtMoney(f.cost.maxIncrease) + "/mo max" : "", f.cost.monthlyLimit ? fmtMoney(f.cost.monthlyLimit) + "/mo limit" : ""].filter(Boolean).join(", ") : "estimate only"}`], "signed"),
    stage("Approvals", "✍", envs.length ? envs.map((e) => `${e.name}: ${e.approvals ? e.approvals + " signed" : "automatic"}`) : ["set on environments"], "platform"),
    stage("Apply", "🔒", ["lease-locked, in order", d.pipeline.order.join(" → ")]),
    stage("Verify", "♥", f.monitoring.probes.map((x) => `${x.name} · ${x.type}${x.max != null ? " ≤ " + x.max : ""}${x.min != null ? " ≥ " + x.min : ""}`)),
    stage("Rollback", "↺", ["automatic to last known-good", `window ${f.monitoring.window || "60s"}, ${f.monitoring.consecutive || 3} healthy rounds`]));

  const envNames = [...new Set([...envs.map((e) => e.name), ...Object.keys(f.environments || {})])];
  const envRows = envNames.map((n) => {
    const o = (f.environments || {})[n] || {}, cfg = envs.find((e) => e.name === n) || {};
    const b = o.cost || f.cost || {};
    return h("tr", {}, h("td", {}, h("b", {}, n)),
      h("td", { class: "small mono" }, Object.entries({ ...(f.variables || {}), ...(o.variables || {}) }).map(([k, v]) => h("div", { class: o.variables && k in o.variables ? "" : "mute" }, `${k} = ${yamlVal(v)}`))),
      h("td", { class: "small" }, [b.maxIncrease ? `+${fmtMoney(b.maxIncrease)}/mo max` : "", b.monthlyLimit ? `${fmtMoney(b.monthlyLimit)}/mo limit` : ""].filter(Boolean).join(" · ") || "estimate only", o.cost ? "" : h("span", { class: "mute" }, " (default)")),
      h("td", { class: "small" }, `${f.monitoring.probes.length + (o.probes || []).length} probes`),
      h("td", { class: "small" }, cfg.approvals == null ? h("span", { class: "mute" }, "not in lifecycle") : cfg.approvals ? `${cfg.approvals} signed` : "automatic"));
  });
  const runs = (d.runs || []).map((r) => h("tr", {}, h("td", {}, chip(r.status)), h("td", {}, r.environment || "-"), h("td", { class: "mono small" }, short(r.commit, 8)),
    h("td", { class: "small" }, r.cost ? h("span", {}, fmtMoney(r.cost.monthlyAfter), "/mo ", h("span", { class: r.cost.monthlyDelta > 0 ? "up" : "down" }, `(${r.cost.monthlyDelta >= 0 ? "+" : ""}${fmtMoney(r.cost.monthlyDelta)})`)) : h("span", { class: "mute" }, "—")),
    h("td", { class: "small mute" }, when(r.createdAt)), h("td", {}, h("a", { href: "#/runs/" + r.id }, "open"))));
  const costCard = (d.runs || []).find((r) => r.cost);
  body.append(h("div", { class: "card" }, h("b", {}, "Release flow"), h("span", { class: "mute small" }, "  the order is fixed; the file configures each stage"), flow),
    h("div", { class: "card" }, h("b", {}, "Environments"), h("table", {}, h("tr", {}, ...["Environment", "Variables (TF_VAR_*)", "Cost budget", "Monitoring", "Approvals"].map((t) => h("th", {}, t))), ...envRows)),
    costCard ? costView(costCard) : null,
    h("div", { class: "card" }, h("b", {}, "Recent runs"), runs.length ? h("table", {}, h("tr", {}, ...["Status", "Env", "Commit", "Monthly cost", "Started", ""].map((t) => h("th", {}, t))), ...runs)
      : h("div", { class: "mute small" }, "No runs yet. Push or commit to a trigger branch.")));
}

// appPipelineView: an application pipeline (kind: app).
function appPipelineView(body, f, envs, runs) {
  const tr = f.trigger || {};
  const flow = h("div", { class: "flow" },
    stage("Trigger", "⚑", [`branches: ${(tr.branches || ["default branch"]).join(", ")}`, tr.paths ? `paths: ${tr.paths.join(", ")}` : "any change"]),
    stage("Build and test", "✓", f.build.map((s) => h("div", { class: "small" }, h("b", {}, s.name), " ", h("code", {}, s.run)))),
    stage("Package", "▣", [...f.package.paths.map((p) => "files: " + p), "fingerprinted and signed, built once"], "signed"),
    stage("Approvals", "✍", envs.length ? envs.map((e) => `${e.name}: ${e.approvals ? e.approvals + " signed" : "automatic"}`) : ["set on environments"], "platform"),
    stage("Deploy", "🔒", ["under the deploy lock, one runner at a time", h("code", {}, f.deploy.run)]),
    stage("Verify", "♥", f.monitoring.probes.map((x) => `${x.name} · ${x.type}`)),
    stage("Rollback", "↺", ["redeploys the last known-good package", `window ${f.monitoring.window || "60s"}`]));
  const rows = runs.map((r) => h("tr", {}, h("td", {}, chip(r.status)), h("td", {}, r.environment || "-"), h("td", { class: "mono small" }, short(r.commit, 8)),
    h("td", { class: "small mono" }, r.package && r.package.digest ? short(r.package.digest, 12) : "—"), h("td", { class: "small mute" }, when(r.createdAt)),
    h("td", {}, h("a", { href: "#/runs/" + r.id }, "open"))));
  body.append(h("div", { class: "card" }, h("b", {}, "Application CI/CD"), h("span", { class: "mute small" }, "  kind: app · the order is fixed; the file configures each stage"), flow),
    h("div", { class: "card" }, h("b", {}, "Recent runs"), rows.length ? h("table", {}, h("tr", {}, ...["Status", "Env", "Commit", "Package", "Started", ""].map((t) => h("th", {}, t))), ...rows)
      : h("div", { class: "mute small" }, "No runs yet. Push or commit to a trigger branch.")));
}

function costView(run) {
  const c = run.cost;
  const rows = c.lines.slice(0, 12).map((l) => h("tr", {}, h("td", { class: "mono small" }, l.address), h("td", { class: "small" }, l.action),
    h("td", { class: "small" }, l.detail || ""), h("td", { class: "num" }, fmtMoney(l.before)), h("td", { class: "num" }, fmtMoney(l.after)),
    h("td", { class: "num " + (l.delta > 0 ? "up" : l.delta < 0 ? "down" : "") }, (l.delta > 0 ? "+" : "") + fmtMoney(l.delta))));
  return h("div", { class: "card" }, h("div", { class: "row" }, h("b", { class: "grow" }, `Cost estimate · ${run.environment || ""} · ${short(run.commit, 8)}`),
    h("span", { class: "kpi" }, h("span", { class: "mute small" }, "before "), fmtMoney(c.monthlyBefore)),
    h("span", { class: "kpi" }, h("span", { class: "mute small" }, "after "), fmtMoney(c.monthlyAfter)),
    h("span", { class: "kpi " + (c.monthlyDelta > 0 ? "up" : "down") }, (c.monthlyDelta > 0 ? "+" : "") + fmtMoney(c.monthlyDelta), h("span", { class: "mute small" }, " /month"))),
    h("table", {}, h("tr", {}, ...["Resource", "Change", "Size", "Before", "After", "Delta"].map((t, i) => h("th", { class: i > 2 ? "num" : "" }, t))), ...rows),
    c.usageBased.length ? h("div", { class: "small mute", style: "margin-top:8px" }, "Usage-based, not estimated: " + c.usageBased.map((u) => u.address).join(", ")) : null,
    c.unpriced && c.unpriced.length ? h("div", { class: "small mute" }, "No list price: " + c.unpriced.join(", ")) : null,
    h("div", { class: "small mute", style: "margin-top:6px" }, c.source));
}

// ---------- Modules catalog ----------
async function viewModules(query) {
  if (!features.modules) return page("Modules", "The module catalog is not enabled on this server.");
  const q = new URLSearchParams(query || "");
  const { modules, repo } = await api("/api/modules");
  const pick = modules.find((m) => m.name === q.get("name")) || modules[0];
  const list = h("div", { class: "card xtypes" }, ...modules.map((m) => h("a", { href: "#/modules?name=" + m.name, class: pick && m.name === pick.name ? "on" : "" },
    h("span", { class: "tdot", style: "background:#5c940d" }, "⬡"), h("span", { class: "grow" }, m.name), h("span", { class: "mute" }, m.latest))));
  const howTo = h("div", { class: "card" }, h("b", {}, "Publish a module"), h("pre", {},
    `git clone <server>/git/${repo}.git && cd modules\nmkdir vpc && $EDITOR vpc/main.tf vpc/variables.tf vpc/README.md\ngit add vpc && git commit -m "vpc 1.3.0"\ngit tag vpc/v1.3.0 && git push origin main --tags`),
    h("div", { class: "small mute" }, "One folder per module, one tag per release: <module>/v<major.minor.patch>. Pipelines pin exact versions."));
  if (!pick) return page("Modules", `Predefined Terraform modules from ${repo}. None published yet.`, howTo);
  const req = pick.inputs.filter((i) => i.required);
  const hcl = `module "${pick.name}" {\n  source = "./.modules/${pick.name}"\n${req.map((i) => `  ${i.name} = ...`).join("\n")}\n}`;
  const yml = `modules:\n  - name: ${pick.name}\n    version: ${pick.latest}`;
  const detail = h("div", {},
    h("div", { class: "card" }, h("div", { class: "row" }, h("span", { class: "tdot", style: "background:#5c940d" }, "⬡"), h("h2", { class: "xtitle grow" }, pick.name),
      h("span", { class: "chip succeeded" }, "v" + pick.latest)), h("p", {}, pick.description || h("span", { class: "mute" }, "No README.")),
      h("div", { class: "small mute" }, `${pick.versions.length} version${pick.versions.length > 1 ? "s" : ""}: `, pick.versions.map((v) => v.version).join(", "))),
    h("div", { class: "xgrid" },
      h("div", { class: "card" }, h("b", {}, "Inputs"), h("table", {}, h("tr", {}, ...["Name", "Type", "Default", "Description"].map((t) => h("th", {}, t))),
        ...pick.inputs.map((i) => h("tr", {}, h("td", { class: "mono" }, i.name, i.required ? h("span", { class: "req" }, " required") : null), h("td", { class: "mono small" }, i.type || "any"),
          h("td", { class: "mono small" }, i.default || ""), h("td", { class: "small" }, i.description || "")))),
        pick.outputs.length ? h("div", { class: "small", style: "margin-top:10px" }, h("b", {}, "Outputs: "), pick.outputs.join(", ")) : null),
      h("div", {}, h("div", { class: "card" }, h("b", {}, "Use it"), h("div", { class: "small mute" }, ".oprelease.yml"), h("pre", {}, yml),
        h("div", { class: "small mute" }, "Terraform (vendored into each workspace at release time)"), h("pre", {}, hcl)), howTo)));
  $main.className = "xwide";
  $main.replaceChildren(h("h1", {}, "Modules"), h("p", { class: "sub" }, `Predefined, versioned Terraform modules from ${repo}. A pinned module is vendored into the workspace, so its code is sealed in the bundle and identical in every environment.`),
    h("div", { class: "xlayout" }, h("aside", {}, list), h("section", {}, detail)));
}
