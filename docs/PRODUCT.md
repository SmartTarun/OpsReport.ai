# Ops-release.ai product plan

Ops-release.ai is one console where a forward-deployed engineer (FDE) takes
infrastructure from a commit to many customer environments and can prove, with
signatures rather than tickets, exactly what is running where and who allowed
it. It borrows proven ideas (Octopus lifecycles, Azure DevOps repos and
environment approvals, Jenkins pipeline-as-code, continuous delivery to fleets
of customer sites) with its own design: the signed Release Bundle is the unit
of everything.

## Who it is for

**The FDE / platform engineer** who ships Terraform-managed infrastructure for
several customers or sites, often in regulated or disconnected networks.
They need: one place for code, pipelines, environments and approvals; safe
promotion of the *same* release everywhere; automatic rollback; and evidence
an auditor accepts without a ServiceNow export.

**The approver** (tech lead, change manager, customer owner) who needs a
phone-friendly inbox and a signature that means something.

## MVP user journey (Community 1.0)

1. **Install** `oprelease-server` (one Go binary or docker compose), sign in with GitHub.
2. **Create a repository** in Ops-release.ai (or connect a GitHub repo), create a
   personal access token, `git push` Terraform + `oprelease.json`.
3. **Dev deploys automatically**: plan, signed policy verdicts, preflight,
   lease-locked apply, health verification, rollback on failure.
4. **Promote** the same release to QA and Prod. The release's configuration is
   pinned at its first success; every later environment must prove identical
   config root hashes before it applies.
5. **Approve** from the inbox (phone works). Each decision is a DSSE-signed
   statement bound to the release, commit, configuration digest and
   environment; the pusher and requester cannot approve their own change.
6. **Audit**: every release, request, decision and outcome is in a
   hash-chained journal; tampering is detected.
7. **Ask** (later slice): a chat assistant on a local Llama model answers
   "what is in prod for customer X and who approved it?" Read-only; any action
   it proposes goes through the same signed approval.

## Slices (stacked pull requests)

Each slice ships something usable end to end, with tests (unit, integration,
lock-recovery where state is touched) and screenshots.

