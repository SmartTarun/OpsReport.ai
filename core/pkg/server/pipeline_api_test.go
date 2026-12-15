package server

import (
	"context"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/gitserver"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/modules"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/pipelinefile"
)

func TestPipelineAPI_TemplateValidateAndModules(t *testing.T) {
	c := setupConsole(t)
	ctx := context.Background()
	if _, err := c.repos.Create(ctx, "tarun", "shop", "main"); err != nil {
		t.Fatal(err)
	}
	type view struct {
		Pipeline struct {
			Exists, Valid bool
			Template      string
			Problems      []pipelinefile.Problem
			Order         []string
		}
	}
	var v view
	if code := c.call("tarun", "GET", "/api/repos/tarun/shop/pipeline", nil, &v); code != 200 || v.Pipeline.Exists || !strings.Contains(v.Pipeline.Template, "version: 1") {
		t.Fatalf("empty repo: %d %+v", code, v)
	}
	// The starter file is valid as offered.
	var val struct {
		Valid    bool
		Problems []pipelinefile.Problem
	}
	c.call("tarun", "POST", "/api/pipeline/validate", map[string]string{"content": v.Pipeline.Template}, &val)
	if !val.Valid {
		t.Fatalf("template invalid: %+v", val.Problems)
	}
	c.call("tarun", "POST", "/api/pipeline/validate", map[string]string{"content": "version: 2\nworkspaces: []\n"}, &val)
	if val.Valid || len(val.Problems) == 0 || val.Problems[0].Line == 0 {
		t.Fatalf("bad file: %+v", val)
	}
	if _, err := c.repos.Commit(ctx, gitserver.CommitRequest{Owner: "tarun", Name: "shop", Branch: "main", Author: "tarun", Message: "pipeline",
		Writes: map[string]string{".oprelease.yml": v.Pipeline.Template}}); err != nil {
		t.Fatal(err)
	}
	c.call("tarun", "GET", "/api/repos/tarun/shop/pipeline", nil, &v)
	if !v.Pipeline.Exists || !v.Pipeline.Valid || strings.Join(v.Pipeline.Order, ",") != "network,app" {
		t.Fatalf("committed: %+v", v)
	}

	// Public schema for editors.
	res, err := http.Get(c.srv.URL + "/schema/oprelease.json")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "application/schema+json" || !strings.Contains(string(body), "draft/2020-12") {
		t.Fatalf("schema %d %s", res.StatusCode, res.Header.Get("Content-Type"))
	}

	// Module catalog: a hosted repo with tagged module folders.
	mr, _ := c.repos.Create(ctx, "platform", "modules", "main")
	sha, err := c.repos.Commit(ctx, gitserver.CommitRequest{Owner: "platform", Name: "modules", Branch: "main", Author: "tarun", Message: "vpc",
		Writes: map[string]string{"vpc/variables.tf": "variable \"name\" {\n  description = \"Name prefix\"\n}\n", "vpc/README.md": "# VPC\nStandard VPC.\n"}})
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "--git-dir", mr.Path, "tag", "vpc/v1.2.0", sha).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	var ms struct {
		Modules []modules.Module
		Repo    string
	}
	c.call("tarun", "GET", "/api/modules", nil, &ms)
	if len(ms.Modules) != 1 || ms.Modules[0].Latest != "1.2.0" || ms.Modules[0].Description != "Standard VPC." || ms.Repo != "platform/modules" {
		t.Fatalf("%+v", ms)
	}
	if code := c.call("tarun", "GET", "/api/modules/nope", nil, nil); code != 404 {
		t.Fatalf("missing module: %d", code)
	}
}
