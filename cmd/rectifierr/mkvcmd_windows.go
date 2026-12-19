//go:build windows

package main

import (
	"os/exec"
	"syscall"
)

// createNoWindow tells Windows not to allocate a console for the child.
const createNoWindow = 0x08000000

// newToolCmd builds an exec.Cmd for an external tool (mkvmerge/mkvpropedit)
// with its console window suppressed. The GUI build (-H=windowsgui) has no
// console of its own, so each console child would otherwise flash a window.
func newToolCmd(name string, args ...string) *exec.Cmd {
	cmd := exec.Command(name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: createNoWindow,
	}
	return cmd
}
