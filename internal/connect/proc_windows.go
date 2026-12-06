//go:build windows

package connect

import (
	"os/exec"
	"strconv"
)

// setProcessGroup is a no-op on Windows; teardown uses taskkill /T instead.
func setProcessGroup(*exec.Cmd) {}

// killProcessTree terminates the tunnel process and its children.
func killProcessTree(cmd *exec.Cmd) {
	pid := strconv.Itoa(cmd.Process.Pid)
	if err := exec.Command("taskkill", "/T", "/F", "/PID", pid).Run(); err != nil { //nolint:gosec // pid is our own child
		_ = cmd.Process.Kill()
	}
}

// forceKillProcessTree terminates the command and its children.
func forceKillProcessTree(cmd *exec.Cmd) error {
	pid := strconv.Itoa(cmd.Process.Pid)
	if err := exec.Command("taskkill", "/T", "/F", "/PID", pid).Run(); err != nil { //nolint:gosec // pid is our own child
		return cmd.Process.Kill()
	}
	return nil
}