| # | Slice | Edition | Demo / acceptance criteria |
|---|-------|---------|----------------------------|
| 0 | Commit-to-infra flow (PR 1) | Community | Push -> plan -> signed bundle -> lease-locked apply -> verify -> rollback, green on LocalStack |
| 1 | **Environments, lifecycles, signed approvals, built-in repos, console** (this slice) | Community | Push to a hosted repo deploys dev; QA/Prod need N distinct signed approvals; self-approval refused; out-of-order promotion refused; changed config refused; tampered approvals/audit detected; console screens for environments, approvals, releases, repositories, audit |
| 1b | **Code view for built-in repos** (VS Code style) | Community | Repo sidebar: Files, Commits, Pushes, Branches, Tags; explorer, tabs and Monaco editor (vendored, works offline, HCL/YAML/Rego/Go/... highlighting); edit, add and delete files and commit from the browser (atomic, refused if the branch moved, starts a release like a push); commit diffs; push log linked to releases |
| 1c | Pull requests, security scans, review stats, test results | Community: PRs, secret/dependency scanning, test results; Enterprise: org-wide review metrics | Open a PR between branches with a diff, comments and a merge that starts a release; scan pushes for secrets and vulnerable providers/modules and block the release on findings; show terraform test / policy test results per release |
| 1d | **Release graph and Explorer** (connected data model) | Community: graph, embedded SQLite, Explorer; Enterprise: Postgres backend for HA, cross-tenant graph | Every repo, commit, push, release, deployment, signed approval, run, bundle, Terraform workspace, environment and person is a typed object with typed links; search any object, follow its links, see two-hop lineage and its full history; history is a hash chain (tamper detected); indexer is idempotent (re-index writes nothing when nothing changed); forged approvals show as invalid; the graph is a read model and never decides locks or approvals; single binary, works air-gapped |
| 1e | **Pipeline as code: `.oprelease.yml`, module catalog, cost analysis, monitoring** | Community: file, schema, catalog, built-in price table, Prometheus thresholds; Enterprise: org-wide module governance and cost reports | One YAML file per repo drives the release; JSON Schema gives editor autocomplete; invalid files show problems with line numbers; workspaces apply in dependency order; per-environment variables; fmt/validate/script checks stop a release; catalog modules pinned by exact version are vendored and sealed in the bundle; every bundle carries a signed cost estimate and a budget gate that blocks over-budget changes (never rollbacks); Prometheus/OTel metric thresholds trigger automatic rollback; legacy oprelease.json still works |
| 1f | **FDE workspace: engagements, business requirements, engagement assistant** | Community: engagements, documents, requirements, local-model assistant, evidence pack; Enterprise: customer portal for sign-off, org-wide knowledge | My day home (engagements by go-live, what waits on me); per-customer engagement with documents (pdf/docx/md/...) searchable, business requirements with priority/status/acceptance and a signed customer sign-off that is voided if the wording changes; assistant on a local Llama model (offline search answers without one) cites documents, requirements and live release/approval/policy/cost data; drafts a `.oprelease.yml` (validated against the schema and module catalog, traced to requirement ids) and a go-live plan; nothing is committed without a signed sign-off, and tampered drafts are refused; engagements, documents, requirements and deliverables are in the data layer with an engagement map; evidence pack re-verifies every signature and the audit chain |
| 1g | **Editor shell** | Community | Activity bar (explorer, search, source control, pipeline), tabs, breadcrumbs, status bar with branch and problems, command palette (Ctrl+Shift+P) and quick open (Ctrl+P), search across files, commit from the source-control panel, live `.oprelease.yml` validation as editor markers |
| 1h | **Coding agent and bring-your-own model** | Community | Agent panel in the editor: ask about the open file, inline completions, edits shown as a diff, generated pipeline files, Terraform tests and Terraform; nothing changes without a person: accept into working edits, or a signed proposal committed to a review branch; pick a local model or your own Claude, OpenAI, Azure OpenAI, Gemini, Bedrock or Mistral account, with keys encrypted at rest |
| 2 | Variables and secrets per environment | Community (vault backends Enterprise) | Env-scoped values injected as TF_VAR_*; secrets encrypted at rest, never in bundles, logs or argv; bundle records only value digests |
| 3 | Sites and fleet inventory | Community: sites; Enterprise: fleet waves, tenancy | Model customers/sites as environments with tags; promote a release across a wave of sites with a stop-on-failure policy |
| 4 | Offline / air-gapped release bundles | Community | Export a signed bundle (plans, providers, policies) to a file, import and verify on a disconnected site, apply with the same lock and rollback guarantees |
| 5 | Notifications and dashboard | Community | Slack/Teams/email webhooks on approval needed, deployed, rolled back; release history and DORA metrics (deploy frequency, lead time, change failure rate, MTTR) |
| 6 | Runbooks | Community | One-off operational tasks run under the same lease, signed record and approval rules as releases |
| 7 | Data and monitoring connectors, Azure | Community: connectors; Enterprise: managed credentials | Customer databases (Postgres, MySQL, SQL Server, Oracle, MongoDB, Snowflake, BigQuery, Redshift, Azure SQL, Cosmos DB, Databricks) with secrets, connection test, schema browse and migrations as governed release steps; monitoring connectors (Prometheus/Grafana, CloudWatch, Azure Monitor, Datadog, OpenTelemetry) with engagement health dashboards and release-linked alerts; Azure (azurerm backend and locking, cost) next to AWS. Tested on local containers; services without an emulator are contract-tested |
| 8 | Deployment agents for customer networks | Enterprise | Outbound-only agent pulls signed bundles; no inbound access to customer networks |
| 9 | RBAC, multi-tenancy, compliance reports | Enterprise | Approver groups per environment, tenant isolation, exportable evidence packs |

Edition rule: anything that makes one release safe and verifiable is
Community (Apache-2.0); anything that governs many teams or tenants is
Enterprise. Features never move from Community to Enterprise.

## Changelog

### Slice 1h (unreleased)
- `core/pkg/codeagent`: the coding agent (ask, complete, edit, generate) and signed proposals committed to `agent/<id>`; applying is idempotent and recovers after a crash. `core/pkg/llm`: eight providers on plain HTTP, encrypted key store, free connection test. Reference: `docs/AGENT.md`.
- API: `/api/ai/providers`, `/api/ai/settings`, `/api/repos/{owner}/{name}/agent/...`. Console: Agent panel, diff review, inline completions, Settings > AI provider. Config: `OPRELEASE_SECRETS_KEY`.
- Fixed: assistant answers and their source chips use the same labels, and live delivery data is listed as a source; Ollama gets a context window that fits the prompt instead of dropping its start.

