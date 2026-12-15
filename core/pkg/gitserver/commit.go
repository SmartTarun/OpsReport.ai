package gitserver

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"
)

var (
	// ErrStale means the branch moved since the editor loaded it.
	ErrStale = errors.New("gitserver: branch changed since you opened it; reload and re-apply your edits")
	// ErrTooLarge bounds browser commits.
	ErrTooLarge = errors.New("gitserver: commit too large for the web editor (use git push)")
	// ErrEmptyCommit is a commit with no changes.
	ErrEmptyCommit = errors.New("gitserver: nothing to commit")
)

// Web editor limits.
const (
	MaxEditFiles = 100
	MaxEditBytes = 5 << 20
)

// CommitRequest is a commit made from the browser.
type CommitRequest struct {
	Owner, Name string
	Branch      string            // target branch; created if missing
	Parent      string            // expected head of Branch; for a new branch, the commit to branch from ("" = root commit)
	Author      string            // signed-in user
	Message     string            // commit message
	Writes      map[string]string // path -> full new content
	Deletes     []string          // paths to delete
}

// gitEnv runs git with extra environment and optional stdin.
func (s *Server) gitEnv(ctx context.Context, dir string, env []string, stdin []byte, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, s.git(), args...)
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1"), env...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return out.Bytes(), nil
}

func editPath(p string) (string, bool) {
	c, ok := cleanPath(p)
	if !ok || c == "" {
		return "", false
	}
	for _, seg := range strings.Split(c, "/") {
		if strings.EqualFold(seg, ".git") {
			return "", false
		}
	}
	return c, true
}

// Commit writes a commit built from whole-file writes and deletes, without a
// work tree (plumbing on a private index), and moves the branch with a
// compare-and-swap so a concurrent push is never overwritten. It reports the
// new commit through OnPush, so web edits trigger releases like pushes do.
func (s *Server) Commit(ctx context.Context, req CommitRequest) (string, error) {
	r, err := s.Get(ctx, req.Owner, req.Name)
	if err != nil {
		return "", err
	}
	if !validRef(req.Branch) || strings.Contains(req.Branch, "//") || strings.HasSuffix(req.Branch, "/") || strings.HasSuffix(req.Branch, ".lock") {
		return "", ErrBadRef
	}
	msg := strings.TrimSpace(req.Message)
	if msg == "" || req.Author == "" {
		return "", errors.New("gitserver: commit message and author are required")
	}
	if len(req.Writes)+len(req.Deletes) == 0 {
		return "", ErrEmptyCommit
	}
	if len(req.Writes)+len(req.Deletes) > MaxEditFiles {
		return "", ErrTooLarge
	}
	total := 0
	paths := make([]string, 0, len(req.Writes))
	for p, c := range req.Writes {
		if _, ok := editPath(p); !ok {
			return "", fmt.Errorf("%w: %q", ErrBadRef, p)
		}
		total += len(c)
		paths = append(paths, p)
	}
	if total > MaxEditBytes {
		return "", ErrTooLarge
	}
	sort.Strings(paths)
	for _, p := range req.Deletes {
		if _, ok := editPath(p); !ok {
			return "", fmt.Errorf("%w: %q", ErrBadRef, p)
		}
	}

	full := req.Owner + "/" + req.Name
	mu := s.lock(full)
	mu.Lock()
	ref := "refs/heads/" + req.Branch
	head := ""
	if out, err := s.run(ctx, r.Path, "rev-parse", "--verify", "-q", ref); err == nil {
		head = strings.TrimSpace(string(out))
	}
	base := head
	switch {
	case head != "" && req.Parent != head:
		mu.Unlock()
		return "", ErrStale
	case head == "" && req.Parent != "":
		if !isSHA(req.Parent) {
			mu.Unlock()
			return "", ErrBadRef
		}
		if _, err := s.run(ctx, r.Path, "cat-file", "-e", req.Parent+"^{commit}"); err != nil {
			mu.Unlock()
			return "", ErrBadRef
		}
		base = req.Parent
	}

	idx, err := os.CreateTemp("", "oprelease-index-*")
	if err != nil {
		mu.Unlock()
		return "", err
	}
	idx.Close()
	os.Remove(idx.Name()) // git creates it
	defer os.Remove(idx.Name())
	// update-index refuses to run without a work tree even for --cacheinfo;
	// give it an empty one (nothing is ever read from or written to it).
	wt, err := os.MkdirTemp("", "oprelease-wt-*")
	if err != nil {
		mu.Unlock()
		return "", err
	}
	defer os.RemoveAll(wt)
	env := []string{"GIT_INDEX_FILE=" + idx.Name(), "GIT_DIR=" + r.Path, "GIT_WORK_TREE=" + wt}
	g := func(stdin []byte, args ...string) (string, error) {
		out, err := s.gitEnv(ctx, r.Path, env, stdin, args...)
		return strings.TrimSpace(string(out)), err
	}
	fail := func(err error) (string, error) { mu.Unlock(); return "", err }

	if base != "" {
		if _, err := g(nil, "read-tree", base); err != nil {
			return fail(err)
		}
	} else if _, err := g(nil, "read-tree", "--empty"); err != nil {
		return fail(err)
	}
	for _, p := range paths {
		clean, _ := editPath(p)
		blob, err := g([]byte(req.Writes[p]), "hash-object", "-w", "--stdin")
		if err != nil {
			return fail(err)
		}
		if _, err := g(nil, "update-index", "--add", "--cacheinfo", "100644,"+blob+","+clean); err != nil {
			return fail(err)
		}
	}
	for _, p := range req.Deletes {
		clean, _ := editPath(p)
		if _, err := g(nil, "update-index", "--force-remove", "--", clean); err != nil {
			return fail(err)
		}
	}
	tree, err := g(nil, "write-tree")
	if err != nil {
		return fail(err)
	}
	if base != "" {
		if old, _ := g(nil, "rev-parse", base+"^{tree}"); old == tree {
			return fail(ErrEmptyCommit)
		}
	}
	now := time.Now().UTC().Format(time.RFC3339)
	who := []string{"GIT_AUTHOR_NAME=" + req.Author, "GIT_AUTHOR_EMAIL=" + req.Author + "@oprelease",
		"GIT_COMMITTER_NAME=" + req.Author, "GIT_COMMITTER_EMAIL=" + req.Author + "@oprelease",
		"GIT_AUTHOR_DATE=" + now, "GIT_COMMITTER_DATE=" + now}
	args := []string{"commit-tree", tree}
	if base != "" {
		args = append(args, "-p", base)
	}
	out, err := s.gitEnv(ctx, r.Path, append(env, who...), []byte(msg+"\n"), args...)
	if err != nil {
		return fail(err)
	}
	sha := strings.TrimSpace(string(out))
	old := head
	if old == "" {
		old = ZeroSHA
	}
	// Compare-and-swap: fails if anything moved the branch meanwhile.
	if _, err := s.run(ctx, r.Path, "update-ref", "-m", "web edit by "+req.Author, ref, sha, old); err != nil {
		return fail(ErrStale)
	}
	mu.Unlock()
	s.notify(r.Path, Push{Repo: full, Ref: ref, Before: old, After: sha, Pusher: req.Author}, "web editor")
	return sha, nil
}

