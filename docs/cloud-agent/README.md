# Cloud agent and QE agent

The cloud agent reviews a customer's AWS, Azure and Google Cloud estate from
Terraform, and turns a business requirements document (BRD) into a hosting
recommendation with a monthly cost. The QE agent reads test results, coverage
and defects and says whether a release is ready.

Both are part of the open-core engine (`core/`). They are **read-only**: they
never change infrastructure, never call a cloud API and never send email.
The fleet view across many customers is an Enterprise module (`enterprise/fleet`).

## What it does

| Area | What the agent does | Where the facts come from |
|---|---|---|
| Hosting advice | Reads a BRD (PDF, DOCX, Markdown, text), extracts load, availability, RTO/RPO, regions, compliance, budget and stack, then recommends a cloud, pattern and region with a monthly estimate for AWS, Azure and GCP | Rules and a bundled planning price list (`core/pkg/cloudagent/hosting.json`) |
| Security | 21 rules for public storage, open admin ports, unencrypted data, wildcard IAM, IMDSv1, missing CloudTrail and more | `terraform show -json` (plan or state) |
| Vulnerabilities | Triage of Trivy, Grype and SARIF (Checkov, tfsec, Semgrep, CodeQL) output, deduplicated across scanners, with a vulnerability report: SLA due dates, overdue items, the upgrades that close the most | The customer's own scanners |
| Cost | Idle and oversized instances, gp2 to gp3, unattached volumes, unused IPs, NAT per AZ, Multi-AZ outside production, log retention, lifecycle rules, Spot for non-production | Plan plus optional utilisation |
| Anomalies | Robust z-score (median and MAD) on daily spend, security activity and performance metrics | Metric series you export |
| Quality (QE agent) | Pass rate, flaky tests, regressions, slow tests, coverage and its delta, open defects, MTTR, escape rate, a readiness verdict | JUnit XML, Cobertura/LCOV/Go coverage, defects JSON |

Every number, finding and score is rule-based, so the same input always gives
the same output. An AI model only writes explanations and email drafts. GitHub
Copilot is the recommended model; if it is not connected the agent uses a local
Ollama model, and with no model at all it uses templates. Model text that does
not match the facts (for example a different currency) is dropped in favour of
the template.

## Trust properties

- **Signed reports.** Scan reports and vulnerability reports are DSSE envelopes
  signed with the policy key, so they can go into the release bundle. The
  digest is stable: the same report always has the same digest.
- **Release gate.** `cloudagent.Gate` is a `policy.Gate`: fail-closed and side
  effect free. It fails on critical or high findings by default, on anomalies,
  on a minimum score or a budget.
- **Memory in the database.** Each engagement has its own memory (SQLite):
  scans, accepted risks, notes, advice and email drafts. It is append-only and
  hash-chained; database triggers refuse updates and deletes, and `Verify`
  checks the chain at start-up. Accepting a risk needs a reason and is
  recorded with who accepted it.
- **Isolation.** Memory and document search are scoped to one engagement.
  Customers can read their engagement but cannot run the agent.
- **No external services.** No ITSM, no SaaS scanners, no cloud credentials.

## Tutorials

All tutorials use **Acme Retail**, a fictional retailer, and the dummy files in
[`examples/cloud-agent/acme-retail`](../../examples/cloud-agent/acme-retail).

1. [Hosting advice from a BRD](tutorials/01-hosting-advice-from-a-brd.md)
2. [Security review before a release](tutorials/02-security-review.md)
3. [Vulnerability management and the vulnerability report](tutorials/03-vulnerability-management.md)
4. [Cost optimisation](tutorials/04-cost-optimisation.md)
5. [Spend and security anomalies](tutorials/05-anomalies.md)
6. [Release readiness with the QE agent](tutorials/06-qe-readiness.md)
7. [Agent memory, questions over documents and email drafts](tutorials/07-memory-ask-and-email.md)
8. [Agent-to-agent skills](tutorials/08-agent-to-agent.md)

## Running it

The server turns the agent on by default (`OPRELEASE_CLOUD_AGENT=off` turns
it off). Open an engagement and pick the **Cloud agent** tab.

| Variable | Default | Meaning |
|---|---|---|
| `OPRELEASE_AI_DEFAULT` | `copilot` | Recommended model: GitHub Copilot, with the local model as fallback |
| `OPRELEASE_COPILOT_BRIDGE` | `http://127.0.0.1:4319` | Copilot bridge address |
| `OPRELEASE_AI_URL`, `OPRELEASE_AI_MODEL` | | Local Ollama fallback |
| `OPRELEASE_AI_EMBED_MODEL` | | Optional embedding model for document search (BM25 only without it) |

The same checks run from the command line, for pipelines:

```sh
opsrelease cloud-agent advise --brd brd.md
opsrelease cloud-agent scan --plan prod=plan.json --scanner trivy.json --env prod --production \
  --sign policy.key --out report.json --vuln-report vulnerabilities.md
opsrelease qe review --junit run1.xml --junit run2.xml --coverage coverage.lcov --defects defects.json
```

`cloud-agent scan` and `qe review` exit with code 6 when the gate fails.

## API

All routes sit under `/api/engagements/{id}/cloud-agent/` and need the
"ask assistant" permission. Writes need the `X-Requested-With` header.

| Method and path | Does |
|---|---|
| `GET status` | Which model is answering, and why |
| `POST extract` | BRD or SOW to structured requirements (`documentId`, or `name` + `text`/`base64`; `refine` lets the model fill gaps) |
| `POST advise` | Hosting recommendation |
| `POST scan` | Report, digest, signed envelope, gate result, and for scanner input the vulnerability report (JSON, Markdown, signed) |
| `POST email` | Email draft about a scan or a recommendation (never sent) |
| `POST ask` | Question answered from the engagement's documents and notes, with sources |
| `GET memory`, `POST memory/notes`, `POST accept` | Agent memory, notes, accepting or revoking a risk |
| `POST skills/{skill}` | Run any registered skill, including hand-offs between agents |
