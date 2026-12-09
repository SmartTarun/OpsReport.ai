#!/usr/bin/env bash
# Makes the CI suites required merge checks on main. Run once as a repo admin:
#   scripts/require-checks.sh OWNER/REPO
set -euo pipefail
repo="${1:?usage: $0 OWNER/REPO}"
gh api -X PUT "repos/${repo}/branches/main/protection" --input - <<JSON
{
  "required_status_checks": {
    "strict": true,
    "contexts": ["boundary", "unit", "integration", "lock-recovery", "core-standalone"]
  },
  "enforce_admins": true,
  "required_pull_request_reviews": { "required_approving_review_count": 1, "require_code_owner_reviews": true },
  "restrictions": null,
  "required_linear_history": true,
  "allow_force_pushes": false,
  "allow_deletions": false
}
JSON
echo "Required checks set on ${repo}@main"
