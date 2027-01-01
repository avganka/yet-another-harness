package plugins

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	defaultMachineLockFileName = "yah-project-gate.lock"
	defaultLockWaitTimeout     = 5 * time.Minute
	defaultLockPollInterval    = 250 * time.Millisecond
	defaultLockGraceWindow     = 2 * time.Second
)

// MachineLockOptions configures AcquireMachineLock.
type MachineLockOptions struct {
	Path         string
	Worktree     string
	WaitTimeout  time.Duration
	PollInterval time.Duration
	GraceWindow  time.Duration
	IsPIDAlive   func(int) bool
}

type machineLockMetadata struct {
	PID       int    `json:"pid"`
	Worktree  string `json:"worktree"`
	StartedAt string `json:"started_at"`
	Token     string `json:"token"`
}

// MachineLock represents an acquired machine-wide lock file.
type MachineLock struct {
	mu       sync.Mutex
	path     string
	token    string
	released bool
}

// DefaultMachineLockPath returns the default machine-wide lock path in os.TempDir().
func DefaultMachineLockPath() string {
	return filepath.Join(os.TempDir(), defaultMachineLockFileName)
}

func randomLockToken() (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf[:]), nil
}

func lockFail(err error) error {
	return EnsureResultFail(err, "machine-lock")
}

// readRegularLockFile safely reads a regular lock file, rejecting symlinks and
// special files (e.g. FIFOs) to prevent blocking or symlink attacks in /tmp.
func readRegularLockFile(path string) ([]byte, os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, info, fmt.Errorf("небезопасный тип lock-файла %s (%s)", path, info.Mode())
	}
	raw, err := os.ReadFile(path)
	return raw, info, err
}

// AcquireMachineLock atomically acquires the machine-wide lock, cleaning stale
// locks from dead PIDs and polling until WaitTimeout or ctx cancellation.
func AcquireMachineLock(ctx context.Context, opts MachineLockOptions) (*MachineLock, error) {
	if opts.Path == "" {
		opts.Path = DefaultMachineLockPath()
	}
	if opts.WaitTimeout <= 0 {
		opts.WaitTimeout = defaultLockWaitTimeout
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = defaultLockPollInterval
	}
	if opts.GraceWindow <= 0 {
		opts.GraceWindow = defaultLockGraceWindow
	}
	if opts.IsPIDAlive == nil {
		opts.IsPIDAlive = isProcessAlive
	}
	if err := os.MkdirAll(filepath.Dir(opts.Path), 0o755); err != nil {
		return nil, lockFail(fmt.Errorf("не удалось подготовить каталог lock-файла: %w", err))
	}

	token, err := randomLockToken()
	if err != nil {
		return nil, lockFail(fmt.Errorf("не удалось сгенерировать token lock-файла: %w", err))
	}
	meta := machineLockMetadata{
		PID:       os.Getpid(),
		Worktree:  opts.Worktree,
		StartedAt: time.Now().UTC().Format(time.RFC3339Nano),
		Token:     token,
	}
	payload, err := json.Marshal(meta)
	if err != nil {
		return nil, lockFail(fmt.Errorf("не удалось сериализовать метаданные lock-файла: %w", err))
	}

	deadline := time.Now().Add(opts.WaitTimeout)
	var lastHolder *machineLockMetadata

	for {
		if err := ctx.Err(); err != nil {
			return nil, formatLockTimeoutError(opts.Path, lastHolder, err.Error())
		}

		f, err := os.OpenFile(opts.Path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_, werr := f.Write(payload)
			cerr := f.Close()
			if werr != nil || cerr != nil {
				_ = os.Remove(opts.Path)
				if werr != nil {
					return nil, lockFail(fmt.Errorf("ошибка записи lock-файла: %w", werr))
				}
				return nil, lockFail(fmt.Errorf("ошибка закрытия lock-файла: %w", cerr))
			}
			return &MachineLock{path: opts.Path, token: token}, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, lockFail(fmt.Errorf("не удалось создать lock-файл %s: %w", opts.Path, err))
		}

		raw, info, readErr := readRegularLockFile(opts.Path)
		if readErr != nil {
			if errors.Is(readErr, os.ErrNotExist) && time.Until(deadline) > 0 {
				continue
			}
			if info != nil && (info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular()) {
				return nil, lockFail(readErr)
			}
		} else {
			var existing machineLockMetadata
			if uerr := json.Unmarshal(raw, &existing); uerr == nil && existing.PID > 0 {
				holderCopy := existing
				lastHolder = &holderCopy
				if !opts.IsPIDAlive(existing.PID) {
					if removeStaleLockIfUnchanged(opts.Path, raw) && time.Until(deadline) > 0 {
						continue
					}
				}
			} else if info != nil && time.Since(info.ModTime()) >= opts.GraceWindow {
				if removeStaleLockIfUnchanged(opts.Path, raw) && time.Until(deadline) > 0 {
					continue
				}
			}
		}

		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, formatLockTimeoutError(opts.Path, lastHolder, "превышено время ожидания блокировки")
		}
		wait := opts.PollInterval
		if remaining < wait {
			wait = remaining
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, formatLockTimeoutError(opts.Path, lastHolder, ctx.Err().Error())
		case <-timer.C:
		}
	}
}

func removeStaleLockIfUnchanged(path string, expected []byte) bool {
	current, _, err := readRegularLockFile(path)
	if err != nil {
		return errors.Is(err, os.ErrNotExist)
	}
	if !bytes.Equal(current, expected) {
		return false
	}
	err = os.Remove(path)
	return err == nil || errors.Is(err, os.ErrNotExist)
}

func formatLockTimeoutError(path string, holder *machineLockMetadata, reason string) error {
	if holder != nil {
		wt := holder.Worktree
		if wt == "" {
			wt = "<unknown>"
		}
		return lockFail(fmt.Errorf("Не удалось захватить machine-wide lock (%s): %s (держатель PID=%d, worktree=%s).", path, reason, holder.PID, wt))
	}
	return lockFail(fmt.Errorf("Не удалось захватить machine-wide lock (%s): %s.", path, reason))
}

// Release removes the lock file only if it still belongs to this lock's token.
func (l *MachineLock) Release() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.released {
		return nil
	}
	l.released = true

	raw, _, err := readRegularLockFile(l.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var meta machineLockMetadata
	if err := json.Unmarshal(raw, &meta); err != nil {
		return nil
	}
	if meta.Token != l.token {
		return nil
	}
	if err := os.Remove(l.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
