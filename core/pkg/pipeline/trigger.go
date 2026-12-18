package pipeline

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/github"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/pipelinefile"
)

// hostedFile reads the pipeline file of a hosted repository at the pushed
// commit straight from the bare repository (CloneURL is its path).
func (e *Engine) hostedFile(ev github.PushEvent) (pipelinefile.File, bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	bin := e.c.GitBin
	if bin == "" {
		bin = "git"
	}
	for _, n := range pipelinefile.Names {
		out, err := exec.CommandContext(ctx, bin, "--git-dir", gitDir(ev.Repo.CloneURL), "show", ev.After+":"+n).Output()
		if err != nil {
			continue
		}
		f, err := pipelinefile.Parse(out)
		return f, true, err
	}
	return pipelinefile.File{}, false, nil
}

// hostedHasNoSpec reports a hosted push whose commit has neither a pipeline
// file nor the legacy oprelease.json: nothing to deploy. It is false when
// the commit cannot be read (the run then reports why).
func (e *Engine) hostedHasNoSpec(ev github.PushEvent) bool {
	if e.hasPipelineFile(ev) {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	bin := e.c.GitBin
	if bin == "" {
		bin = "git"
	}
	git := func(args ...string) error {
		return exec.CommandContext(ctx, bin, append([]string{"--git-dir", gitDir(ev.Repo.CloneURL)}, args...)...).Run()
	}
	if git("cat-file", "-e", ev.After+"^{commit}") != nil {
		return false
	}
	return git("cat-file", "-e", ev.After+":"+SpecFile) != nil
}

func (e *Engine) hasPipelineFile(ev github.PushEvent) bool {
	_, ok, _ := e.hostedFile(ev)
	return ok
}

// hostedTrigger applies the file's trigger to a hosted push. nil means
// "release it": no file, an invalid file (the run then fails with the
// validation errors, so they are visible) or a matching trigger.
func (e *Engine) hostedTrigger(ev github.PushEvent) error {
	f, ok, err := e.hostedFile(ev)
	if !ok || err != nil {
		return nil
	}
	var changed []string
	if ev.Before != "" && strings.Trim(ev.Before, "0") != "" {
		bin := e.c.GitBin
		if bin == "" {
			bin = "git"
		}
		if out, err := exec.Command(bin, "--git-dir", gitDir(ev.Repo.CloneURL), "diff", "--name-only", ev.Before, ev.After).Output(); err == nil {
			changed = strings.Fields(string(out))
			if changed == nil {
				changed = []string{}
			}
		}
	}
	if ok, why := f.Triggered(ev.Branch(), ev.Repo.DefaultBranch, changed); !ok {
		return errors.New(why)
	}
	return nil
}

// gitDir accepts a bare repository or a work tree.
func gitDir(p string) string {
	if st, err := os.Stat(filepath.Join(p, ".git")); err == nil && st.IsDir() {
		return filepath.Join(p, ".git")
	}
	return p
}
