package plugins

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestMachineLock_SerializesConcurrentAcquiresAndChecksPermissions(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "yah-project-gate.lock")
	opts := MachineLockOptions{
		Path:         lockPath,
		Worktree:     "/wt/one",
		WaitTimeout:  2 * time.Second,
		PollInterval: 20 * time.Millisecond,
		IsPIDAlive:   func(int) bool { return true },
	}

	lock1, err := AcquireMachineLock(context.Background(), opts)
	if err != nil {
		t.Fatalf("acquire lock1 failed: %v", err)
	}

	info, err := os.Stat(lockPath)
	if err != nil {
		t.Fatalf("stat lock file: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("expected mode 0600, got %o", info.Mode().Perm())
	}

	raw, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatalf("read lock file: %v", err)
	}
	var meta machineLockMetadata
	if err := json.Unmarshal(raw, &meta); err != nil {
		t.Fatalf("unmarshal lock metadata: %v", err)
	}
	if meta.PID != os.Getpid() || meta.Worktree != "/wt/one" || meta.Token == "" || meta.StartedAt == "" {
		t.Fatalf("unexpected metadata: %+v", meta)
	}

	var acquired2 atomic.Bool
	errCh := make(chan error, 1)
	go func() {
		opts2 := opts
		opts2.Worktree = "/wt/two"
		lock2, err := AcquireMachineLock(context.Background(), opts2)
		if err != nil {
			errCh <- err
			return
		}
		acquired2.Store(true)
		errCh <- lock2.Release()
	}()

	time.Sleep(80 * time.Millisecond)
	if acquired2.Load() {
		t.Fatal("lock2 acquired while lock1 was still held")
	}

	if err := lock1.Release(); err != nil {
		t.Fatalf("release lock1: %v", err)
	}
	if err := <-errCh; err != nil {
		t.Fatalf("lock2 failed: %v", err)
	}
	if !acquired2.Load() {
		t.Fatal("expected lock2 to acquire after lock1 release")
	}
}

func TestMachineLock_CleansStaleLockAndAcquiresImmediately(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "yah-project-gate.lock")
	stale, _ := json.Marshal(machineLockMetadata{
		PID:       999999,
		Worktree:  "/wt/crashed",
		StartedAt: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339),
		Token:     "stale-token",
	})
	if err := os.WriteFile(lockPath, stale, 0o600); err != nil {
		t.Fatal(err)
	}

	lock, err := AcquireMachineLock(context.Background(), MachineLockOptions{
		Path:         lockPath,
		Worktree:     "/wt/fresh",
		WaitTimeout:  500 * time.Millisecond,
		PollInterval: 50 * time.Millisecond,
		IsPIDAlive:   func(pid int) bool { return pid == os.Getpid() },
	})
	if err != nil {
		t.Fatalf("expected stale lock to be cleaned and acquired, got: %v", err)
	}
	defer func() { _ = lock.Release() }()
}

func TestMachineLock_TimeoutIncludesHolderPIDWorktreeAndResultFail(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "yah-project-gate.lock")
	held, _ := json.Marshal(machineLockMetadata{
		PID:       424242,
		Worktree:  "/tmp/other-wt",
		StartedAt: time.Now().UTC().Format(time.RFC3339),
		Token:     "live-token",
	})
	if err := os.WriteFile(lockPath, held, 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := AcquireMachineLock(context.Background(), MachineLockOptions{
		Path:         lockPath,
		Worktree:     "/tmp/current-wt",
		WaitTimeout:  80 * time.Millisecond,
		PollInterval: 20 * time.Millisecond,
		IsPIDAlive:   func(int) bool { return true },
	})
	if err == nil {
		t.Fatal("expected timeout error")
	}
	msg := err.Error()
	for _, want := range []string{"424242", "/tmp/other-wt", "RESULT: FAIL (machine-lock)"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("expected %q in error, got: %s", want, msg)
		}
	}
}

