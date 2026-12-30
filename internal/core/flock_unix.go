//go:build unix

package core

import (
	"errors"
	"os"
	"syscall"
)

// FlockExclusive acquires an exclusive advisory lock on f.
func FlockExclusive(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
}

// FlockTryExclusive tries to acquire an exclusive advisory lock without blocking.
// Returns ErrLockBusy if the lock is already held by another process.
func FlockTryExclusive(f *os.File) error {
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return ErrLockBusy
		}
		return err
	}
	return nil
}

// FlockUnlock releases an advisory lock on f.
func FlockUnlock(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
}
