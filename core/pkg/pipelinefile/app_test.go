package pipelinefile

import (
	"errors"
	"strings"
	"testing"
)

const appFile = `version: 1
kind: app
name: orders-api
trigger:
  branches: [main]
  paths: ["src/**", ".oprelease.yml"]
variables:
  SERVICE: orders-api
build:
  - name: unit tests
    run: go test ./...
  - name: build
    run: ./build.sh
    timeout: 5m
package:
  paths: [dist]
deploy:
  run: ./deploy.sh
  timeout: 3m
monitoring:
  probes:
    - name: health
      type: http
      url: http://localhost:9/healthz
environments:
  prod:
    variables:
      REPLICAS: 3
`

func TestAppPipelineParses(t *testing.T) {
	f, err := Parse([]byte(appFile))
	if err != nil {
		t.Fatal(err)
	}
	if !f.IsApp() || f.Kind != KindApp || len(f.Build) != 2 || f.Deploy.Run != "./deploy.sh" || f.Package.Paths[0] != "dist" {
		t.Fatalf("%+v", f)
	}
	if f.Build[1].TimeoutOr(0).Minutes() != 5 || f.Build[0].TimeoutOr(10*60e9).Minutes() != 10 {
		t.Fatalf("timeouts %v %v", f.Build[1].TimeoutOr(0), f.Build[0].TimeoutOr(10*60e9))
	}
	prod, err := f.For("prod")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(prod.AppEnv(), " "); got != "REPLICAS=3 SERVICE=orders-api" {
		t.Fatalf("app env %q", got)
	}
	if len(prod.Order) != 0 || len(prod.Health.Probes) != 1 {
		t.Fatalf("%+v", prod)
	}
}

func TestInfraIsTheDefaultKind(t *testing.T) {
	f, err := Parse([]byte(Template("payments", "")))
	if err != nil {
		t.Fatal(err)
	}
	if f.IsApp() || f.KindName() != KindInfra {
		t.Fatalf("kind %q", f.Kind)
	}
}

func TestAppPipelineProblems(t *testing.T) {
	cases := map[string]struct {
		edit func(string) string
		want string
	}{
		"no build":      {func(s string) string { return cut(s, "build:", "package:") }, "build"},
		"no deploy":     {func(s string) string { return cut(s, "deploy:", "monitoring:") }, "deploy"},
		"no package":    {func(s string) string { return cut(s, "package:", "deploy:") }, "package.paths"},
		"escaping path": {func(s string) string { return strings.Replace(s, "[dist]", "[../dist]", 1) }, "package.paths[0]"},
		"step both":     {func(s string) string { return strings.Replace(s, "    run: go test ./...", "    run: \"\"", 1) }, "build[0].run"},
		"bad timeout":   {func(s string) string { return strings.Replace(s, "timeout: 5m", "timeout: 3h", 1) }, "build[1].timeout"},
		"dup step":      {func(s string) string { return strings.Replace(s, "name: build\n", "name: unit tests\n", 1) }, "build[1].name"},
		"workspaces":    {func(s string) string { return s + "workspaces:\n  - name: app\n    dir: infra\n" }, "workspaces"},
		"reserved var":  {func(s string) string { return strings.Replace(s, "SERVICE:", "OPRELEASE_COMMIT:", 1) }, "variables.OPRELEASE_COMMIT"},
		"unknown kind":  {func(s string) string { return strings.Replace(s, "kind: app", "kind: lambda", 1) }, "kind"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(c.edit(appFile)))
			var pe *Error
			if !errors.As(err, &pe) {
				t.Fatalf("want a validation error, got %v", err)
			}
			for _, p := range pe.Problems {
				if p.Path == c.want || strings.HasPrefix(p.Path, c.want+".") || strings.HasPrefix(p.Path, c.want+"[") {
					return
				}
			}
			t.Fatalf("no problem at %s: %v", c.want, err)
		})
	}
}

func TestInfraRefusesAppSections(t *testing.T) {
	src := Template("payments", "") + "deploy:\n  run: ./deploy.sh\n"
	_, err := Parse([]byte(src))
	if err == nil || !strings.Contains(err.Error(), "deploy") || !strings.Contains(err.Error(), "kind: app") {
		t.Fatalf("%v", err)
	}
}

func cut(s, from, to string) string {
	i, j := strings.Index(s, from), strings.Index(s, to)
	return s[:i] + s[j:]
}

func TestRequires(t *testing.T) {
	f, err := Parse([]byte(appFile + "requires:\n  - repo: maya/leasing-infra\n    why: the reports bucket\n"))
	if err != nil || len(f.Requires) != 1 || f.Requires[0].Repo != "maya/leasing-infra" {
		t.Fatalf("%+v %v", f.Requires, err)
	}
	if _, err := Parse([]byte(appFile + "requires:\n  - repo: not a repo\n")); err == nil || !strings.Contains(err.Error(), "owner/name") {
		t.Fatalf("err = %v", err)
	}
}

func TestPackageResults(t *testing.T) {
	f, err := Parse([]byte(strings.Replace(appFile, "  paths: [dist]\n", "  paths: [dist]\n  results: dist/summary.json\n", 1)))
	if err != nil || f.Package.Results != "dist/summary.json" {
		t.Fatalf("%+v %v", f.Package, err)
	}
	if _, err := Parse([]byte(strings.Replace(appFile, "  paths: [dist]\n", "  paths: [dist]\n  results: ../secrets.json\n", 1))); err == nil {
		t.Fatal("a results file outside the package was accepted")
	}
}
