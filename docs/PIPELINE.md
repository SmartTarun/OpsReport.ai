# Pipeline file: `.oprelease.yml`

Each repository describes its release in one file at its root (YAML, or
JSON with the same fields). Developers own the file; the platform team owns
environments, approvals, the module catalog and the server.

Editor autocomplete and validation: add this first line and use any editor
with the YAML language server (VS Code, JetBrains, Neovim):

```yaml
# yaml-language-server: $schema=https://<your-oprelease>/schema/oprelease.json
```

The console validates the file on every view (Repository -> Pipelines) and
shows problems with line numbers. An empty repository offers a starter file.
A complete example: [examples/pipeline/.oprelease.yml](../examples/pipeline/.oprelease.yml).

## The release flow (fixed)

```
checks -> plan -> signed bundle (policy + cost gates) -> preflight
       -> approvals -> lease-locked apply -> verify -> known-good | rollback
```

The order is fixed and no stage can be skipped. The file configures each
stage. Approvals are not in the file: they belong to the environment
(lifecycle configuration), so a repository cannot lower its own approval bar.

## Sections

| Section | What it does |
|---|---|
| `version` | Always `1`. |
| `name` | Pipeline name; defaults to the repository name. |
| `trigger.branches` | Branch globs that release (`*` within a segment, `**` across). Default: the default branch. |
| `trigger.paths` | Only release when a changed file matches (hosted repositories). |
| `variables` | Terraform variables for every environment, passed as `TF_VAR_*`. Maps and lists are JSON-encoded. `environment` and `aws_endpoint` are set by Ops-release.ai and cannot be overridden. |
| `artifacts` | Container images released with the infrastructure, pinned by `@sha256:` digest. |
| `modules` | Catalog modules by exact version. Each is vendored into every workspace as `.modules/<name>` (use `source = "./.modules/<name>"`), covered by the config root hash and sealed in the bundle. |
| `workspaces` | Terraform root modules: `name`, `dir`, `dependsOn`, per-workspace `variables`. Applied in dependency order, each under its own lease and state lock. |
| `checks` | Before planning: `terraform: fmt` (fmt -check) or `terraform: validate` in every workspace, or `run: <shell>` at the repository root without server credentials (the server must set `OPRELEASE_RUN_SCRIPTS=true`). Any failure stops the release. |
| `policies` | OPA rules (`dir`, `rules[id, category, query]`). At least one `security` and one `network` rule. Each result is a signed attestation in the bundle. |
| `cost` | Budget for the built-in cost gate: `maxIncrease` (per change, per month), `monthlyLimit` (total after the change), `denyUnpriced`. |
| `monitoring` | Verification after apply: `window`, `interval`, `consecutive`, `timeout`, `probes`. Failing it rolls back to the last known-good bundle automatically. |
| `environments.<env>` | Overrides: `variables`, `cost` (replaces the default budget), `probes` (added to the default probes). |

### Probes

`http` (url, expectStatus), `prometheus` (url, query, min and/or max: any
server with the Prometheus query API, including OpenTelemetry metrics stored
in Prometheus, Mimir, Thanos or VictoriaMetrics), `sqs_queue`, `s3_bucket`,
`s3_object`, `dynamodb_table`, `localstack`.

## Cost analysis

Every bundle built from a pipeline file carries a signed `cost.budget`
attestation. The estimate is computed offline from each plan
(`terraform show -json`) with a built-in list-price table (AWS us-east-1
on-demand, 730 hours a month): instances, RDS, ElastiCache, NAT gateways,
load balancers, EKS, EBS, provisioned DynamoDB, EIPs, KMS keys and more.
Usage-priced resources (S3, SQS, Lambda) are listed but not estimated. A
different table (other regions, negotiated prices, other currencies) can be
given with `OPRELEASE_PRICES=/path/prices.json`. Rollbacks are never blocked
by cost.

## Module catalog

The catalog is a repository hosted by Ops-release.ai (default
`platform/modules`, set with `OPRELEASE_MODULES_REPO`): one folder per
module, one tag per release named `<module>/v<major.minor.patch>`. The
Modules page lists each module's versions, inputs (from `variables.tf`),
outputs and README. Pipelines pin exact versions; releases record the tag
and commit they vendored.

## Compatibility

Repositories without `.oprelease.yml` keep working with `oprelease.json` and
`oprelease.health.json`. When both exist, `.oprelease.yml` wins.
