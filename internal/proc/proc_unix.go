//go:build !windows

// Package proc starts background helpers that outlive the dblaunch
// process (port-forwards, chaos dead-man timers) and stops them.
package proc

import (
	"os/exec"
	"syscall"
)

// Detach makes cmd start in its own session, so it survives the end of
// the terminal that started dblaunch.
func Detach(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }

// Terminate sends SIGTERM to a process.
func Terminate(pid int) error { return syscall.Kill(pid, syscall.SIGTERM) }
