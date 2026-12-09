package tfapply

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"time"
)

// DefaultKillGrace is how long terraform gets to stop gracefully (and release
// its own lock) after an interrupt before it is killed.
const DefaultKillGrace = 20 * time.Second

// ExecRunner runs the real terraform binary.
type ExecRunner struct {
	Bin       string        // default "terraform"
	KillGrace time.Duration // default DefaultKillGrace
	Env       []string      // extra env, appended to os.Environ()
	Stdout    *os.File      // optional live tee of output
}

// Run executes terraform. On ctx cancellation terraform receives an interrupt,
// then is killed after KillGrace. If this process dies, terraform dies with it
// (Pdeathsig on Linux, job object on Windows), so a dead runner can never leave
// an orphaned terraform writing state behind a lock someone else will break.
func (r ExecRunner) Run(ctx context.Context, dir string, args ...string) (RunResult, error) {
	bin := r.Bin
	if bin == "" {
		bin = "terraform"
	}
	grace := r.KillGrace
	if grace <= 0 {
		grace = DefaultKillGrace
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), "TF_IN_AUTOMATION=1"), r.Env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if r.Stdout != nil {
		cmd.Stdout = multi(&stdout, r.Stdout)
		cmd.Stderr = multi(&stderr, r.Stdout)
	}
	cmd.WaitDelay = grace
	prepare(cmd) // platform: process group, parent-death kill, graceful interrupt

	err := runBound(cmd)
	res := RunResult{Stdout: stdout.Bytes(), Stderr: stderr.Bytes(), ExitCode: cmd.ProcessState.ExitCode()}
	if ctx.Err() != nil {
		res.Interrupted = true
		return res, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return res, nil
	}
	return res, err
}

type multiW struct {
	a, b interface{ Write([]byte) (int, error) }
}

func (m multiW) Write(p []byte) (int, error)   { m.b.Write(p); return m.a.Write(p) }
func multi(a *bytes.Buffer, b *os.File) multiW { return multiW{a, b} }
