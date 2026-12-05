//go:build windows

package connect

import "os/exec"

func ownProcessGroup(*exec.Cmd) {}

// killTree terminates the tunnel process; Windows has no process groups to signal.
func killTree(cmd *exec.Cmd) { _ = cmd.Process.Kill() }
