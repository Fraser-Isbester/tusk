//go:build !windows

package connect

import (
	"os/exec"
	"syscall"
)

// setProcessGroup puts the tunnel process in its own process group so the
// whole tree can be signalled on teardown.
func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// killProcessTree signals the tunnel's whole process group.
func killProcessTree(cmd *exec.Cmd) {
	// Negative PID signals the whole process group.
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
}
