# Tutorial 4: Cost optimisation

**Scenario.** Acme Retail's finance team asks why the cloud bill keeps
growing. The FDE runs the cloud agent on the production plan with a month of
utilisation, and on the development plan.

## Inputs

- The Terraform plan or state (`terraform show -json`).
- Optional utilisation per resource address, exported from CloudWatch, Azure
  Monitor or Cloud Monitoring: average and p95 CPU, days observed, whether a
  volume was attached (`usage-prod.json`).

```json
{ "aws_instance.reporting": { "cpuAvg": 1.2, "cpuP95": 3.0, "days": 30 } }
```

## Run it

Console: add `plan-prod.json` under **Plans**; the utilisation file goes in the
API body as `usage`. From a pipeline:

```sh
opsrelease cloud-agent scan --plan prod=plan-prod.json --usage usage-prod.json --env prod --production
opsrelease cloud-agent scan --plan dev=plan-dev.json --env dev
```

## What you get for production

About 170 USD a month of savings:

| Finding | Resource | Saves a month |
|---|---|---|
| Instance is bigger than it needs to be (p95 CPU low) | `aws_instance.storefront[0]` and `[1]` | 70.08 each |
| Volume is not attached to anything | `aws_ebs_volume.old_backup` | 16.00 |
| gp2 volume can move to gp3 | `aws_ebs_volume.search_data` | 10.00 |
| Elastic IP is not in use | `aws_eip.old_bastion` | 3.65 |
| Instance looks idle | `aws_instance.reporting` | not priced (older type) |
| Logs are kept forever, no lifecycle rules, older database generations | | advice only |

## What you get for development

193.41 USD a month, and the gate passes (cost findings never fail it):

| Finding | Saves a month |
|---|---|
| Multi-AZ database outside production | 127.71 |
| One NAT gateway per zone outside production (3 gateways, keep 1) | 65.70 |

Production rules are different on purpose: with **production** ticked, the
agent keeps Multi-AZ and a NAT gateway per zone, because they buy availability.

## How prices work

Estimates use the bundled offline price table, the same one the release cost
gate uses. No pricing API is called. When a resource type is not in the table
(for example an older generation like `m4.large`), the finding is still shown
with no saving rather than a guessed number. Treat amounts as planning
estimates.
