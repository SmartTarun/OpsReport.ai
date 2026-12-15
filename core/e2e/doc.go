// Package e2e holds the end-to-end flow test (build tag "e2e"): GitHub login,
// signed push webhook, commit-triggered release against LocalStack with real
// terraform/opa/git, policy block, autonomous rollback, Terraform state-lock
// recovery and live service monitoring. Run it with `make e2e`.
package e2e
