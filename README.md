# Ops-release.ai

**The workspace for Forward Deployed Engineers.** One place to run a customer
engagement from discovery to go-live: the customer's documents and business
requirements, an assistant that reads them on a local model, the
infrastructure code and pipelines, signed deployments to every environment,
and compliance evidence the customer's auditor accepts. Compliance is a
cryptographic property of the release bundle, not a ticket in an external
ITSM. Why FDEs: [docs/FDE.md](docs/FDE.md).

## Clouds: AWS, Azure and Google Cloud

Ops-release.ai deploys with standard Terraform, so a release can use the AWS,
Azure (`azurerm`) or Google Cloud (`google`) provider, or several at once.
Terraform runs with the server's environment, so provider credentials are set
the usual way (`AWS_*`, `ARM_*`, `GOOGLE_*`). The signed approvals, the
release path, the audit trail and the evidence pack are the same on every
cloud.

Some parts are AWS-only today:

- Terraform state and locks are kept in an S3 bucket and a DynamoDB table (AWS, or an emulator such as LocalStack).
- Monthly cost estimates use AWS list prices.
- The cloud health checks after a release call AWS services. HTTP and Prometheus checks work for any cloud.
- The starter security policies the assistant drafts check AWS resources. Policies are plain OPA files in the repository, so you can write them for any provider.

End-to-end tests run against LocalStack (AWS). Azure and Google Cloud go
through their Terraform providers and have not been run against real accounts
yet.

## Layout

```
core/                 Open-Core engine (Apache-2.0), Go module .../core
  pkg/                PUBLIC API. The only thing enterprise or third parties may import.
    lock/             State-lock contract + WithLock (releases on error, panic, cancel)
      locktest/       Conformance suite every Locker backend must pass
      memlock/        In-process backend
      filelock/       Cross-process backend (flock guard + lease expiry)
    policy/           Gate / Chain promotion-gate contract (fail closed)
    bundle/           Signed, immutable Release Bundle (separate workstream)
  internal/           Engine internals; Go forbids imports from outside core/
enterprise/           Enterprise modules (commercial license), Go module .../enterprise
  rbac/               RBAC promotion gate (implements core/pkg/policy.Gate)
  tenancy/ fleet/ compliance/   Multi-tenancy, fleet management, compliance reporting
  ui/                 Enterprise canvas plugins
ui/canvas/            Open-core release canvas
tools/boundarycheck/  Enforces the Open-Core / Enterprise boundary in CI
```

## Commit-to-infrastructure flow

Sign in with GitHub, push to a release branch, and `oprelease-server` plans,
seals, policy-checks, applies (under a fenced lease) and verifies the
infrastructure, rolling back to the last known-good bundle if anything fails.
Runs locally on LocalStack: see [deploy/localstack/README.md](deploy/localstack/README.md).

## Environments, approvals and built-in repositories

Set `OPRELEASE_LIFECYCLE_FILE=example` (dev -> qa with 1 approval -> prod with
2) or point it at your own file ([examples/lifecycle/lifecycle.json](examples/lifecycle/lifecycle.json)).
Every push creates one release that deploys to the first environment; later
environments need signed approvals and must prove the configuration verified
upstream. Repositories can live inside Ops-release.ai (`/git/<owner>/<name>.git`,
push with a personal access token); a push starts a release like a GitHub
webhook. Open `/console/`. Root modules may declare `variable "environment"`
to vary names per environment. Product plan and slices: [docs/PRODUCT.md](docs/PRODUCT.md).

## Docker image

`docker build -t opsrelease .` builds the server with the `opsrelease`
command line, Terraform, OPA and git. Every push to `main` publishes it to
`ghcr.io/smarttarun/opsrelease` (tags `main` and the short commit; `v*` tags
publish the version). It needs `OPRELEASE_SIGNING_KEY` (make one with
`docker run --rm --entrypoint oprelease -v data:/var/lib/oprelease
ghcr.io/smarttarun/opsrelease:main keygen --out /var/lib/oprelease/policy`),
`OPRELEASE_SESSION_KEY`, sign-in settings and an AWS (or LocalStack)
endpoint; see [deploy/localstack](deploy/localstack/README.md) for a full
local setup.

