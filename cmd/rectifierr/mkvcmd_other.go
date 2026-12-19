//go:build !windows

package main

import "os/exec"

// newToolCmd builds an exec.Cmd for an external tool. Only Windows needs the
// console-suppression handling (see mkvcmd_windows.go); elsewhere this is a
// plain command.
func newToolCmd(name string, args ...string) *exec.Cmd {
	return exec.Command(name, args...)
}
