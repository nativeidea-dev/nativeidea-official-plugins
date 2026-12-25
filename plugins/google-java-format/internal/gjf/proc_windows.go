//go:build windows

package gjf

import (
	"os/exec"
	"syscall"
	"time"
)

const (
	createNoWindow      uint32 = 0x08000000
	subprocessWaitDelay        = 2 * time.Second
)

// configureSubprocess prevents Windows 10/11 from flashing a console or
// Windows Terminal window when invoking java.exe or google-java-format,
// and bounds pipe teardown with WaitDelay.
func configureSubprocess(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= createNoWindow
	cmd.WaitDelay = subprocessWaitDelay
}
