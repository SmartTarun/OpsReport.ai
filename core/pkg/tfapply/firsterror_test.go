package tfapply

import "testing"

func TestFirstErrorIsShown(t *testing.T) {
	got := firstError([]byte("module.x: Creating...\nError: creating SQS Queue (q): api error InternalFailure: Service 'sqs' is not enabled.\n\n  with module.x,\n"))
	if got != ": Error: creating SQS Queue (q): api error InternalFailure: Service 'sqs' is not enabled." {
		t.Fatalf("%q", got)
	}
	if firstError([]byte("plain failure")) != "" {
		t.Fatal("no Error: line means nothing added")
	}
}
