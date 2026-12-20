# Commit-to-infrastructure flow on LocalStack

```
 Browser ──"Sign in with GitHub"──▶ oprelease-server ◀── push webhook (HMAC) ── GitHub
                                        │
   1 checkout exact commit (App token via env, never argv)
   2 terraform init/plan ─▶ Release Bundle: commit, OCI digests, plan digest,
                            state checksum, config root hash + signed OPA verdicts
       policy deny ─▶ BLOCKED (nothing applied, commit status = failure)
   3 preflight: signatures, drift, lease, promotion gates
   4 tfapply under a fenced lease (Terraform S3 backend + DynamoDB lock in LocalStack)
       apply fails ─▶ rollback to known-good under the same lease
   5 verify health contract (oprelease.health.json)
       healthy   ─▶ SUCCEEDED, release becomes known-good, monitor watches it
       unhealthy ─▶ re-plan known-good commit, prove same config root hash,
                    re-sign, apply, re-verify ─▶ ROLLED_BACK
                                        │
            /metrics (Prometheus), /api/runs, /api/health, GitHub commit status
```

The open-core packages behind it: `core/pkg/github` (webhook, OAuth, App
tokens, statuses, checkout), `core/pkg/webauth` (login + sessions),
`core/pkg/pipeline` (the flow), `core/pkg/monitor` (probes, verification gate,
metrics), `core/pkg/awsapi` (SigV4 client, no SDK), `core/pkg/server` (HTTP).
Enterprise RBAC plugs into `pipeline.Config.Gates`.

## Run the end-to-end test

Needs Docker, Go 1.24, terraform 1.9+, opa 0.70 and git.

```sh
make localstack-up   # LocalStack 4.4 on :4566
make e2e             # ~3 minutes
make localstack-down
```

`core/e2e/flow_test.go` drives the real server handler, real terraform and opa,
and LocalStack, with a fake GitHub (OAuth, statuses) and a local git repo built
from `examples/localstack-app`. Steps:

1. GitHub login; API is closed before it.
2. Forged webhook signature is rejected.
3. Push v1: bundle verifies offline, policies allow, preflight ready, apply,
   health green; S3 bucket + object, SQS queue and DynamoDB table exist;
   commit statuses `pending,success`; v1 becomes known-good.
4. Webhook redelivery returns the original run (idempotent).
5. Monitor reports every service and resource up in `/metrics`.
6. Public S3 ACL is denied by the signed security policy; state untouched.
7. Release that breaks the health contract is rolled back to v1 automatically.
8. Crashed runner (expired lease + stale Terraform lock in DynamoDB): next
   release takes over the lease and force-unlocks exactly that lock.
9. Failed apply is rolled back to known-good under the same lease; lease released.
10. Out-of-band deletion of the queue is detected by the monitor.

## Run the stack against your GitHub repo

1. Create a GitHub App: callback URL `http://localhost:8080/auth/callback`,
   webhook URL (see step 4), a webhook secret, permissions Contents: read,
   Commit statuses: read & write, Metadata: read; subscribe to **Push**.
   Install it on the app repository and note the App ID and installation ID.
2. `cp deploy/localstack/.env.example deploy/localstack/.env` and fill it in.
   Put the App private key in `deploy/localstack/keys/github-app.pem`.
3. `make up` (creates a local policy signing key, builds the image, starts
   LocalStack and the server). Open http://localhost:8080 and sign in.
4. GitHub cannot reach localhost. Forward deliveries with the GitHub CLI:
   `gh webhook forward --repo OWNER/REPO --events push --url http://localhost:8080/webhooks/github --secret "$GITHUB_WEBHOOK_SECRET"`.
5. The app repository needs `oprelease.json`, `oprelease.health.json`, an OPA
   policy directory and Terraform root modules that accept `var.aws_endpoint`
   (copy `examples/localstack-app`), with `.terraform.lock.hcl` committed:
   init runs with `-lockfile=readonly` so a commit always has one config root
   hash. Push to `main`.

| Variable | Meaning |
|---|---|
| `OPRELEASE_SIGNING_KEY` | Ed25519 seed file from `oprelease keygen` (policy attestations) |
| `OPRELEASE_TRUST` | extra trusted public keys, comma separated |
| `GITHUB_WEBHOOK_SECRET` (`_FILE`) | required; unsigned webhooks are refused |
| `GITHUB_CLIENT_ID`, `GITHUB_CLIENT_SECRET` | OAuth login |
| `GITHUB_APP_ID`, `GITHUB_APP_INSTALLATION_ID`, `GITHUB_APP_PRIVATE_KEY_FILE` | checkout + commit statuses (or `GITHUB_TOKEN`) |
| `OPRELEASE_ALLOWED_LOGINS` | GitHub logins allowed to sign in (empty = nobody) |
| `OPRELEASE_CUSTOMERS` | customer sponsor logins: they see only the engagements that invite them (plus the sample), ask the assistant and give the customer's sign-off, and change nothing else |
| `OPRELEASE_PEOPLE` | display names shown instead of logins, e.g. `maya=Maya Patel;acme-sponsor=Dana Reed` |
| `OPRELEASE_ADMINS` | logins that may change server-wide settings such as the AI provider (empty = anyone who is not a customer) |
| `OPRELEASE_METRICS_TOKEN` | lets a Prometheus scraper read `/metrics` with `Authorization: Bearer <token>`; without it `/metrics` needs a sign-in |
| `OPRELEASE_APPROVERS` | who may approve each environment, e.g. `qa=qa-lead,release-manager;prod=qa-lead,release-manager` (unset = anyone except the pusher and requester) |
| `OPRELEASE_SESSION_KEY` | >= 32 chars; random per boot if unset |
| `OPRELEASE_RELEASE_BRANCHES` | default: the repository's default branch |
| `AWS_ENDPOINT_URL` | LocalStack endpoint; unset = real AWS |
| `OPRELEASE_STATE_BUCKET`, `OPRELEASE_LOCK_TABLE` | Terraform backend, created on boot |

## Known limits

- One GitHub App installation per server (multi-installation is fleet management, enterprise).
- Leases are file-based (single server). A networked lease store is the next step for HA.
- The Docker image's runtime stage was not built in the authoring sandbox (no Debian mirror access); the Go build stage was.
- `terraform plan` runs with `-lock=false`; a plan made stale by a concurrent apply is rejected by `terraform apply`.
