# Release Canvas (open-core UI)

Interactive node canvas: linear stage nodes (Build, Test, Promote), hexagonal
Release Bundle nodes with compliance indicators, and a floating visual ledger
(live diffs, OPA results, one-click rollback). Talks to the engine's public API only.

Enterprise-only panels (RBAC admin, tenant switcher, fleet view, compliance
reports) live in `enterprise/ui` and register as canvas plugins. The canvas
must never import from `enterprise/ui`.
