package oprelease.security

import rego.v1

changes contains rc if {
	some ws
	some rc in input.plans[ws].resource_changes
	not "delete" in rc.change.actions
}

deny contains msg if {
	some rc in changes
	rc.type == "aws_s3_bucket_acl"
	startswith(object.get(rc.change.after, "acl", ""), "public")
	msg := sprintf("%s: S3 ACL %q makes the bucket public", [rc.address, rc.change.after.acl])
}

deny contains msg if {
	some rc in changes
	rc.type == "aws_sqs_queue"
	not rc.change.after.sqs_managed_sse_enabled
	object.get(rc.change.after, "kms_master_key_id", null) == null
	msg := sprintf("%s: SQS queue must be encrypted at rest", [rc.address])
}

deny contains msg if {
	count(input.manifest.artifacts) == 0
	msg := "release has no digest-pinned artifacts"
}
