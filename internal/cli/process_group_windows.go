//go:build windows

package cli

import "os/exec"

func startInProcessGroup(*exec.Cmd) {}

// stopProcessGroup kills go test; Windows has no process-group interrupt here.
func stopProcessGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
