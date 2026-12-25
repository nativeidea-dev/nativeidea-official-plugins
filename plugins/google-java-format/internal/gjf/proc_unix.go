//go:build !windows

package gjf

import "os/exec"

// applyHiddenProcessAttrs is a no-op on non-Windows platforms.
func applyHiddenProcessAttrs(_ *exec.Cmd) {}
