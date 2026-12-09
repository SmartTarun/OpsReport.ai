//go:build unix && !linux

package tfapply

import (
	"os/exec"
	"syscall"
)

// Non-Linux Unix (macOS dev boxes) has no Pdeathsig; group signalling still
// gives graceful interrupt. Production runners are expected to be Linux.
func prepare(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
}

func runBound(cmd *exec.Cmd) error {
	err := cmd.Run()
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	return err
}
