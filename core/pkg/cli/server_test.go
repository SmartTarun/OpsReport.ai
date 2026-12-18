package cli

import (
	"bytes"
	"context"
	"flag"
	"io"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestParseFlagsAnywhere(t *testing.T) {
	for _, args := range [][]string{{"rel-1", "--env", "qa", "--wait"}, {"--env", "qa", "rel-1", "--wait"}, {"--wait", "--env=qa", "rel-1"}} {
		fs := flag.NewFlagSet("x", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		env, wait := fs.String("env", "", ""), fs.Bool("wait", false, "")
		pos, err := parse(fs, args)
		if err != nil || !reflect.DeepEqual(pos, []string{"rel-1"}) || *env != "qa" || !*wait {
			t.Errorf("%v: %v %v %q %v", args, pos, err, *env, *wait)
		}
	}
}

func TestVersionHelpAndNames(t *testing.T) {
	var out, errb bytes.Buffer
	if run(context.Background(), []string{"version"}, &out, &errb) != 0 || !strings.Contains(out.String(), "Ops-release.ai") {
		t.Fatalf("version: %q", out.String())
	}
	out.Reset()
	prog = "oprelease"
	defer func() { prog = "opsrelease" }()
	if run(context.Background(), []string{"help"}, &out, &errb) != 0 || !strings.Contains(out.String(), "oprelease rollback --repo") {
		t.Fatalf("help: %q", out.String())
	}
	if run(context.Background(), []string{"nope"}, &out, &errb) != exitUsage {
		t.Fatal("unknown command")
	}
}

func TestConfigFromEnvironment(t *testing.T) {
	t.Setenv("OPSRELEASE_CONFIG", filepath.Join(t.TempDir(), "c.json"))
	if _, err := saveConfig(Config{Server: "https://a.example", Token: "opr_file"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPSRELEASE_TOKEN", "opr_env")
	c, err := loadConfig()
	if err != nil || c.Server != "https://a.example" || c.Token != "opr_env" {
		t.Fatalf("%+v %v", c, err)
	}
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"login", "--server", "ftp://x"}, &out, &errb); code != exitUsage {
		t.Fatalf("bad scheme: %d %s", code, errb.String())
	}
}
