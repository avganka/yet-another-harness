//go:build windows

package ext

import (
	"errors"
	"os"
	"os/exec"
)

func rejectSymlink(path string) error {
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return errors.New("symlinks are not permitted for private store files")
	}
	return nil
}

func openReadNoFollow(path string) (*os.File, error) {
	if err := rejectSymlink(path); err != nil {
		return nil, err
	}
	return os.OpenFile(path, os.O_RDONLY, 0)
}

func openLockFile(path string) (*os.File, error) {
	if err := rejectSymlink(path); err != nil {
		return nil, err
	}
	return os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
}

func isPrivateFilePerm(_ os.FileInfo) bool {
	// Windows does not use POSIX group/other permission bits.
	return true
}

func configureExecProcGroup(cmd *exec.Cmd) {
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return cmd.Process.Kill()
	}
}
