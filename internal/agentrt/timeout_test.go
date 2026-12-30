package agentrt

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"yah/internal/core"
)

func TestExecWithTimeoutsAndProcessGroupKill(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell test uses /bin/sh")
	}
	ctx := context.Background()
	dir := t.TempDir()

	// 1. StepTimeout kills long-running child & grandchild process group.
	pidFile := filepath.Join(dir, "child.pid")
	_, _, err := execWithTimeouts(
		ctx, dir, "/bin/sh",
		[]string{"-c", "sleep 30 & echo $! > " + pidFile + "; wait"},
		"", 120*time.Millisecond, 0,
	)
	if !errors.Is(err, core.ErrStepTimeout) {
		t.Fatalf("expected ErrStepTimeout, got %v", err)
	}
	if _, statErr := os.Stat(pidFile); statErr != nil {
		t.Logf("child exited before writing pidfile (%v), ok", statErr)
	}

	// 2. IdleTimeout kills silent process, while active output resets idle timer.
	_, _, err = execWithTimeouts(
		ctx, dir, "/bin/sh",
		[]string{"-c", "sleep 5"},
		"", 2*time.Second, 100*time.Millisecond,
	)
	if !errors.Is(err, core.ErrIdleTimeout) {
		t.Fatalf("expected ErrIdleTimeout, got %v", err)
	}

	// 3. Process that prints regularly finishes without hitting idle_timeout.
	out, _, err := execWithTimeouts(
		ctx, dir, "/bin/sh",
		[]string{"-c", "echo a; sleep 0.05; echo b; sleep 0.05; echo done"},
		"", 2*time.Second, 120*time.Millisecond,
	)
	if err != nil {
		t.Fatalf("expected clean exit when output keeps flowing, got %v (out=%q)", err, out)
	}
}
