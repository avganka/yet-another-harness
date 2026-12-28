//go:build unix

package preview

import (
	"errors"
	"os/exec"
	"syscall"
	"time"
)

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	if err == nil {
		return true
	}
	return errors.Is(err, syscall.EPERM)
}

func stopProcessGroup(pid, pgid int) {
	for _, step := range []struct {
		sig  syscall.Signal
		wait time.Duration
	}{
		{syscall.SIGTERM, 2 * time.Second},
		{syscall.SIGKILL, 500 * time.Millisecond},
	} {
		if err := syscall.Kill(-pgid, step.sig); err != nil {
			_ = syscall.Kill(pid, step.sig)
		}
		deadline := time.Now().Add(step.wait)
		for time.Now().Before(deadline) && pidAlive(pid) {
			time.Sleep(50 * time.Millisecond)
		}
		if !pidAlive(pid) {
			break
		}
	}
}

func shellCommand(cmdStr string) *exec.Cmd {
	return exec.Command("sh", "-c", cmdStr)
}

func detachProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
