# opsrelease: the Ops-release.ai command line

Open core (Apache-2.0), standard library only. One binary for the FDE's terminal: build, verify and preflight a signed Release Bundle offline, and follow, promote, approve and roll back releases, and read engagements, against an Ops-release.ai server. `oprelease`, its earlier name, is the same tool and keeps working. Applying a plan is `oprelease-apply`.

## Install

Windows (PowerShell, no administrator rights):

```powershell
irm https://raw.githubusercontent.com/SmartTarun/OpsReport.ai/main/scripts/install.ps1 | iex
```

macOS or Linux (installs into `~/.local/bin`, no sudo):

```sh
curl -fsSL https://raw.githubusercontent.com/SmartTarun/OpsReport.ai/main/scripts/install.sh | sh
```

Both download the archive for your system from the latest GitHub release and check its SHA-256 against the release's `SHA256SUMS` before installing. `--from <folder>` (`-From` on Windows) installs archives you built yourself with `scripts/build-cli.sh`, which cross-compiles Windows, macOS and Linux for x64 and ARM into `dist/cli/`. With Go: `go install github.com/SmartTarun/OpsReport.ai/core/cmd/opsrelease@latest`.

## Release bundles (offline)

```sh
opsrelease keygen --out keys/policy                 # keys/policy.key (0600), keys/policy.pub
opsrelease bundle create --spec oprelease.json --key keys/policy.key --out bundle.json
opsrelease bundle verify --bundle bundle.json --trust keys/policy.pub --json
opsrelease preflight     --bundle bundle.json --spec oprelease.json --trust keys/policy.pub
oprelease-apply --workspace prod --dir infra/prod --plan infra/prod/plan.bin --plan-digest <from bundle>
```

## Working with a server

Make a personal access token in the console (Repositories, Personal access tokens), then sign in once. The token is kept in your user config folder (`opsrelease/config.json`, mode 0600); `OPSRELEASE_SERVER` and `OPSRELEASE_TOKEN` override it, for CI.

```sh
opsrelease login --server https://ops.example.com      # asks for the token
opsrelease status                                      # what is live in each environment
opsrelease releases --repo acme/payments
opsrelease promote rel-000002 --env qa --wait          # follows the deployment to the end
opsrelease approvals                                   # what waits for a signed approval
opsrelease approve dep-000003 --comment "smoke tests passed"
opsrelease rollback --repo acme/payments --env prod    # shows the plan, changes nothing
opsrelease rollback --repo acme/payments --env prod --yes --wait
opsrelease engagements
opsrelease engagement northbank-payments
opsrelease scope northbank-payments
opsrelease deck northbank-payments --kind golive-readiness --out readiness.pptx
opsrelease evidence northbank-payments --out evidence.json
```

A rollback deploys the newest earlier release that succeeded in that environment (or `--to <release>`) as a new deployment: the environment's signed approvals, the policy and cost gates and the health checks apply as for any promotion, and the audit trail records it. The server refuses while another deployment is in progress there. Every server command takes `--json`. The same roles apply as in the console: a customer account sees only its own engagements and cannot promote, approve or roll back.

## What `bundle create` does

1. Pins the commit (`git rev-parse HEAD`) and refuses a dirty work tree unless `--allow-dirty`.
2. Pins each artifact by digest (`repo@sha256:...`; tags are rejected).
3. Per workspace: config root hash (`*.tf`, `*.tf.json`, `*.tfvars*`, `.terraform.lock.hcl`, CRLF-normalised, hidden dirs skipped, symlinks rejected), saved plan digest (same bytes `oprelease-apply` checks), state checksum and serial (from `state` file or `terraform state pull`).
4. Runs each OPA query (`opa eval --bundle <opa.bundle>`) against one input document `{bundleDigest, manifest, plans}`. A query may return a boolean (`allow`) or a set of strings (`deny`). Undefined or errors are a signed **deny** (fail closed).
5. Signs every result as a DSSE in-toto attestation bound to the bundle digest and writes the canonical bundle atomically.

If any policy denies, the bundle is still written as evidence, the command exits 6, and `verify` will reject it.

## What `preflight` checks (read only)

Bundle signatures and approvals, drift of config/plan/state against the pinned values, the workspace lease in `--state-dir` (live = busy, expired = warning: apply will take it over and clear the stale Terraform lock), and promotion gates (`core/pkg/policy`; none in open core, enterprise RBAC plugs in there). It never acquires a lease and never creates state.

## Release spec (`oprelease.json`)

```json
{
  "versionId": "payments-2026.12.09-1",
  "author": "release-bot@example.com",
  "artifacts": [{"name": "api", "reference": "registry.example.com/payments/api@sha256:<64 hex>"}],
  "workspaces": [
    {"name": "prod", "dir": "infra/prod", "plan": "infra/prod/plan.bin", "planJson": "infra/prod/plan.json"}
  ],
  "opa": {"bundle": "policies"},
  "policies": [
    {"id": "security.signed-images",    "category": "security", "query": "data.oprelease.security.deny"},
    {"id": "network.no-public-ingress", "category": "network",  "query": "data.oprelease.network.deny"},
    {"id": "cost.monthly-delta",        "category": "cost",     "query": "data.oprelease.cost.deny"}
  ]
}
```

Paths are relative to the spec file. `state` (a state snapshot file) is optional; without it the CLI runs `terraform state pull` in `dir`.

## JSON contract for the canvas UI

`bundle verify --json` prints `oprelease.ai/bundle-view/v1`: `bundleDigest`, `verified`, `error`, `manifest` (the `oprelease.ai/release-bundle/v1` manifest), and `policies[]` (each policy result plus `signers` and per-attestation `error`). Denied results are included so the ledger can show why a release is blocked. `preflight --json` prints `{bundleDigest, ready, busy, checks[{name, workspace, status: pass|warn|fail, detail}]}`.

## Exit codes

0 ok, 1 error, 2 usage, 3 not signed in, 4 busy, 6 not releasable (policy denied or preflight not ready), 7 bundle failed verification.

## Assumptions in this first version

- Keys are local Ed25519 files (hex seed). KMS / Sigstore signers come later behind `dsse.Signer`.
- The spec is JSON, not YAML, to stay standard-library only.
- The state checksum is over the exact bytes of the state document, so `state` file and `terraform state pull` must not be mixed between create and preflight.
- Modules referenced outside the workspace `dir` (e.g. `../modules`) are not part of the config root hash yet.
