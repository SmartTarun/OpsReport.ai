## What changed

## Tests (written before the code)
- [ ] Unit
- [ ] Integration (`-tags integration`)
- [ ] State-lock recovery (`-tags lockrecovery`), if this touches state or locks

## Boundary
- [ ] core does not import enterprise
- [ ] enterprise uses only `core/pkg/...`
- [ ] State mutations are idempotent; locks release on failure and rollback
