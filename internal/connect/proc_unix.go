//go:build !windows

package connect

import (
	"os/exec"
	"syscall"
)

// ownProcessGroup makes cmd lead a new process group so the whole tree
// (kubectl and proxies spawn children) can be signaled on teardown.
func ownProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// killTree sends SIGTERM to cmd's process group.
func killTree(cmd *exec.Cmd) {
	// Negative PID signals the whole process group.
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
}
