# Tutorial 1: Hosting advice from a BRD

**Scenario.** Acme Retail (fictional) wants to move its online storefront to the
cloud before Black Friday 2027. Their BRD says: 1.2 million monthly users, 400
requests a second at peak, 99.9% availability, RTO 4 hours and RPO 15 minutes,
data must stay in the UK, PCI DSS and GDPR, Node.js with PostgreSQL, a
preference for AWS and a budget of £4,000 a month.

Maya, the forward-deployed engineer, needs a recommendation for the kick-off call.

## In the console

1. Open the engagement **Storefront move to cloud** and upload
   `examples/cloud-agent/acme-retail/brd-storefront.md` on **Documents**
   (category *Requirements*).
2. Open **Cloud agent**. Under *1. Hosting advice from the BRD*, pick
   `brd-storefront.md` and press **Recommend hosting**.
3. Open *What the agent read* to check the extracted requirements. Every value
   shows the sentence it came from. Tick *let the AI fill gaps* only if you
   want the model to propose missing values; those are marked "from AI, check".

## What you get

| | On demand | After savings |
|---|---|---|
| **AWS, managed containers, eu-west-2 (London)** (recommended) | 1,228.88 USD | 1,070.30 USD |
| Google Cloud, Cloud Run, europe-west2 (London) | 1,218.72 USD | 1,055.41 USD |
| Azure, Container Apps, uksouth (London) | 1,502.77 USD | 1,291.13 USD |

AWS is recommended although Google Cloud is slightly cheaper, because the BRD
prefers AWS and the difference is small. Each option lists its components
(ECS on Fargate x4, Application Load Balancer, RDS for PostgreSQL with a
standby in a second zone, ElastiCache, S3, CloudFront, WAF, CloudWatch) and
the ways to save, such as a one-year compute savings plan once the load is known.

The summary also says what it could not check. Here: the budget is in GBP and
the estimates are in USD, and prices are planning estimates to confirm with
each cloud's calculator.

## How it decides

- **Sizing.** Users and peak requests a second give replicas (about 100
  requests a second each), scaled for the peak event. 99.9% or more means
  high availability; 99.99% or an RTO of 15 minutes or less adds disaster
  recovery in a second region.
- **Pattern.** Containers for a containerised stack, Kubernetes only when
  asked for, serverless for spiky low-volume work, VMs otherwise.
- **Region.** Data residency picks the region on each cloud (UK: London).
- **Fit.** The preferred cloud scores 4, a Microsoft stack gives Azure 2,
  BigQuery gives Google Cloud 2, and the cheapest option scores 2. The reasons
  are printed in *Why*.
- **The model** (Copilot, or the local fallback) only writes the summary
  paragraph. If it changes a number's currency, the agent discards it and uses
  the rule-based summary.

## From a pipeline

```sh
opsrelease cloud-agent advise --brd examples/cloud-agent/acme-retail/brd-storefront.md
```

Add `--json` for the full advice. PDF and DOCX work too.

## Next

Send it to the customer: press **Draft email to the customer** (see
[tutorial 7](07-memory-ask-and-email.md)).
