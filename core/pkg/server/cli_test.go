package server

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/cli"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/github"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/gitserver"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lifecycle"
)

// TestCLI drives the command-line tool against a real server: sign in with a
// personal access token, follow and promote releases, approve, roll back,
// and read engagements, scope, decks and evidence.
func TestCLI(t *testing.T) {
	var tk *gitserver.Tokens
	c := setupConsoleWith(t, func(o *Options) { tk = o.Tokens; o.Auth.Bearer = o.Tokens.Check })
	dir := t.TempDir()
	cfg := map[string]string{}
	as := func(user string) {
		if cfg[user] == "" {
			cfg[user] = filepath.Join(dir, user+".json")
		}
		t.Setenv("OPSRELEASE_CONFIG", cfg[user])
	}
	run := func(want int, args ...string) string {
		t.Helper()
		var out, errb bytes.Buffer
		if code := cli.Run(context.Background(), args, &out, &errb); code != want {
			t.Fatalf("%v: exit %d, want %d\nstdout: %s\nstderr: %s", args, code, want, out.String(), errb.String())
		}
		return out.String() + errb.String()
	}
	must := func(out string, parts ...string) {
		t.Helper()
		for _, p := range parts {
			if !strings.Contains(out, p) {
				t.Fatalf("missing %q in:\n%s", p, out)
			}
		}
	}

	// Signing in.
	as("tarun")
	must(run(3, "whoami"), "not signed in")
	run(3, "login", "--server", c.srv.URL, "--token", "opr_not-a-token")
	tok, _, _ := tk.Issue("tarun", "laptop")
	must(run(0, "login", "--server", c.srv.URL, "--token", tok), "Signed in to", "as tarun")
	if st, err := os.Stat(cfg["tarun"]); err != nil || (st.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/') {
		t.Fatalf("config file %v %v", st, err)
	}
	must(run(0, "whoami"), "tarun on "+c.srv.URL)
	run(2, "promote", "rel-1") // no --env

	// A push makes a release; dev succeeds; qa waits for one approval.
	must(run(0, "releases"), "No releases yet")
	if code, _ := post(t, c.srv.URL, "push", "d1", mainPush, github.Sign(secret, mainPush)); code != 202 {
		t.Fatalf("push %d", code)
	}
	rel1 := c.lc.Releases()[0]
	dev1 := c.lc.Deployments(nil)[0]
	c.lc.Start(dev1.ID, "run-dev")
	c.lc.Finish(dev1.ID, lifecycle.Outcome{Succeeded: true, ConfigRootHashes: map[string]string{"net": "sha256:1"}})
	must(run(0, "releases", "--repo", "o/app"), rel1.ID, "o/app", "bbbbbbb", "dev > qa > prod")
	must(run(0, "status"), "dev", rel1.ID)
	out := run(0, "approvals")
	must(out, "qa", "0 of 1", "no: ")
	// The pusher cannot approve their own change; alice can.
	var qa lifecycle.Deployment
	for _, d := range c.lc.Deployments(nil) {
		if d.Environment == "qa" {
			qa = d
		}
	}
	must(run(1, "approve", qa.ID), "HTTP 403")
	as("alice")
	s2, _, _ := tk.Issue("alice", "laptop")
	run(0, "login", "--server", c.srv.URL, "--token", s2)
	must(run(0, "approve", qa.ID, "--comment", "tested"), "Signed approve:", qa.ID, "queued")

	// promote --wait follows the deployment to the end.
	as("tarun")
	c.lc.Start(qa.ID, "run-qa")
	c.lc.Finish(qa.ID, lifecycle.Outcome{Succeeded: true, ConfigRootHashes: map[string]string{"net": "sha256:1"}})
	must(run(0, "promote", rel1.ID, "--env", "qa", "--wait"), qa.ID, "succeeded")
	must(run(0, "promote", rel1.ID, "--env", "prod"), "awaiting_approval", "Needs 2 signed approval(s)")
	must(run(1, "promote", "rel-999999", "--env", "dev"), "HTTP 404")

	// A second release in dev, then roll dev back to the first.
	push2 := []byte(strings.Replace(string(mainPush), strings.Repeat("b", 40), strings.Repeat("c", 40), 1))
	post(t, c.srv.URL, "push", "d2", push2, github.Sign(secret, push2))
	var dev2 lifecycle.Deployment
	for _, d := range c.lc.Deployments(nil) {
		if d.Environment == "dev" && d.ReleaseID != rel1.ID {
			dev2 = d
		}
	}
	c.lc.Start(dev2.ID, "run-dev2")
	c.lc.Finish(dev2.ID, lifecycle.Outcome{Succeeded: true, ConfigRootHashes: map[string]string{"net": "sha256:1"}})
	must(run(0, "rollback", "--repo", "o/app", "--env", "dev"), "Roll dev back from "+dev2.ReleaseID, "to "+rel1.ID, "Run again with --yes")
	if n := len(c.lc.Deployments(nil)); n != 5 {
		t.Fatalf("a rollback without --yes changed something: %d deployments", n)
	}
	out = run(0, "rollback", "--repo", "o/app", "--env", "dev", "--yes")
	must(out, "Rollback dep-", "queued of "+rel1.ID)
	must(run(1, "rollback", "--repo", "o/app", "--env", "dev", "--yes"), "already in progress")
	must(run(1, "rollback", "--repo", "o/app", "--env", "nope"), "HTTP 400")

	// Engagements: list, one, scope, a deck file and the evidence pack.
	must(run(0, "engagements"), "No engagements")
	c.call("tarun", "POST", "/api/engagements/sample", map[string]string{}, nil)
	must(run(0, "engagements"), "acme-retail", "Acme Retail")
	list := run(0, "engagements", "--json")
	id := between(list, `"id": "`, `"`)
	must(run(0, "engagement", id), "Customer", "Acme Retail", "Scope", "Requirements")
	must(run(0, "scope", id), "PRIORITY", "must")
	deck := filepath.Join(dir, "scope.pptx")
	must(run(0, "deck", id, "--kind", "scope-review", "--out", deck), "Wrote "+deck, "slides")
	if b, err := os.ReadFile(deck); err != nil || !bytes.HasPrefix(b, []byte("PK")) {
		t.Fatalf("deck file %v", err)
	}
	run(1, "deck", id, "--kind", "nope", "--out", deck)
	ev := filepath.Join(dir, "evidence.json")
	must(run(0, "evidence", id, "--out", ev), "Wrote "+ev, "audit trail intact")
	must(run(1, "engagement", "no-such"), "HTTP 404")

	// Revoking the token signs the tool out.
	for _, i := range tk.List("tarun") {
		tk.Revoke("tarun", i.ID)
	}
	must(run(3, "releases"), "not signed in")
	must(run(0, "logout"), "Signed out")
}

func between(s, a, b string) string {
	_, rest, _ := strings.Cut(s, a)
	v, _, _ := strings.Cut(rest, b)
	return v
}
