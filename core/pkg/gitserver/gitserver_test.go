package gitserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/github"
)

func gitOrSkip(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
}

func sh(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@x",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@x", "GIT_CONFIG_NOSYSTEM=1", "HOME="+dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

type env struct {
	srv    *Server
	tokens *Tokens
	ts     *httptest.Server
	mu     sync.Mutex
	pushes []Push
	secret string
}

func setup(t *testing.T) *env {
	gitOrSkip(t)
	e := &env{}
	dir := t.TempDir()
	tk, err := OpenTokens(filepath.Join(dir, "tokens.json"))
	if err != nil {
		t.Fatal(err)
	}
	e.tokens = tk
	e.secret, _, _ = tk.Issue("tarun", "laptop")
	e.srv = &Server{Root: filepath.Join(dir, "repos"), OnPush: func(p Push) { e.mu.Lock(); e.pushes = append(e.pushes, p); e.mu.Unlock() }}
	h, err := e.srv.Handler(tk.BasicAuth, "")
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/git/", h)
	e.ts = httptest.NewServer(mux)
	t.Cleanup(e.ts.Close)
	e.srv.BaseURL = e.ts.URL
	return e
}

func (e *env) authURL(repo string) string {
	u, _ := url.Parse(e.ts.URL + "/git/" + repo + ".git")
	u.User = url.UserPassword("tarun", e.secret)
	return u.String()
}

func TestCreate_ValidatesAndIsIdempotent(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	for _, bad := range [][2]string{{"..", "x"}, {"a", "b.git"}, {"a/b", "c"}, {"-x", "y"}, {"a", ""}} {
		if _, err := e.srv.Create(ctx, bad[0], bad[1], ""); !errors.Is(err, ErrInvalidName) {
			t.Errorf("%v accepted: %v", bad, err)
		}
	}
	r, err := e.srv.Create(ctx, "acme", "infra", "")
	if err != nil || !r.Empty || r.DefaultBranch != "main" || r.CloneURL != e.ts.URL+"/git/acme/infra.git" {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := e.srv.Create(ctx, "acme", "infra", ""); err != nil {
		t.Fatal(err)
	}
	list, _ := e.srv.List(ctx)
	if len(list) != 1 || list[0].FullName != "acme/infra" {
		t.Fatalf("%+v", list)
	}
}

func TestPushCloneBrowse_AndPushEvents(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.srv.Create(ctx, "acme", "infra", "")

	work := t.TempDir()
	sh(t, work, "init", "-q", "-b", "main")
	os.MkdirAll(filepath.Join(work, "tf"), 0o755)
	os.WriteFile(filepath.Join(work, "tf", "main.tf"), []byte("# hello\n"), 0o644)
	os.WriteFile(filepath.Join(work, "README.md"), []byte("infra\n"), 0o644)
	sh(t, work, "add", ".")
	sh(t, work, "commit", "-q", "-m", "first")
	c1 := sh(t, work, "rev-parse", "HEAD")
	sh(t, work, "push", "-q", e.authURL("acme/infra"), "main")

	if len(e.pushes) != 1 || e.pushes[0].After != c1 || e.pushes[0].Before != ZeroSHA || e.pushes[0].Pusher != "tarun" || e.pushes[0].Ref != "refs/heads/main" {
		t.Fatalf("pushes = %+v", e.pushes)
	}

	// Second push: one more commit plus a new branch; then delete the branch.
	os.WriteFile(filepath.Join(work, "README.md"), []byte("infra v2\n"), 0o644)
	sh(t, work, "commit", "-qam", "second")
	c2 := sh(t, work, "rev-parse", "HEAD")
	sh(t, work, "push", "-q", e.authURL("acme/infra"), "main", "main:feature")
	if len(e.pushes) != 3 || e.pushes[1].Ref != "refs/heads/feature" || e.pushes[2].Before != c1 || e.pushes[2].After != c2 {
		t.Fatalf("pushes = %+v", e.pushes)
	}
	sh(t, work, "push", "-q", e.authURL("acme/infra"), ":feature")
	if last := e.pushes[len(e.pushes)-1]; !last.Deleted || last.Ref != "refs/heads/feature" {
		t.Fatalf("deletion not reported: %+v", last)
	}

	clone := filepath.Join(t.TempDir(), "c")
	sh(t, filepath.Dir(clone), "clone", "-q", e.authURL("acme/infra"), clone)
	if got := sh(t, clone, "rev-parse", "HEAD"); got != c2 {
		t.Fatalf("clone HEAD %s want %s", got, c2)
	}

	br, _ := e.srv.Branches(ctx, "acme", "infra")
	if len(br) != 1 || br[0].Name != "main" || br[0].Commit != c2 {
		t.Fatalf("%+v", br)
	}
	log, _ := e.srv.Log(ctx, "acme", "infra", "main", 10)
	if len(log) != 2 || log[0].Subject != "second" {
		t.Fatalf("%+v", log)
	}
	tree, _ := e.srv.Tree(ctx, "acme", "infra", "main", "")
	if len(tree) != 2 || tree[0].Name != "tf" || tree[0].Type != "tree" {
		t.Fatalf("%+v", tree)
	}
	b, err := e.srv.Blob(ctx, "acme", "infra", c1, "README.md")
	if err != nil || string(b) != "infra\n" {
		t.Fatalf("%q %v", b, err)
	}
	if _, err := e.srv.Blob(ctx, "acme", "infra", "main", "missing.txt"); !errors.Is(err, ErrFileNotFound) {
		t.Errorf("missing file: %v", err)
	}
	if _, err := e.srv.Blob(ctx, "acme", "infra", "nobranch", "README.md"); !errors.Is(err, ErrBadRef) {
		t.Errorf("unknown ref: %v", err)
	}
	for _, bad := range []string{"../x", "/etc/passwd", "tf/../README.md", "--output=x"} {
		if _, err := e.srv.Blob(ctx, "acme", "infra", "main", bad); err == nil {
			t.Errorf("path %q accepted", bad)
		}
	}
	if _, err := e.srv.Log(ctx, "acme", "infra", "--all", 1); !errors.Is(err, ErrBadRef) {
		t.Errorf("option injection via ref: %v", err)
	}
}

func TestHTTP_RequiresValidToken(t *testing.T) {
	e := setup(t)
	e.srv.Create(context.Background(), "acme", "infra", "")
	get := func(user, pass string) int {
		req, _ := http.NewRequest("GET", e.ts.URL+"/git/acme/infra.git/info/refs?service=git-upload-pack", nil)
		if user != "" {
			req.SetBasicAuth(user, pass)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if c := get("", ""); c != 401 {
		t.Fatalf("anonymous: %d", c)
	}
	if c := get("tarun", "opr_wrong"); c != 401 {
		t.Fatalf("bad token: %d", c)
	}
	if c := get("mallory", e.secret); c != 401 {
		t.Fatalf("token used with another user name: %d", c)
	}
	if c := get("tarun", e.secret); c != 200 {
		t.Fatalf("valid token: %d", c)
	}
	// Dumb protocol / arbitrary files are not served.
	req, _ := http.NewRequest("GET", e.ts.URL+"/git/acme/infra.git/config", nil)
	req.SetBasicAuth("tarun", e.secret)
	res, _ := http.DefaultClient.Do(req)
	if res.StatusCode != 404 {
		t.Fatalf("served repo config: %d", res.StatusCode)
	}
	res.Body.Close()
}

func TestTokens_RevokeAndPersist(t *testing.T) {
	dir := t.TempDir()
	tk, _ := OpenTokens(filepath.Join(dir, "t.json"))
	s, info, _ := tk.Issue("tarun", "ci")
	if u, ok := tk.Check(s); !ok || u != "tarun" {
		t.Fatal("token not accepted")
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "t.json"))
	if strings.Contains(string(raw), s) {
		t.Fatal("token secret stored in clear")
	}
	tk2, _ := OpenTokens(filepath.Join(dir, "t.json"))
	if _, ok := tk2.Check(s); !ok {
		t.Fatal("token lost on reopen")
	}
	tk2.Revoke("someone-else", info.ID)
	if _, ok := tk2.Check(s); !ok {
		t.Fatal("another user revoked my token")
	}
	tk2.Revoke("tarun", info.ID)
	if _, ok := tk2.Check(s); ok {
		t.Fatal("revoked token still works")
	}
	if l := tk2.List("tarun"); len(l) != 0 {
		t.Fatalf("%+v", l)
	}
}

func TestConcurrentPushesAreSerialized(t *testing.T) {
	e := setup(t)
	e.srv.Create(context.Background(), "acme", "infra", "")
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			w := t.TempDir()
			sh(t, w, "init", "-q", "-b", "main")
			os.WriteFile(filepath.Join(w, "f"), []byte(fmt.Sprint(i)), 0o644)
			sh(t, w, "add", ".")
			sh(t, w, "commit", "-qm", fmt.Sprint(i))
			sh(t, w, "push", "-q", e.authURL("acme/infra"), fmt.Sprintf("main:b%d", i))
		}(i)
	}
	wg.Wait()
	if len(e.pushes) != 4 {
		t.Fatalf("got %d push events, want 4: %+v", len(e.pushes), e.pushes)
	}
}

// The release pipeline checks out the pushed sha straight from the bare
// repository path (github.Checkout), never through HTTP.
func TestPipelineCheckoutFromHostedRepo(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	repo, _ := e.srv.Create(ctx, "acme", "infra", "")
	w := t.TempDir()
	sh(t, w, "init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(w, "f"), []byte("1"), 0o644)
	sh(t, w, "add", ".")
	sh(t, w, "commit", "-qm", "1")
	c1 := sh(t, w, "rev-parse", "HEAD")
	os.WriteFile(filepath.Join(w, "f"), []byte("2"), 0o644)
	sh(t, w, "commit", "-qam", "2")
	sh(t, w, "push", "-q", e.authURL("acme/infra"), "main")

	dst := filepath.Join(t.TempDir(), "src")
	if err := github.Checkout(ctx, "git", repo.Path, c1, dst, ""); err != nil {
		t.Fatalf("checkout of an older pushed commit: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "f")); string(b) != "1" {
		t.Fatalf("got %q", b)
	}
}
