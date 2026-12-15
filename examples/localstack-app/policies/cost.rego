package oprelease.cost

import rego.v1

max_new_resources := 25

max_provisioned_capacity := 25

changes contains rc if {
	some ws
	some rc in input.plans[ws].resource_changes
	"create" in rc.change.actions
}

deny contains msg if {
	count(changes) > max_new_resources
	msg := sprintf("release creates %d resources, budget is %d", [count(changes), max_new_resources])
}

deny contains msg if {
	some ws
	some rc in input.plans[ws].resource_changes
	rc.type == "aws_dynamodb_table"
	rc.change.after.billing_mode == "PROVISIONED"
	rc.change.after.read_capacity + rc.change.after.write_capacity > max_provisioned_capacity
	msg := sprintf("%s: provisioned capacity above %d units", [rc.address, max_provisioned_capacity])
}
