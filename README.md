# Oprelease.ai

Pipeline governance where compliance is a cryptographic property of the release
bundle, not a ticket in an external ITSM.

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