### Engagement dashboard (unreleased)
- `core/pkg/engagements`: `Summary`, a read model of one engagement's stories (business requirements by status) and agreements (statements of work, customer sign-offs on stories and deliverables). Signatures are re-verified on every read, so a changed story shows as invalid.
- A statement of work shows as "on file": Ops-release.ai stores it but does not record its signature.
- API: `GET /api/fde/dashboard` (also waiting approvals, and the estimated monthly cost of what is live next to the budget in that release's pipeline file). Console: Dashboard page.
- Corner chat: the engagement assistant opens from the lower-left corner of every page, for the engagement on screen or one picked from a list. It shares its conversation with the Assistant tab.
- Console pages use the full window width, and text scales up on screens from 1800 px.
- Start page: `/` opens the console for signed-in users and a styled sign-in page otherwise; probes and runs moved to `/runs`.
- Community edition: it covers the engagements on one server. Reporting across teams or tenants stays Enterprise.

### Slice 7a: database plugins, data assistant and dashboards (unreleased)
- `core/pkg/connectors`: pluggable data source contract (`Connector`, `Session`) and the connection service. The console form is generated from the connector's description, so Snowflake, MongoDB and others need a new `Connector` and one line in `oprelease-server`. A saved password is only used with the host and settings it was saved with.
- `core/pkg/connectors/postgres`: connection test (warns about roles that can write), schema, table and column browsing, read-only queries. Writes are refused by the server itself: one statement, READ ONLY transaction, always rolled back. Verified TLS by default; time, row and size limits.
- `core/pkg/secretbox`: AES-256-GCM for secrets at rest, bound to their record.
- Business notes per connection: what the data means (terms, joins, how revenue is worked out). The team writes them, or drafts them with AI from the schema.
- `core/pkg/connectors/ask`, the data assistant: answers a question in plain words by writing one read-only query from the schema and the notes, runs it through the connection service (read-only, limited, audited with `via: assistant`), and retries once with the database's error. It also suggests dashboard tiles (each dry-run before it is offered) and drafts notes. The schema always goes into the prompt; rows go in only when the model runs on this machine (`llm.KeepsDataLocal`: a local Ollama), otherwise the answer is a table without a narrative and says so. It uses the AI provider chosen under Settings.
- Dashboards: tiles of saved queries shown as a number, bar chart, line chart or table, added from any result or answer, or from the assistant's suggestions. Every refresh is an audited query.
- API: `/api/connectors`, `/api/connections/...` (`/notes`, `/tiles`, `/tiles/{id}/run`, `/ask`, `/suggest-tiles`, `/describe`). Console: Data section with Databases and Dashboards.
- Roles: `data.query` (FDE and up) browses, queries, asks and builds dashboards; `data.manage` (delivery lead, team admin, admin) adds, changes and removes connections. Customer accounts never reach a connection.
- Every query is in a hash-chained audit trail (`$OPRELEASE_DATA_DIR/connections/audit.jsonl`) by digest, without its text. It is not on the Evidence page yet.
- Config: `OPRELEASE_CONNECTIONS` (default true), `OPRELEASE_SECRETS_KEY` or `_FILE` (the same key as AI provider keys, 32 bytes in base64; default: generated in `$OPRELEASE_DATA_DIR/connections/secrets.key`. Back it up: without it saved passwords cannot be read, and the console asks for them again).
- Connections are not yet scoped to an engagement or team; managed credentials and per-team access are Enterprise.
- Local database with fictional data: `make postgres-up`; tests: `make postgres-test`.

### Slice 1f and 1g (unreleased)
- `core/pkg/engagements`: engagements, documents (text extraction for pdf/docx/md/txt/csv/json/yaml/tf/...), BM25 search, business requirements with signed sign-off bound to their wording, deliverables (draft, signed off, applied with digest re-check), chat history, hash-chained audit and the evidence pack.
- `core/pkg/assistant`: Ollama provider (`OPRELEASE_AI_URL`, `OPRELEASE_AI_MODEL`, `off`), offline answers from search and live facts, grounded prompts with [D]/[R]/[L] citations, pipeline drafting (model output validated with one retry, deterministic rules otherwise), go-live plan.
- Data layer: customer, engagement, document, requirement and deliverable types and links; indexed by graphsync.
- API: `/api/engagements/...` (documents as base64 JSON, requirements, sign-offs, search, chat, deliverables, apply to `assistant/<id>` branch, evidence), `/api/fde/today`, `/api/assistant/status`.
- Console: My day, Engagements (overview, documents, business requirements, assistant, deliverables, engagement map, compliance evidence); navigation renamed for FDEs (Deployments, Sign-offs, Data, Evidence). Editor shell with activity bar, search, source control, command palette, breadcrumbs, problems.

### Slice 1e (unreleased)
- `.oprelease.yml` (`core/pkg/pipelinefile`): strict YAML/JSON parser, validation with line numbers, dependency order, per-environment overrides, triggers, starter template; JSON Schema served at `/schema/oprelease.json`. Reference: `docs/PIPELINE.md`.
- `core/pkg/modules`: module catalog from a hosted repo (`<module>/v<semver>` tags), inputs/outputs/README, exact-version vendoring into `.modules/` (covered by the config root hash).
- `core/pkg/cost`: offline monthly cost estimate per plan with a built-in price table (`OPRELEASE_PRICES` to override) and budget checks; sealed as the signed `cost.budget` attestation.
- `core/pkg/monitor`: `prometheus` probe (query value within min/max).
- Engine: runs from `.oprelease.yml` when present (checks, modules, TF_VAR_*, cost gate, ordered workspaces); trigger branches/paths for hosted pushes; `OPRELEASE_RUN_SCRIPTS` (default false) for `run` checks.
- Bundle manifests may have no container artifacts (infrastructure-only releases).
- Console: repository Pipelines tab (release flow, environments, cost estimate, recent runs, problems, starter file) and a Modules page.

### Slice 1d (unreleased)
- `core/pkg/graph`: release graph store on embedded SQLite (pure Go `modernc.org/sqlite`, no cgo, no extra service). Typed schema (11 object types, 18 link types), idempotent `Apply` with optional idempotency key, search, links, lineage, per-object history, hash-chained events with `Verify`, and `Rebuild` of the projections from the chain.
- `core/pkg/graphsync`: indexes lifecycle, approvals (signatures verified), pipeline runs, bundles, workspaces and hosted repos; runs at startup, on every push or queued deployment, and every 10s.
- API: `/api/graph/schema|objects|object|lineage|events|verify`, `POST /api/graph/sync`. Console: Explorer screen.
- Config: `OPRELEASE_GRAPH` (default true); database at `$OPRELEASE_DATA_DIR/graph.db`.

### Slice 1b (unreleased)
- Console code view: Files (explorer, tabs, Monaco editor), Commits (diffs), Pushes, Branches, Tags.
- `gitserver.Commit`: browser commits on a private index with compare-and-swap on the branch; `Show`, `TreeAll`, `Pushes`, `Tags`.
- Monaco 0.58 vendored under `core/pkg/server/console/vendor/monaco` (rebuild with `scripts/build-monaco.sh`).
- CSP allows same-origin stylesheets and blob workers (Monaco).

### Slice 1 (unreleased)
- `core/pkg/lifecycle`: environments, lifecycles, releases, deployments; same-config promotion; auto-promote; idempotent and restart-safe; hash-chained audit journal.
- `core/pkg/approval`: DSSE-signed approval statements, four-eyes rule, threshold evaluation, tamper detection.
- `core/pkg/gitserver`: built-in Git hosting over smart HTTP (git-http-backend), personal access tokens (hashed at rest), push events trigger the release pipeline.
- `core/pkg/pipeline`: per-environment state, leases and known-good; TF_VAR_environment; approvals re-verified right before apply.
- `core/pkg/server`: console UI (`/console/`) and JSON APIs; CSRF guard on writes.
- Config: `OPRELEASE_LIFECYCLE_FILE` (`example` or a JSON file, see `examples/lifecycle/lifecycle.json`), `OPRELEASE_REPOS` (default true).

### Slice 0 (PR 1)
- GitHub login and webhooks, signed release bundles, lease-locked terraform apply, health verification, autonomous rollback, LocalStack end-to-end test.
