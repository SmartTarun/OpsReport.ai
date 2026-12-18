# Ops-release.ai open core: signed Release Bundle library

Go 1.24, standard library only. No enterprise imports (enforced by `tools/boundarycheck`). Packages live under `core/pkg/`.

| Package | What it does |
|---|---|
| `canonical` | RFC 8785 JSON canonicalization. Rejects floats, unsafe integers, duplicate keys, invalid UTF-8. `StrictUnmarshal` also rejects unknown fields. |
| `dsse` | DSSE v1 envelopes, PAE, Ed25519 signers, keyrings, k-of-n thresholds over distinct trusted keys. |
| `intoto` | in-toto Statement v1, canonical payloads, single-subject verification. |
| `bundle` | Release Bundle manifest, content digest, OPA policy-result attestations, sealed bundle encode/decode/verify. |
| `execrecord` | Signed, hash-chained execution records (lock id, observed state) pointing at the bundle digest, lock state machine and idempotent recovery. |

## Release Bundle manifest (`oprelease.ai/release-bundle/v1`)

- `metadata`: `versionId`, `commitSha` (full SHA), `author`, `createdAt` (RFC 3339 UTC).
- `artifacts[]`: `name`, `reference` (must be `repo@<digest>`, tags rejected), `digest`.
- `stateBindings[]`: `workspace`, `configRootHash`, `planDigest`, `stateChecksum`, `stateSerial`: the state the plan was computed against.
- `policies[]`: `id`, `category` in `security | network | cost`; all three categories required.

Lists must be sorted and unique (`Normalize()` does it), so a release has exactly one encoding.
**Bundle digest** = `sha256(JCS(manifest))`.

## Attestations

Each OPA result is an in-toto statement (predicate `https://oprelease.ai/attestation/policy-result/v1`)
whose only subject is the bundle digest, signed in a DSSE envelope. `bundle.Verify` requires exactly one
trusted, allow-decision attestation per required policy, and rejects missing, denied, duplicate,
unexpected, mis-categorised, replayed-from-another-bundle, and untrusted attestations.
Changing any manifest byte changes the digest and invalidates every attestation.

## Execution records (apply-time data stays out of the bundle)

Predicate `https://oprelease.ai/attestation/execution-record/v1`. Events: `lock_acquired`,
`apply_succeeded`, `apply_failed`, `rolled_back`, `lock_released`. `Replay` enforces:

- unbroken hash chain (sequence and previous record digest), all records for this bundle;
- locks acquired only when free and released only by their holder;
- first acquisition must observe exactly the bundle's pinned state (drift detection);
- after `apply_failed` or `rolled_back`, the next record for that workspace must be `lock_released`.

`Recover` returns the records that release every held lock (a mid-apply crash is first marked
`apply_failed`). It returns nothing on a clean chain, so retries are safe. `Append` treats a
re-sent identical record as a no-op and a different record at the same sequence as a fork.

## Tests

```
go test -race ./...                                  # everything
cd core && go test ./pkg/bundle -run Golden -update            # regenerate vectors (deliberate schema change only)
python3 -I scripts/crosscheck_vectors.py core/pkg/bundle/testdata/golden.json   # independent check (needs `cryptography`)
```

Known-good vectors live in `core/bundle/testdata/golden.json` and are cross-checked by an independent
Python implementation. Integration tests in `core/pkg/execrecord/promote_integration_test.go` (tag `integration`) drive promotion against the core `memlock`
Terraform lock backend, covering success, failed apply, crash after failure, crash mid-apply, and a
tampered bundle on disk (no lock is ever taken).

## Not in this library yet

Key management and trust-root distribution, Sigstore/KMS signers, the real Terraform backend
adapter, and ledger storage. They plug in through `dsse.Signer`/`dsse.Verifier` and the record API.
