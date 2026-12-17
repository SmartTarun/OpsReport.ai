package gitserver

import (
	"context"
	"errors"
	"strings"
)

var (
	// ErrEmptyRepo means there is no commit to branch from yet.
	ErrEmptyRepo = errors.New("gitserver: the repository is empty; add a first file before creating a branch")
	// ErrBranchExists means the branch is already there; it is never moved.
	ErrBranchExists = errors.New("gitserver: a branch with that name already exists")
)

// validBranch reports whether name is safe to create under refs/heads.
func validBranch(name string) bool {
	return validRef(name) && !strings.Contains(name, "//") && !strings.HasSuffix(name, "/") && !strings.HasSuffix(name, ".lock")
}

// CreateBranch creates branch name at from, which is a branch name or a full
// commit SHA. It only ever creates: the ref is written with a compare-and-swap
// against "does not exist", so an existing branch is never moved. The new
// branch is reported through OnPush like a pushed branch.
func (s *Server) CreateBranch(ctx context.Context, owner, name, branch, from, author string) (Branch, error) {
	r, err := s.Get(ctx, owner, name)
	if err != nil {
		return Branch{}, err
	}
	if !validBranch(branch) || author == "" {
		return Branch{}, ErrBadRef
	}
	m, err := s.refs(ctx, r.Path)
	if err != nil {
		return Branch{}, err
	}
	heads := 0
	for ref := range m {
		if strings.HasPrefix(ref, "refs/heads/") {
			heads++
		}
	}
	if heads == 0 {
		return Branch{}, ErrEmptyRepo
	}
	ref := "refs/heads/" + branch
	if _, ok := m[ref]; ok {
		return Branch{}, ErrBranchExists
	}
	sha := m["refs/heads/"+from]
	if sha == "" {
		// Only a full SHA of a commit that exists; no revision syntax.
		if !isSHA(from) {
			return Branch{}, ErrBadRef
		}
		if _, err := s.run(ctx, r.Path, "cat-file", "-e", from+"^{commit}"); err != nil {
			return Branch{}, ErrBadRef
		}
		sha = from
	}

	full := owner + "/" + name
	mu := s.lock(full)
	mu.Lock()
	if _, err := s.run(ctx, r.Path, "update-ref", "-m", "branch created by "+author, ref, sha, ZeroSHA); err != nil {
		mu.Unlock()
		return Branch{}, ErrBranchExists
	}
	mu.Unlock()
	s.notify(r.Path, Push{Repo: full, Ref: ref, Before: ZeroSHA, After: sha, Pusher: author}, "web editor")
	return Branch{Name: branch, Commit: sha}, nil
}