## Sign-in, roles and FDE teams

Single sign-on with any OpenID Connect provider (Entra ID, Okta, Google,
Keycloak, ...), built-in roles scoped to a team, engagement or environment,
identity-provider groups mapped to roles, and FDE teams each run by their own
team admin, with every change audited. See [docs/ACCESS.md](docs/ACCESS.md).

## Pipeline as code (`.oprelease.yml`)

Developers describe a release in one file in their repository: trigger,
variables per environment, Terraform workspaces and their order, checks,
OPA policies, a cost budget, predefined catalog modules and post-deploy
monitoring with automatic rollback. A JSON Schema is served at
`/schema/oprelease.json` for editor autocomplete, and the console's
Pipelines tab validates the file and shows each stage. Reference:
[docs/PIPELINE.md](docs/PIPELINE.md).

## FDE workspace and engagement assistant

Each customer engagement has its documents (PDF, Word, Markdown, CSV, YAML,
Terraform), business requirements with signed customer sign-off, drafted
deliverables, an engagement map and a compliance evidence pack. The assistant
answers questions from those documents and the live delivery record with
citations, and drafts a `.oprelease.yml` or a go-live plan from the
requirements; drafts need a signed sign-off before they are committed to a
review branch. It runs on a local Llama model through Ollama
(`ollama pull llama3.1:8b`; `OPRELEASE_AI_URL`, `OPRELEASE_AI_MODEL`), so no
customer data leaves the machine and there is no per-token cost; without a
model it answers from search. Open `/console/` (My day).

The repository editor has a coding agent that uses the same model, or your own
Claude, OpenAI, Azure OpenAI, Gemini, Bedrock or Mistral account:
[docs/AGENT.md](docs/AGENT.md).

## Release graph (Explorer)

Ops-release.ai keeps a connected model of everything it knows: repositories,
commits, pushes, releases, deployments, signed approvals, runs, bundles,
Terraform workspaces, environments and people, as typed objects with typed
links and a hash-chained history. It lives in an embedded SQLite file
(`$OPRELEASE_DATA_DIR/graph.db`, no extra service, works air-gapped) and is a
read model: locks and approvals are always decided by their own signed
records. Open `/console/#/explorer` to search any object and follow its
lineage. Disable with `OPRELEASE_GRAPH=false`.

## Boundary rules (enforced, not conventional)

1. `core/` never imports `enterprise/`. Checked by `boundarycheck` and proven by
   the `core-standalone` job, which builds core with `GOWORK=off`.
2. `enterprise/` imports core only via `core/pkg/...`. `core/internal` is also
   blocked by the Go compiler.
3. `core/go.mod` never requires the enterprise module.

## Tests (TDD, all required to merge)

| Check            | Command              | What it proves |
|------------------|----------------------|----------------|
| `boundary`       | `make boundary vet`  | Import boundary, vet, gofmt |
| `unit`           | `make unit`          | Unit tests with `-race` |
| `integration`    | `make integration`   | Cross-module wiring (`-tags integration`) |
| `lock-recovery`  | `make lock-recovery` | Real-process crash, contention, failed-apply lock release (`-tags lockrecovery`) |
| `core-standalone`| `make core-standalone` | Core passes with enterprise absent |
| `e2e-localstack` | `make localstack-up e2e` | Login, push webhook, bundle, preflight, lease-locked apply, verify, rollback, lock recovery and monitoring against LocalStack with real terraform/opa (`-tags e2e`) |

Make them required on `main` once the repo is on GitHub:
`scripts/require-checks.sh OWNER/REPO`.

## Lock guarantees

- `Release` is idempotent and never frees a lease it does not own.
- `WithLock` releases on success, error, panic and context cancellation, using a
  context detached from the caller's cancellation.
- Leases expire, so a crashed runner cannot wedge Terraform state.
