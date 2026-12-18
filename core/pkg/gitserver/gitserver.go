// Package gitserver hosts Git repositories inside Ops-release.ai, like Azure
// Repos: bare repositories under one directory, served over Git's smart HTTP
// protocol by git-http-backend (the same CGI program that powers most Git
// servers), with a small read API for browsing branches, commits and files.
//
// Every successful push is diffed ref-by-ref and reported through OnPush, so
// hosted repositories trigger exactly the same release pipeline as a GitHub
// webhook. Pushes to one repository are serialized, which makes the ref diff
// exact.
//
// Authentication is the caller's: Handler takes an Authorize function that
// maps a request to a user (personal access tokens, see tokens.go).
package gitserver

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/cgi"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// SourcePrefix namespaces hosted repositories in release identities, so a
// hosted "acme/app" never shares state or leases with GitHub's "acme/app".
const SourcePrefix = "hosted:"

var (
	ErrInvalidName = errors.New("gitserver: invalid repository name")
	ErrNotFound    = errors.New("gitserver: that repository does not exist")
	ErrBadRef      = errors.New("gitserver: that branch name or file path is not valid (use letters, digits, -, _, . and /)")
	// ErrFileNotFound: the ref exists but has no file at that path.
	ErrFileNotFound = errors.New("gitserver: no such file on that branch or commit")
)

var nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$`)

func validName(s string) bool {
	return nameRE.MatchString(s) && !strings.HasSuffix(s, ".git") && !strings.Contains(s, "..")
}

// Push is one ref updated by a push.
type Push struct {
	Repo    string `json:"repo"`   // owner/name
	Ref     string `json:"ref"`    // refs/heads/main
	Before  string `json:"before"` // zero sha for a new ref
	After   string `json:"after"`  // zero sha for a deletion
	Pusher  string `json:"pusher"`
	Deleted bool   `json:"deleted,omitempty"`
}

// ZeroSHA marks a missing ref.
const ZeroSHA = "0000000000000000000000000000000000000000"

// Repo describes a hosted repository.
type Repo struct {
	FullName      string    `json:"fullName"`
	Owner         string    `json:"owner"`
	Name          string    `json:"name"`
	DefaultBranch string    `json:"defaultBranch"`
	Path          string    `json:"-"`
	CloneURL      string    `json:"cloneUrl"`
	Empty         bool      `json:"empty"`
	Created       time.Time `json:"createdAt"`
}

// Server manages the repositories under Root.
type Server struct {
	Root    string
	GitBin  string // default "git"
	BaseURL string // public server URL, for clone URLs
	OnPush  func(Push)

	locks sync.Map // full name -> *sync.Mutex
}

func (s *Server) git() string {
	if s.GitBin == "" {
		return "git"
	}
	return s.GitBin
}

func (s *Server) lock(full string) *sync.Mutex {
	m, _ := s.locks.LoadOrStore(full, &sync.Mutex{})
	return m.(*sync.Mutex)
}

func (s *Server) path(owner, name string) (string, error) {
	if !validName(owner) || !validName(name) {
		return "", ErrInvalidName
	}
	return filepath.Join(s.Root, owner, name+".git"), nil
}

func (s *Server) run(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, s.git(), args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1")
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return out.Bytes(), nil
}

// Create makes an empty bare repository. Idempotent: an existing repository
// is returned unchanged.
func (s *Server) Create(ctx context.Context, owner, name, defaultBranch string) (Repo, error) {
	p, err := s.path(owner, name)
	if err != nil {
		return Repo{}, err
	}
	if defaultBranch == "" {
		defaultBranch = "main"
	}
	if !validName(defaultBranch) {
		return Repo{}, ErrBadRef
	}
	mu := s.lock(owner + "/" + name)
	mu.Lock()
	defer mu.Unlock()
	if _, err := os.Stat(filepath.Join(p, "HEAD")); err == nil {
		return s.Get(ctx, owner, name)
	}
	if err := os.MkdirAll(p, 0o755); err != nil {
		return Repo{}, err
	}
	steps := [][]string{
		{"init", "-q", "--bare", "--initial-branch=" + defaultBranch, "."},
		{"config", "http.receivepack", "true"},
		{"config", "receive.denyNonFastForwards", "false"},
		{"config", "receive.fsckObjects", "true"},
		// The pipeline fetches exactly the pushed commit by sha.
		{"config", "uploadpack.allowReachableSHA1InWant", "true"},
	}
	for _, a := range steps {
		if _, err := s.run(ctx, p, a...); err != nil {
			_ = os.RemoveAll(p)
			return Repo{}, err
		}
	}
	return s.Get(ctx, owner, name)
}

// Get returns a repository.
func (s *Server) Get(ctx context.Context, owner, name string) (Repo, error) {
	p, err := s.path(owner, name)
	if err != nil {
		return Repo{}, err
	}
	fi, err := os.Stat(filepath.Join(p, "HEAD"))
	if err != nil {
		return Repo{}, ErrNotFound
	}
	head, _ := s.run(ctx, p, "symbolic-ref", "--short", "HEAD")
	refs, _ := s.refs(ctx, p)
	full := owner + "/" + name
	return Repo{FullName: full, Owner: owner, Name: name, DefaultBranch: strings.TrimSpace(string(head)), Path: p,
		CloneURL: strings.TrimRight(s.BaseURL, "/") + "/git/" + full + ".git", Empty: len(refs) == 0, Created: fi.ModTime().UTC()}, nil
}

// List returns every repository, sorted by full name.
func (s *Server) List(ctx context.Context) ([]Repo, error) {
	owners, err := os.ReadDir(s.Root)
	if errors.Is(err, os.ErrNotExist) {
		return []Repo{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []Repo{}
	for _, o := range owners {
		if !o.IsDir() || !validName(o.Name()) {
			continue
		}
		repos, _ := os.ReadDir(filepath.Join(s.Root, o.Name()))
		for _, r := range repos {
			n, ok := strings.CutSuffix(r.Name(), ".git")
			if !ok || !r.IsDir() {
				continue
			}
			if rp, err := s.Get(ctx, o.Name(), n); err == nil {
				out = append(out, rp)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].FullName < out[j].FullName })
	return out, nil
}

// refs returns refname -> sha for branches and tags.
func (s *Server) refs(ctx context.Context, p string) (map[string]string, error) {
	out, err := s.run(ctx, p, "for-each-ref", "--format=%(objectname) %(refname)", "refs/heads", "refs/tags")
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if sha, ref, ok := strings.Cut(line, " "); ok {
			m[ref] = sha
		}
	}
	return m, nil
}

// Branch is a branch head.
type Branch struct {
	Name   string `json:"name"`
	Commit string `json:"commit"`
}

// Branches lists branches.
func (s *Server) Branches(ctx context.Context, owner, name string) ([]Branch, error) {
	r, err := s.Get(ctx, owner, name)
	if err != nil {
		return nil, err
	}
	m, err := s.refs(ctx, r.Path)
	if err != nil {
		return nil, err
	}
	out := []Branch{}
	for ref, sha := range m {
		if b, ok := strings.CutPrefix(ref, "refs/heads/"); ok {
			out = append(out, Branch{Name: b, Commit: sha})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Commit is a log entry.
type Commit struct {
	SHA     string    `json:"sha"`
	Author  string    `json:"author"`
	Date    time.Time `json:"date"`
	Subject string    `json:"subject"`
}

var refRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_./-]{0,199}$`)

