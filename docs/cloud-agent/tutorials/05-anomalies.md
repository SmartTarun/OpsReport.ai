# Tutorial 5: Spend and security anomalies

**Scenario.** On 14 December 2026 Acme Retail's AWS spend jumps from about
400 USD a day to 1,290 USD. On 15 December the number of IAM changes jumps
from 2 to 5 a day to 41. Nobody noticed. The cloud agent would have.

## Inputs

Daily series you already export from Cost Explorer, Azure Cost Management,
GCP billing export, CloudTrail or your monitoring tool (`series-prod.json`):

```json
[
  { "name": "aws.spend.daily", "kind": "cost", "unit": "USD", "cloud": "aws",
    "points": [ { "t": "2026-11-01T00:00:00Z", "v": 403.66 }, ... ] },
  { "name": "aws.iam.changes", "kind": "security", "unit": "count", "points": [ ... ] },
  { "name": "storefront.error_rate", "kind": "performance", "unit": "%", "points": [ ... ] }
]
```

`kind` is `cost`, `security` or `performance`.

## Run it

Console: add `series-prod.json` under **Metrics** with the plan and press
**Scan**. Pipeline:

```sh
opsrelease cloud-agent scan --plan prod=plan-prod.json --series series-prod.json --env prod --production
```

## What you get

| Finding | Severity | Detail |
|---|---|---|
| Spend jumped (`aws.spend.daily`) | high | On 14 Dec 2026 aws.spend.daily rose to 1290 USD against a typical 411.70 USD (+213%, robust z 106.6). That is about 878.30 USD above a normal day. |
| Unusual security activity (`aws.iam.changes`) | high | On 15 Dec 2026 aws.iam.changes rose to 41 against a typical 4 (+925%, robust z 25.0). |

The error-rate series moves between 0.31% and 0.50% and is **not** flagged:
small wobbles are noise.

Two high anomalies fail the release gate by default (`MaxAnomalies` 0), so
an unexplained spend spike or a burst of IAM changes stops a release until
someone looks.

## How it works

For each series the agent compares each day with the 14 days before it,
using the median and the median absolute deviation instead of the mean and
standard deviation, so one earlier spike does not hide the next one. A point
is an anomaly when its robust z-score is above 3.5 **and** it changed by at
least 50% from the median. Each series reports at most its worst point. Cost
spikes are high from a large jump, security spikes are at least high,
performance drops are reported only when they hurt.

No model is involved, and no data leaves the machine.
