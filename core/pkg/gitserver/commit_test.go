package gitserver

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestCommit_FromBrowserCreatesEditsAndDeletes(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.srv.Create(ctx, "acme", "infra", "")

	// First commit into an empty repository.
	c1, err := e.srv.Commit(ctx, CommitRequest{Owner: "acme", Name: "infra", Branch: "main", Author: "tarun", Message: "init",
		Writes: map[string]string{"main.tf": "# v1\n", "modules/net/vars.tf": "variable \"cidr\" {}\n"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(e.pushes) != 1 || e.pushes[0].After != c1 || e.pushes[0].Before != ZeroSHA || e.pushes[0].Pusher != "tarun" {
		t.Fatalf("web commit not reported as a push: %+v", e.pushes)
	}

	c2, err := e.srv.Commit(ctx, CommitRequest{Owner: "acme", Name: "infra", Branch: "main", Parent: c1, Author: "alice",
		Message: "edit and delete", Writes: map[string]string{"main.tf": "# v2\n"}, Deletes: []string{"modules/net/vars.tf"}})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := e.srv.Blob(ctx, "acme", "infra", "main", "main.tf")
	if string(b) != "# v2\n" {
		t.Fatalf("%q", b)
	}
	d, err := e.srv.Show(ctx, "acme", "infra", c2)
	if err != nil || d.Parent != c1 || d.Author != "alice" || len(d.Files) != 2 {
		t.Fatalf("%+v %v", d, err)
	}
	st := map[string]string{}
	for _, f := range d.Files {
		st[f.Path] = f.Status
	}
	if st["main.tf"] != "modified" || st["modules/net/vars.tf"] != "deleted" {
		t.Fatalf("%v", st)
	}
	root, _ := e.srv.Show(ctx, "acme", "infra", c1)
	if root.Parent != "" || len(root.Files) != 2 || root.Files[0].Status != "added" {
		t.Fatalf("%+v", root)
	}
	files, _ := e.srv.TreeAll(ctx, "acme", "infra", "main")
	if strings.Join(files, ",") != "main.tf" {
		t.Fatalf("%v", files)
	}

	// The commit is a real git commit: clone sees it.
	clone := filepath.Join(t.TempDir(), "c")
	sh(t, filepath.Dir(clone), "clone", "-q", e.authURL("acme/infra"), clone)
	if got := sh(t, clone, "log", "--format=%an %s", "-1"); got != "alice edit and delete" {
		t.Fatalf("%q", got)
	}
}

func TestCommit_StaleParentIsRefused(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.srv.Create(ctx, "acme", "infra", "")
	c1, _ := e.srv.Commit(ctx, CommitRequest{Owner: "acme", Name: "infra", Branch: "main", Author: "a", Message: "1", Writes: map[string]string{"f": "1"}})
	e.srv.Commit(ctx, CommitRequest{Owner: "acme", Name: "infra", Branch: "main", Parent: c1, Author: "b", Message: "2", Writes: map[string]string{"f": "2"}})
	// An editor that loaded c1 must not overwrite b's commit.
	_, err := e.srv.Commit(ctx, CommitRequest{Owner: "acme", Name: "infra", Branch: "main", Parent: c1, Author: "c", Message: "3", Writes: map[string]string{"f": "3"}})
	if !errors.Is(err, ErrStale) {
		t.Fatalf("err = %v", err)
	}
	if b, _ := e.srv.Blob(ctx, "acme", "infra", "main", "f"); string(b) != "2" {
		t.Fatalf("lost update: %q", b)
	}
}

func TestCommit_NewBranchFromCommit(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.srv.Create(ctx, "acme", "infra", "")
	c1, _ := e.srv.Commit(ctx, CommitRequest{Owner: "acme", Name: "infra", Branch: "main", Author: "a", Message: "1", Writes: map[string]string{"f": "1"}})
	c2, err := e.srv.Commit(ctx, CommitRequest{Owner: "acme", Name: "infra", Branch: "feature/x", Parent: c1, Author: "a", Message: "2", Writes: map[string]string{"g": "2"}})
	if err != nil {
		t.Fatal(err)
	}
	d, _ := e.srv.Show(ctx, "acme", "infra", c2)
	if d.Parent != c1 {
		t.Fatalf("%+v", d)
	}
	br, _ := e.srv.Branches(ctx, "acme", "infra")
	if len(br) != 2 {
		t.Fatalf("%+v", br)
	}
}

func TestCommit_Validation(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.srv.Create(ctx, "acme", "infra", "")
	base := CommitRequest{Owner: "acme", Name: "infra", Branch: "main", Author: "a", Message: "m"}
	cases := map[string]func(*CommitRequest){
		"no changes":     func(r *CommitRequest) {},
		"traversal":      func(r *CommitRequest) { r.Writes = map[string]string{"../x": "1"} },
		"git dir":        func(r *CommitRequest) { r.Writes = map[string]string{".git/config": "1"} },
		"nested git dir": func(r *CommitRequest) { r.Writes = map[string]string{"a/.GIT/hooks/x": "1"} },
		"option":         func(r *CommitRequest) { r.Deletes = []string{"--all"} },
		"bad branch":     func(r *CommitRequest) { r.Branch = "a..b"; r.Writes = map[string]string{"f": "1"} },
		"lock branch":    func(r *CommitRequest) { r.Branch = "x.lock"; r.Writes = map[string]string{"f": "1"} },
		"no message":     func(r *CommitRequest) { r.Message = " "; r.Writes = map[string]string{"f": "1"} },
		"too big":        func(r *CommitRequest) { r.Writes = map[string]string{"f": strings.Repeat("x", MaxEditBytes+1)} },
	}
	for name, mut := range cases {
		r := base
		mut(&r)
		if _, err := e.srv.Commit(ctx, r); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	c1, _ := e.srv.Commit(ctx, CommitRequest{Owner: "acme", Name: "infra", Branch: "main", Author: "a", Message: "1", Writes: map[string]string{"f": "1"}})
	if _, err := e.srv.Commit(ctx, CommitRequest{Owner: "acme", Name: "infra", Branch: "main", Parent: c1, Author: "a", Message: "same", Writes: map[string]string{"f": "1"}}); !errors.Is(err, ErrEmptyCommit) {
		t.Fatalf("no-op commit: %v", err)
	}
	if _, err := os.Stat(filepath.Join(e.srv.Root, "acme", "infra.git", "config")); err != nil {
		t.Fatal(err)
	}
}

func TestCommit_ConcurrentEditorsOneWins(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.srv.Create(ctx, "acme", "infra", "")
	c1, _ := e.srv.Commit(ctx, CommitRequest{Owner: "acme", Name: "infra", Branch: "main", Author: "a", Message: "1", Writes: map[string]string{"f": "1"}})
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok := 0
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := e.srv.Commit(ctx, CommitRequest{Owner: "acme", Name: "infra", Branch: "main", Parent: c1, Author: "u", Message: "x",
				Writes: map[string]string{"f": strings.Repeat("y", i+2)}})
			if err == nil {
				mu.Lock()
				ok++
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	if ok != 1 {
		t.Fatalf("%d concurrent editors from the same parent succeeded, want exactly 1", ok)
	}
}

func TestPushLogAndTags(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.srv.Create(ctx, "acme", "infra", "")
	c1, _ := e.srv.Commit(ctx, CommitRequest{Owner: "acme", Name: "infra", Branch: "main", Author: "alice", Message: "1", Writes: map[string]string{"f": "1"}})
	w := t.TempDir()
	sh(t, w, "clone", "-q", e.authURL("acme/infra"), ".")
	sh(t, w, "tag", "-a", "v1.0.0", "-m", "first")
	os.WriteFile(filepath.Join(w, "g"), []byte("2"), 0o644)
	sh(t, w, "add", ".")
	sh(t, w, "commit", "-qm", "2")
	sh(t, w, "push", "-q", "origin", "main", "--tags")

	ps, err := e.srv.Pushes(ctx, "acme", "infra", 10)
	if err != nil || len(ps) != 2 || ps[0].Via != "git push" || ps[0].Pusher != "tarun" || ps[1].Via != "web editor" || ps[1].After != c1 {
		t.Fatalf("%+v %v", ps, err)
	}
	tags, _ := e.srv.Tags(ctx, "acme", "infra")
	if len(tags) != 1 || tags[0].Name != "v1.0.0" || tags[0].Commit != c1 {
		t.Fatalf("annotated tag not resolved to its commit: %+v", tags)
	}
}
