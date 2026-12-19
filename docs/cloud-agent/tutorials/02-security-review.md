# Tutorial 2: Security review before a release

**Scenario.** Acme Retail's platform team has a Terraform plan for production
across AWS, Azure (loyalty service) and Google Cloud (analytics). Before the
release goes out, the cloud agent reviews it.

## In the console

1. **Cloud agent** tab, *2. Security, vulnerability, cost and anomaly scan*.
2. **Plans**: `plan-prod.json`. Environment `prod`, tick **production**.
3. Press **Scan**.

## From a pipeline

```sh
cd examples/cloud-agent/acme-retail
terraform show -json tfplan > plan-prod.json      # in a real pipeline
opsrelease cloud-agent scan --plan prod=plan-prod.json --env prod --production \
  --sign policy.key --out cloud-agent-report.json
```

The command exits with code 6 when the gate fails, so the pipeline stops.

## What you get

Score 0 out of 100 on 23 resources, and the gate fails. Six critical findings:

| Finding | Resource |
|---|---|
| Database is reachable from the internet | `aws_db_instance.legacy_reports` |
| S3 bucket is publicly readable | `aws_s3_bucket_acl.product_images` |
| Admin or database port open to the internet | `aws_security_group.web` (SSH from 0.0.0.0/0) |
| Admin or database port open to the internet | `azurerm_network_security_group.loyalty` (RDP) |
| Bucket is public | `google_storage_bucket_iam_member.exports` (allUsers) |
| Admin or database port open to the internet | `google_compute_firewall.analytics` (PostgreSQL) |

High: a wildcard IAM policy for the CI deployer, an unencrypted database and an
Azure storage account that allows public blobs. Medium: an unencrypted EBS
volume, IMDSv1 on one instance, no customer-managed S3 encryption and TLS 1.0
on Azure storage. Each finding has a fix in plain words.

## Accepting a risk

If a finding is deliberate, press **Accept risk** and give a reason (for
example "product images are public by design, served through CloudFront").
The acceptance is written to the engagement's memory with your name. The next
scan still shows the finding, marked *accepted*, but it no longer fails the
gate or lowers the score. You can revoke it later; both actions stay in the
history.

## The signed report

**Download signed report** gives a DSSE envelope signed with the policy key.
Its digest is printed under the score. Put the envelope in the release bundle:
an auditor can verify that the report is the one the gate saw, without
trusting the server.

## Rules

21 security rules: 9 for AWS, 6 for Azure and 6 for Google Cloud. They are in
`core/pkg/cloudagent/security.go`; each has an id such as
`SEC-AWS-S3-PUBLIC`, so you can tune the gate or accept by rule.
