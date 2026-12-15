package oprelease.network

import rego.v1

changes contains rc if {
	some ws
	some rc in input.plans[ws].resource_changes
	not "delete" in rc.change.actions
}

deny contains msg if {
	some rc in changes
	rc.type == "aws_s3_bucket_public_access_block"
	some flag in ["block_public_acls", "block_public_policy", "ignore_public_acls", "restrict_public_buckets"]
	rc.change.after[flag] == false
	msg := sprintf("%s: %s must be true", [rc.address, flag])
}

deny contains msg if {
	some rc in changes
	rc.type == "aws_security_group_rule"
	rc.change.after.type == "ingress"
	"0.0.0.0/0" in rc.change.after.cidr_blocks
	msg := sprintf("%s: public ingress from 0.0.0.0/0", [rc.address])
}
