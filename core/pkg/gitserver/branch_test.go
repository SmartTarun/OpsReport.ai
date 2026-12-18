package gitserver

import (
	"context"
	"errors"
	"testing"
)

func TestCreateBranch_FromBranchOrCommit(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.srv.Create(ctx, "acme", "infra", "")
	c1, _ := e.srv.Commit(ctx, CommitRequest{Owner: "acme", Name: "infra", Branch: "main", Author: "a", Message: "1", Writes: map[string]string{"f": "1"}})
	c2, _ := e.srv.Commit(ctx, CommitRequest{Owner: "acme", Name: "infra", Branch: "main", Parent: c1, Author: "a", Message: "2", Writes: map[string]string{"f": "2"}})

	b, err := e.srv.CreateBranch(ctx, "acme", "infra", "feature/x", "main", "tarun")
	if err != nil || b.Name != "feature/x" || b.Commit != c2 {
		t.Fatalf("%+v %v", b, err)
	}
	b, err = e.srv.CreateBranch(ctx, "acme", "infra", "hotfix", c1, "tarun")
	if err != nil || b.Commit != c1 {
		t.Fatalf("from a commit: %+v %v", b, err)
	}
	br, _ := e.srv.Branches(ctx, "acme", "infra")
	if len(br) != 3 {
		t.Fatalf("%+v", br)
	}
	last := e.pushes[len(e.pushes)-1]
	if last.Ref != "refs/heads/hotfix" || last.Before != ZeroSHA || last.After != c1 || last.Pusher != "tarun" {
		t.Fatalf("branch creation not reported like a push: %+v", last)
	}
	// The new branch is a real branch: commits go on top of it.
	if _, err := e.srv.Commit(ctx, CommitRequest{Owner: "acme", Name: "infra", Branch: "hotfix", Parent: c1, Author: "a", Message: "fix", Writes: map[string]string{"g": "1"}}); err != nil {
		t.Fatal(err)
	}
}

func TestCreateBranch_NeverOverwritesOrGuesses(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.srv.Create(ctx, "acme", "infra", "")

	// Empty repository: there is nothing to branch from yet.
	if _, err := e.srv.CreateBranch(ctx, "acme", "infra", "dev", "main", "a"); !errors.Is(err, ErrEmptyRepo) {
		t.Fatalf("empty repo: %v", err)
	}
	c1, _ := e.srv.Commit(ctx, CommitRequest{Owner: "acme", Name: "infra", Branch: "main", Author: "a", Message: "1", Writes: map[string]string{"f": "1"}})
	e.srv.CreateBranch(ctx, "acme", "infra", "dev", "main", "a")
	e.srv.Commit(ctx, CommitRequest{Owner: "acme", Name: "infra", Branch: "dev", Parent: c1, Author: "a", Message: "2", Writes: map[string]string{"f": "2"}})

	// Creating it again must not move it back.
	if _, err := e.srv.CreateBranch(ctx, "acme", "infra", "dev", "main", "a"); !errors.Is(err, ErrBranchExists) {
		t.Fatalf("existing branch: %v", err)
	}
	if b, _ := e.srv.Blob(ctx, "acme", "infra", "dev", "f"); string(b) != "2" {
		t.Fatalf("existing branch was moved: %q", b)
	}
	for _, tc := range []struct{ name, from string }{
		{"", "main"}, {"-x", "main"}, {"a..b", "main"}, {"x.lock", "main"}, {"a//b", "main"}, {"x/", "main"}, {"a b", "main"},
		{"ok", "nope"}, {"ok", "main~1"}, {"ok", "0000000000000000000000000000000000000001"}, {"ok", ""},
	} {
		if _, err := e.srv.CreateBranch(ctx, "acme", "infra", tc.name, tc.from, "a"); !errors.Is(err, ErrBadRef) {
			t.Errorf("%q from %q: %v", tc.name, tc.from, err)
		}
	}
	if _, err := e.srv.CreateBranch(ctx, "acme", "nope", "x", "main", "a"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing repo: %v", err)
	}
}