func TestMachineLock_ContextCancel(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "yah-project-gate.lock")
	held, _ := json.Marshal(machineLockMetadata{
		PID:       424242,
		Worktree:  "/tmp/other-wt",
		StartedAt: time.Now().UTC().Format(time.RFC3339),
		Token:     "live-token",
	})
	if err := os.WriteFile(lockPath, held, 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	_, err := AcquireMachineLock(ctx, MachineLockOptions{
		Path:         lockPath,
		Worktree:     "/tmp/current-wt",
		WaitTimeout:  5 * time.Second,
		PollInterval: 20 * time.Millisecond,
		IsPIDAlive:   func(int) bool { return true },
	})
	if err == nil || !strings.Contains(err.Error(), "RESULT: FAIL (machine-lock)") {
		t.Fatalf("expected cancelled machine-lock error, got: %v", err)
	}
}

func TestMachineLock_ReleaseDoesNotDeleteNewHoldersLock(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "yah-project-gate.lock")
	lock1, err := AcquireMachineLock(context.Background(), MachineLockOptions{
		Path:     lockPath,
		Worktree: "/wt/one",
	})
	if err != nil {
		t.Fatal(err)
	}

	other, _ := json.Marshal(machineLockMetadata{
		PID:       12345,
		Worktree:  "/wt/other",
		StartedAt: time.Now().UTC().Format(time.RFC3339),
		Token:     "someone-elses-token",
	})
	if err := os.WriteFile(lockPath, other, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := lock1.Release(); err != nil {
		t.Fatalf("release failed: %v", err)
	}
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("expected foreign lock file to remain, stat err: %v", err)
	}
}

func TestMachineLock_GraceWindowForIncompleteLockFile(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "yah-project-gate.lock")
	if err := os.WriteFile(lockPath, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := AcquireMachineLock(context.Background(), MachineLockOptions{
		Path:         lockPath,
		Worktree:     "/wt/waiter",
		WaitTimeout:  80 * time.Millisecond,
		PollInterval: 20 * time.Millisecond,
		GraceWindow:  500 * time.Millisecond,
	})
	if err == nil || !strings.Contains(err.Error(), "RESULT: FAIL (machine-lock)") {
		t.Fatalf("expected timeout respecting grace window, got: %v", err)
	}
	raw, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatalf("expected incomplete lock file within grace window not to be deleted: %v", err)
	}
	if string(raw) != "{" {
		t.Fatalf("expected incomplete file to remain untouched, got %q", string(raw))
	}
}

func TestMachineLock_RejectsSymlinkWithoutBusyLoop(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks require elevated privileges on Windows")
	}
	dir := t.TempDir()
	lockPath := filepath.Join(dir, "yah-project-gate.lock")
	if err := os.Symlink(filepath.Join(dir, "nonexistent-target"), lockPath); err != nil {
		t.Fatal(err)
	}

	_, err := AcquireMachineLock(context.Background(), MachineLockOptions{
		Path:         lockPath,
		Worktree:     "/wt/symlink",
		WaitTimeout:  80 * time.Millisecond,
		PollInterval: 20 * time.Millisecond,
	})
	if err == nil || !strings.Contains(err.Error(), "RESULT: FAIL (machine-lock)") {
		t.Fatalf("expected symlink rejection with RESULT: FAIL (machine-lock), got: %v", err)
	}
}

func TestMachineLock_UnremovableStaleLockRespectsTimeout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX directory permissions test")
	}
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory write permissions")
	}
	dir := filepath.Join(t.TempDir(), "ro")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(dir, "yah-project-gate.lock")
	stale, _ := json.Marshal(machineLockMetadata{
		PID:       999999,
		Worktree:  "/wt/stale",
		StartedAt: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339),
		Token:     "stale",
	})
	if err := os.WriteFile(lockPath, stale, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

	start := time.Now()
	_, err := AcquireMachineLock(context.Background(), MachineLockOptions{
		Path:         lockPath,
		Worktree:     "/wt/waiter",
		WaitTimeout:  80 * time.Millisecond,
		PollInterval: 20 * time.Millisecond,
		IsPIDAlive:   func(int) bool { return false },
	})
	if err == nil || !strings.Contains(err.Error(), "RESULT: FAIL (machine-lock)") {
		t.Fatalf("expected timeout error on unremovable stale lock, got: %v", err)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("expected prompt timeout, took %v", time.Since(start))
	}
}