func validRef(ref string) bool {
	return refRE.MatchString(ref) && !strings.Contains(ref, "..") && !strings.HasPrefix(ref, "-")
}

// Log returns up to n commits reachable from ref.
func (s *Server) Log(ctx context.Context, owner, name, ref string, n int) ([]Commit, error) {
	r, err := s.Get(ctx, owner, name)
	if err != nil {
		return nil, err
	}
	if !validRef(ref) {
		return nil, ErrBadRef
	}
	if r.Empty {
		return []Commit{}, nil
	}
	if n <= 0 || n > 200 {
		n = 50
	}
	out, err := s.run(ctx, r.Path, "log", "-n", strconv.Itoa(n), "--format=%H%x1f%an%x1f%aI%x1f%s", ref, "--")
	if err != nil {
		return nil, ErrBadRef
	}
	cs := []Commit{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Split(line, "\x1f")
		if len(f) != 4 {
			continue
		}
		t, _ := time.Parse(time.RFC3339, f[2])
		cs = append(cs, Commit{SHA: f[0], Author: f[1], Date: t.UTC(), Subject: f[3]})
	}
	return cs, nil
}

// Entry is a tree entry.
type Entry struct {
	Name string `json:"name"`
	Type string `json:"type"` // blob | tree
	Size int64  `json:"size,omitempty"`
}

func cleanPath(p string) (string, bool) {
	p = strings.Trim(p, "/")
	if p == "" {
		return "", true
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.HasPrefix(seg, "-") {
			return "", false
		}
	}
	return p, true
}

// Tree lists a directory at ref.
func (s *Server) Tree(ctx context.Context, owner, name, ref, dir string) ([]Entry, error) {
	r, err := s.Get(ctx, owner, name)
	if err != nil {
		return nil, err
	}
	dir, ok := cleanPath(dir)
	if !validRef(ref) || !ok {
		return nil, ErrBadRef
	}
	spec := ref + "^{tree}"
	if dir != "" {
		spec = ref + ":" + dir
	}
	out, err := s.run(ctx, r.Path, "ls-tree", "-l", spec)
	if err != nil {
		return nil, ErrBadRef
	}
	es := []Entry{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		meta, n, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		f := strings.Fields(meta)
		if len(f) < 4 {
			continue
		}
		e := Entry{Name: n, Type: f[1]}
		e.Size, _ = strconv.ParseInt(f[3], 10, 64)
		es = append(es, e)
	}
	sort.Slice(es, func(i, j int) bool {
		if es[i].Type != es[j].Type {
			return es[i].Type == "tree"
		}
		return es[i].Name < es[j].Name
	})
	return es, nil
}

