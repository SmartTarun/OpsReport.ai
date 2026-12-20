package pipeline

import (
	"errors"
	"strings"
	"testing"
)

func TestLockHint(t *testing.T) {
	e := lockHint(errors.New("terraform init: exit 1: the current package for registry.terraform.io/hashicorp/aws 5.80.0 doesn't match any of the checksums previously recorded in the dependency lock file"), "infra")
	if !strings.Contains(e.Error(), "terraform providers lock -platform=linux_amd64 -platform=windows_amd64") || !strings.Contains(e.Error(), "infra/.terraform.lock.hcl") {
		t.Fatal(e)
	}
	other := errors.New("terraform init: exit 1: backend unreachable")
	if lockHint(other, "infra") != other {
		t.Fatal("unrelated errors are left alone")
	}
}