// FileChange is one file in a commit.
type FileChange struct {
	Path    string `json:"path"`
	OldPath string `json:"oldPath,omitempty"`
	Status  string `json:"status"` // added | modified | deleted | renamed
}

// CommitDetail is a commit with its changed files.
type CommitDetail struct {
	Commit
	Parent  string       `json:"parent,omitempty"`
	Message string       `json:"message"`
	Files   []FileChange `json:"files"`
}

// Show returns a commit and the files it changed relative to its first parent.
func (s *Server) Show(ctx context.Context, owner, name, sha string) (CommitDetail, error) {
	r, err := s.Get(ctx, owner, name)
	if err != nil {
		return CommitDetail{}, err
	}
	if !validRef(sha) {
		return CommitDetail{}, ErrBadRef
	}
	out, err := s.run(ctx, r.Path, "show", "-s", "--format=%H%x1f%P%x1f%an%x1f%aI%x1f%s%x1f%B", sha+"^{commit}", "--")
	if err != nil {
		return CommitDetail{}, ErrBadRef
	}
	f := strings.SplitN(strings.TrimRight(string(out), "\n"), "\x1f", 6)
	if len(f) != 6 {
		return CommitDetail{}, ErrBadRef
	}
	t, _ := time.Parse(time.RFC3339, f[3])
	d := CommitDetail{Commit: Commit{SHA: f[0], Author: f[2], Date: t.UTC(), Subject: f[4]}, Message: strings.TrimSpace(f[5]), Files: []FileChange{}}
	if ps := strings.Fields(f[1]); len(ps) > 0 {
		d.Parent = ps[0]
	}
	args := []string{"diff-tree", "-r", "-M", "--no-commit-id", "--name-status", "-z", "--root", d.SHA}
	if d.Parent != "" {
		args = []string{"diff-tree", "-r", "-M", "--name-status", "-z", d.Parent, d.SHA}
	}
	raw, err := s.run(ctx, r.Path, args...)
	if err != nil {
		return d, err
	}
	parts := strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")
	for i := 0; i < len(parts); {
		st := parts[i]
		if st == "" {
			i++
			continue
		}
		fc := FileChange{}
		switch st[0] {
		case 'A':
			fc.Status = "added"
		case 'D':
			fc.Status = "deleted"
		case 'R', 'C':
			fc.Status = "renamed"
		default:
			fc.Status = "modified"
		}
		if (st[0] == 'R' || st[0] == 'C') && i+2 < len(parts) {
			fc.OldPath, fc.Path = parts[i+1], parts[i+2]
			i += 3
		} else if i+1 < len(parts) {
			fc.Path = parts[i+1]
			i += 2
		} else {
			break
		}
		d.Files = append(d.Files, fc)
	}
	return d, nil
}

// TreeAll lists every file path at ref (for the editor's quick open).
func (s *Server) TreeAll(ctx context.Context, owner, name, ref string) ([]string, error) {
	r, err := s.Get(ctx, owner, name)
	if err != nil {
		return nil, err
	}
	if !validRef(ref) {
		return nil, ErrBadRef
	}
	out, err := s.run(ctx, r.Path, "ls-tree", "-r", "-z", "--name-only", ref+"^{tree}")
	if err != nil {
		return nil, ErrBadRef
	}
	files := []string{}
	for _, p := range strings.Split(strings.TrimRight(string(out), "\x00"), "\x00") {
		if p != "" {
			files = append(files, p)
		}
	}
	if len(files) > 20000 {
		files = files[:20000]
	}
	return files, nil
}

func isSHA(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false
		}
	}
	return true
}
