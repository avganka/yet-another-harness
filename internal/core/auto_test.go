package core

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestAutoConfigDefaultsAndValidation(t *testing.T) {
	def := (GateConfig{}).EffectiveAuto()
	if def.StopAt != "accepted" || def.MaxWallTime != "30m" || def.StepTimeout != "15m" || def.MaxDiffFiles != 0 || len(def.EscalatePaths) != 0 {
		t.Fatalf("unexpected default AutoConfig: %+v", def)
	}
	if def.MaxWallDuration() != 30*time.Minute {
		t.Fatalf("expected 30m wall duration, got %v", def.MaxWallDuration())
	}
	if def.StepTimeoutDuration() != 15*time.Minute {
		t.Fatalf("expected 15m step duration, got %v", def.StepTimeoutDuration())
	}

	if err := (AutoConfig{StopAt: "bogus"}).Validate(); err == nil {
		t.Fatal("expected error for invalid stop_at")
	}
	if err := (AutoConfig{MaxWallTime: "-5m"}).Validate(); err == nil {
		t.Fatal("expected error for negative max_wall_time")
	}
	if err := (AutoConfig{StepTimeout: "not-a-dur"}).Validate(); err == nil {
		t.Fatal("expected error for invalid step_timeout")
	}
	if err := (AutoConfig{MaxDiffFiles: -1}).Validate(); err == nil {
		t.Fatal("expected error for negative max_diff_files")
	}
	if err := (AutoConfig{EscalatePaths: []string{"  "}}).Validate(); err == nil {
		t.Fatal("expected error for blank escalate_paths entry")
	}
	if err := (AutoConfig{StopAt: "draft-pr", MaxWallTime: "1h", StepTimeout: "10m", MaxDiffFiles: 25, EscalatePaths: []string{"db/**"}}).Validate(); err != nil {
		t.Fatalf("unexpected validation error: %v", err)
	}
}

func TestMergeAutoConfigStrictestWins(t *testing.T) {
	root := AutoConfig{
		StopAt:        "finish",
		MaxWallTime:   "45m",
		StepTimeout:   "20m",
		MaxDiffFiles:  0,
		EscalatePaths: []string{"infra/**"},
	}
	svc1 := AutoConfig{
		StopAt:        "draft-pr",
		MaxWallTime:   "30m",
		StepTimeout:   "10m",
		MaxDiffFiles:  20,
		EscalatePaths: []string{"db/migrations/**", "infra/**"},
	}
	svc2 := AutoConfig{
		StopAt:        "accepted",
		MaxWallTime:   "1h",
		StepTimeout:   "15m",
		MaxDiffFiles:  12,
		EscalatePaths: []string{".github/workflows/**"},
	}

	merged := MergeAutoConfig(root, svc1, svc2)
	if merged.StopAt != "accepted" {
		t.Fatalf("expected strictest stop_at accepted, got %q", merged.StopAt)
	}
	if merged.MaxWallTime != "30m" {
		t.Fatalf("expected min max_wall_time 30m, got %q", merged.MaxWallTime)
	}
	if merged.StepTimeout != "10m" {
		t.Fatalf("expected min step_timeout 10m, got %q", merged.StepTimeout)
	}
	if merged.MaxDiffFiles != 12 {
		t.Fatalf("expected min non-zero max_diff_files 12, got %d", merged.MaxDiffFiles)
	}
	wantPaths := []string{"infra/**", "db/migrations/**", ".github/workflows/**"}
	if !slices.Equal(merged.EscalatePaths, wantPaths) {
		t.Fatalf("escalate_paths mismatch: got %v, want %v", merged.EscalatePaths, wantPaths)
	}

	offMerged := MergeAutoConfig(root, AutoConfig{StopAt: "off"})
	if offMerged.StopAt != "off" {
		t.Fatalf("expected off to win, got %q", offMerged.StopAt)
	}

	// Service with only escalate_paths must NOT tighten root's finish/45m/20m with defaults.
	partialMerged := MergeAutoConfig(root, AutoConfig{EscalatePaths: []string{"secrets/**"}})
	if partialMerged.StopAt != "finish" || partialMerged.MaxWallTime != "45m" || partialMerged.StepTimeout != "20m" {
		t.Fatalf("partial service override tightened root config: %+v", partialMerged)
	}
}

func TestMatchPathGlob(t *testing.T) {
	cases := []struct {
		pattern string
		path    string
		want    bool
	}{
		{"db/migrations/**", "db/migrations/001_init.sql", true},
		{"db/migrations/**", "db/migrations/nested/002.sql", true},
		{"db/migrations/**", "db/schema.sql", false},
		{"**/*.tf", "infra/prod/main.tf", true},
		{"**/*.tf", "main.tf", true},
		{"a/**/b/*.go", "a/b/file.go", true},
		{"a/**/b/*.go", "a/x/y/b/file.go", true},
		{"a/**/b/*.go", "a/x/y/c/file.go", false},
		{".yah.json", "./.yah.json", true},
		{"backend/db/**", "backend/db/schema.sql", true},
	}
	for _, tc := range cases {
		if got := MatchPathGlob(tc.pattern, tc.path); got != tc.want {
			t.Errorf("MatchPathGlob(%q, %q) = %v, want %v", tc.pattern, tc.path, got, tc.want)
		}
	}
}

func TestFlockTryExclusive(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "test.lock")
	f1, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f1.Close()

	if err := FlockTryExclusive(f1); err != nil {
		t.Fatalf("first lock failed: %v", err)
	}
	defer FlockUnlock(f1)

	f2, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f2.Close()

	if err := FlockTryExclusive(f2); !errors.Is(err, ErrLockBusy) {
		t.Fatalf("expected ErrLockBusy on second lock, got %v", err)
	}
}
