//go:build !windows

package gjf

import (
	"errors"
	"os/exec"
	"syscall"
	"time"
)

const subprocessWaitDelay = 2 * time.Second

// configureSubprocess isolates the child in its own process group so timeout
// or context cancellation kills the entire process tree (including forked
// grandchildren) and caps pipe teardown with WaitDelay.
func configureSubprocess(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.WaitDelay = subprocessWaitDelay
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			return cmd.Process.Kill()
		}
		return nil
	}
}