// MaxBlob is the largest file Blob returns.
const MaxBlob = 1 << 20

// Blob returns a file's content at ref (at most MaxBlob bytes).
func (s *Server) Blob(ctx context.Context, owner, name, ref, file string) ([]byte, error) {
	r, err := s.Get(ctx, owner, name)
	if err != nil {
		return nil, err
	}
	file, ok := cleanPath(file)
	if !validRef(ref) || !ok || file == "" {
		return nil, ErrBadRef
	}
	sz, err := s.run(ctx, r.Path, "cat-file", "-s", ref+":"+file)
	if err != nil {
		if _, verr := s.run(ctx, r.Path, "rev-parse", "--verify", "--quiet", ref+"^{commit}"); verr == nil {
			return nil, ErrFileNotFound
		}
		return nil, ErrBadRef
	}
	if n, _ := strconv.Atoi(strings.TrimSpace(string(sz))); n > MaxBlob {
		return nil, fmt.Errorf("gitserver: %s is larger than %d bytes", file, MaxBlob)
	}
	return s.run(ctx, r.Path, "cat-file", "blob", ref+":"+file)
}

// Authorize maps a request to a user; ok=false means unauthenticated.
type Authorize func(r *http.Request) (user string, ok bool)

// Handler serves /git/{owner}/{name}.git/... over smart HTTP. Every request
// (clone included) must be authorized. backend is the path of
// git-http-backend; empty = `git --exec-path`/git-http-backend.
func (s *Server) Handler(auth Authorize, backend string) (http.Handler, error) {
	if backend == "" {
		out, err := exec.Command(s.git(), "--exec-path").Output()
		if err != nil {
			return nil, fmt.Errorf("gitserver: git --exec-path: %w", err)
		}
		backend = filepath.Join(strings.TrimSpace(string(out)), "git-http-backend")
	}
	if _, err := os.Stat(backend); err != nil {
		if _, err2 := os.Stat(backend + ".exe"); err2 != nil {
			return nil, fmt.Errorf("gitserver: git-http-backend not found: %w", err)
		}
		backend += ".exe"
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, ok := auth(r)
		if !ok {
			w.Header().Set("WWW-Authenticate", `Basic realm="Ops-release.ai Git"`)
			http.Error(w, "authentication required: use your Ops-release.ai username and a personal access token", http.StatusUnauthorized)
			return
		}
		rest, _ := strings.CutPrefix(r.URL.Path, "/git/")
		owner, tail, _ := strings.Cut(rest, "/")
		name, tail, found := strings.Cut(tail, ".git/")
		if !found {
			http.NotFound(w, r)
			return
		}
		p, err := s.path(owner, name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		if _, err := os.Stat(filepath.Join(p, "HEAD")); err != nil {
			http.NotFound(w, r)
			return
		}
		switch tail {
		case "info/refs", "git-upload-pack", "git-receive-pack", "HEAD":
		default:
			// Only the smart protocol; no dumb-HTTP object downloads.
			http.NotFound(w, r)
			return
		}
		h := &cgi.Handler{
			Path: backend,
			Root: "/git",
			Env: []string{"GIT_PROJECT_ROOT=" + s.Root, "GIT_HTTP_EXPORT_ALL=1", "REMOTE_USER=" + user,
				"GIT_CONFIG_NOSYSTEM=1", "GIT_COMMITTER_NAME=" + user, "GIT_COMMITTER_EMAIL=" + user + "@oprelease"},
		}
		if tail != "git-receive-pack" || r.Method != http.MethodPost {
			h.ServeHTTP(w, r)
			return
		}
		full := owner + "/" + name
		mu := s.lock(full)
		mu.Lock()
		before, _ := s.refs(r.Context(), p)
		h.ServeHTTP(w, r)
		after, _ := s.refs(context.WithoutCancel(r.Context()), p)
		mu.Unlock()
		for _, ev := range diff(full, user, before, after) {
			s.notify(p, ev, "git push")
		}
	}), nil
}

func diff(full, user string, before, after map[string]string) []Push {
	var out []Push
	for ref, sha := range after {
		if !strings.HasPrefix(ref, "refs/heads/") || before[ref] == sha {
			continue
		}
		old := before[ref]
		if old == "" {
			old = ZeroSHA
		}
		out = append(out, Push{Repo: full, Ref: ref, Before: old, After: sha, Pusher: user})
	}
	for ref, sha := range before {
		if _, ok := after[ref]; !ok && strings.HasPrefix(ref, "refs/heads/") {
			out = append(out, Push{Repo: full, Ref: ref, Before: sha, After: ZeroSHA, Pusher: user, Deleted: true})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Ref < out[j].Ref })
	return out
}
