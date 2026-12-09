# Lease-based Terraform lock manager (Open-Core)

Packages: `core/pkg/lease`, `core/pkg/journal`, `core/pkg/tfapply`, CLI `core/cmd/oprelease-apply`.
Go 1.24, one dependency (`golang.org/x/sys`, Windows only). Nothing here imports `enterprise/`
(enforced by `tools/boundarycheck`). `lease.AsLocker` makes the fenced lease a `lock.Locker` and passes `locktest.Run`.

## Guarantees
| Event during apply | Terraform state lock | Lease | Journal |
|---|---|---|---|
| Success | released by terraform | released | `apply.succeeded`, `lease.released` |
| terraform exits non-zero | probed, force-unlocked if left | released after optional rollback | `apply.failed`, `rollback.*` |
| SIGINT/SIGTERM to runner | terraform gets SIGTERM / CTRL_BREAK, then SIGKILL after kill-grace; stale lock force-unlocked | released | `apply.interrupted`, `recovery.force_unlock` |
| Runner SIGKILLed / node lost | terraform dies with it (Pdeathsig / Job Object); lock left | expires after TTL | next runner: `recovery.lease_takeover` + `recovery.force_unlock` |
| Lease lost (fenced out) | terraform stopped; **never** force-unlocked by the loser | left to the new holder | `apply.interrupted` (cause `lease: lost`) |
| Same (workspace, planDigest) re-run | untouched | not taken | `apply.skipped` |

## Design rules
- **Fencing token**: every new holder gets a higher token; release/renew only act if holder+token still match. Release leaves a tombstone so tokens never go backwards.
- **Force-unlock only while provably holding the lease**: lease is renewed immediately before every `force-unlock`.
- **Takeover grace**: after a dead holder's expiry we wait `Heartbeat + KillGrace` so a partitioned-but-alive runner has time to notice loss and kill its terraform.
- **Plan pinning**: the saved plan's sha256 must equal the bundle's `planDigest` before any lock is taken.
- **Rollback** runs under the same lease (spec step 5: autonomous rollback = apply of the known-good bundle's plan through the same wrapper). Panics in rollback are contained; the lease is still released.
- **Journal**: append-only JSONL, sha256 hash-chained; `journal.Head()` is the value to sign into the release bundle.

## Known limits (to decide next)
- `FileStore` is single-host / shared-volume. A networked store (DynamoDB conditional put, etcd, Postgres) plugs in behind `lease.Store`.
- Lock probing uses `terraform plan -refresh=false -lock-timeout=0s`; backends with a lock API (e.g. S3 + DynamoDB) can implement a cheaper probe.
- Terraform backends do not accept fencing tokens, so safety against a frozen-but-alive runner rests on heartbeat-loss kill + takeover grace, not on the backend.

## Tests (TDD)
`make unit lock-recovery core-standalone`
- `core/pkg/lease`: contract suite run against Mem and File stores (contention, expiry takeover, idempotent re-acquire, stale release, monotonic tokens, 16-way races, cross-instance races, heartbeat + loss).
- `core/pkg/journal`: chain, tamper detection, multi-writer append.
- `core/pkg/tfapply` unit: success, idempotency, retry after failure, digest mismatch, busy, rollback (ok / error / panic), cancellation, lease loss, takeover recovery, lock-info parsing.
- `core/pkg/tfapply` recovery (`-tags lockrecovery`, Linux, real processes + `core/internal/faketf`): SIGKILL runner mid-apply, SIGTERM runner, hung terraform ignoring SIGTERM, failed apply, 3 concurrent runners apply exactly once.
