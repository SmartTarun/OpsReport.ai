# Ops-release.ai for Forward Deployed Engineers

Forward Deployed Engineers live between a customer's business and their
infrastructure. A typical week: read the statement of work and the security
requirements, turn them into infrastructure and pipelines, deploy to the
customer's environments, chase approvals, answer "are we ready for go-live?",
and prove to the customer's auditor what changed and who allowed it. Today
that is spread across a document drive, a ticket tool, a CI server, a cloud
console and spreadsheets.

Ops-release.ai puts the whole engagement in one place.

## What an FDE gets

| Need | In Ops-release.ai |
|------|--------------|
| Know what needs me today | **My day**: engagements by go-live date, sign-offs waiting for me, drafts to review, latest deployments |
| See every engagement at once | **Dashboard**: user stories by status, agreements signed or waiting, deployment approvals and monthly cost against budget, per customer |
| Keep the customer's context | **Engagements**: one workspace per customer with its documents (PDF, Word, Markdown, CSV, YAML, Terraform), searchable |
| Turn the business ask into work | **Business requirements** with priority, acceptance criteria, owner and status; the customer signs off each one, and the signature is voided if the wording changes |
| Get answers fast | **Engagement assistant** on a local Llama model: "what is the budget?", "are we ready for go-live?", "which requirements are open?", with citations to the documents, requirements and live delivery data |
| Start the delivery | The assistant **drafts the pipeline** (`.oprelease.yml`: modules, workspaces, compliance policies, cost budget, health checks) and a **go-live plan** from the requirements; both are validated and traced to requirement ids |
| Stay in control | Nothing the assistant drafts is used until a person signs it off; it is then committed to a review branch, never straight to production |
| Ship safely | The same signed release goes dev to QA to production, with signed approvals, policy and cost gates, environment locks, health checks and automatic rollback |
| See how it all connects | **Engagement map**: customer, documents, requirements, deliverables, repositories, environments and people, linked in the data layer with full history |
| Look into the customer's data | **Data, Databases**: connect PostgreSQL, browse schemas and tables, run read-only queries, keep business notes, or ask a question in plain words and the assistant writes the query; passwords are encrypted and every query is recorded |
| Show the customer's figures | **Data, Dashboards**: tiles from any query or answer as a number, bar chart, line chart or table; the assistant can suggest tiles |
| Prove it | **Compliance evidence** pack: every sign-off and approval re-verified, signed policy attestations, and a tamper-evident audit trail, downloadable as one file |
| Write the code | A built-in editor with file explorer, tabs, search, source control, command palette and live pipeline validation |

## Why customers and security teams accept it

- **Customer data stays on the machine.** The assistant runs on a local model
  through Ollama. No document is sent to a hosted AI service, and there is no
  per-token cost. Without a model it still answers from search.
- **Signatures, not tickets.** Sign-offs and approvals are Ed25519-signed
  statements bound to the exact content they approve.
- **Read-only assistant.** It cannot deploy, approve or change requirements.
- **Runs anywhere.** One Go binary with an embedded database; works in
  disconnected customer networks.

## A day with Ops-release.ai

1. Open **My day**: Globex goes live in 12 days, two deployments wait for my
   sign-off, Acme has two must-have requirements open.
2. Open **Acme Bank / Payments platform**, upload the new security
   requirements, add them as business requirements.
3. Ask the assistant "Draft the pipeline for this engagement". Review the
   draft: PostgreSQL and VPC modules, encryption and WAF policies, the $4,000
   budget, latency and error-rate health checks, each traced to a requirement.
4. Sign it off and commit it to a review branch; the pipeline runs on merge.
5. Promote to QA, get the customer's sign-off on delivered requirements.
6. Download the evidence pack for the customer's change board.

## Getting the local model

```
ollama pull llama3.1:8b        # once
OPRELEASE_AI_MODEL=llama3.1:8b # default; "off" for search-only answers
OPRELEASE_AI_URL=http://localhost:11434
```
