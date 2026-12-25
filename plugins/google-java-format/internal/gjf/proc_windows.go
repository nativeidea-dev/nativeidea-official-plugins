//go:build windows

package gjf

import (
	"os/exec"
	"syscall"
)

const createNoWindow uint32 = 0x08000000

// applyHiddenProcessAttrs prevents Windows 10/11 from flashing a console or
// Windows Terminal window when invoking java.exe or google-java-format.
func applyHiddenProcessAttrs(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= createNoWindow
}
