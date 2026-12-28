//go:build windows

package plugins

import "os/exec"

func shellCommand(cmdStr string) *exec.Cmd {
	if sh, err := exec.LookPath("sh"); err == nil {
		return exec.Command(sh, "-c", cmdStr)
	}
	return exec.Command("cmd", "/C", cmdStr)
}

func configureProcGroup(_ *exec.Cmd) {}

func killProcGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
