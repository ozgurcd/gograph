//go:build !windows

package cli

import (
	"os/exec"
	"syscall"
	"time"
)

// startInProcessGroup makes cmd lead its own process group, so
// stopProcessGroup also reaches the test binaries go test starts.
func startInProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// stopProcessGroup interrupts cmd's process group and kills it if it is still
// running after a grace period.
func stopProcessGroup(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	pgid := cmd.Process.Pid
	if syscall.Kill(-pgid, syscall.SIGINT) != nil {
		_ = cmd.Process.Kill()
		return
	}
	time.AfterFunc(5*time.Second, func() { _ = syscall.Kill(-pgid, syscall.SIGKILL) })
}
