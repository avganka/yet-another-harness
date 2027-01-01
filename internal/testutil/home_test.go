package testutil

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMain(m *testing.M) {
	os.Exit(RunWithIsolatedHome(m))
}

func TestRunWithIsolatedHomeSetsIsolatedEnv(t *testing.T) {
	home := os.Getenv("HOME")
	if home == "" {
		t.Fatal("expected HOME to be set")
	}
	if !strings.HasPrefix(filepath.Clean(home), filepath.Clean(os.TempDir())) {
		t.Fatalf("expected HOME %q to be inside temp dir %q", home, os.TempDir())
	}

	userHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("os.UserHomeDir: %v", err)
	}
	if filepath.Clean(userHome) != filepath.Clean(home) {
		t.Fatalf("os.UserHomeDir() = %q, want %q", userHome, home)
	}

	if got := os.Getenv("USERPROFILE"); got != home {
		t.Fatalf("USERPROFILE = %q, want %q", got, home)
	}
	if got, want := os.Getenv("YAH_HOME"), filepath.Join(home, ".yah"); got != want {
		t.Fatalf("YAH_HOME = %q, want %q", got, want)
	}
	if got, want := os.Getenv("XDG_CONFIG_HOME"), filepath.Join(home, ".config"); got != want {
		t.Fatalf("XDG_CONFIG_HOME = %q, want %q", got, want)
	}
	if got, want := os.Getenv("XDG_DATA_HOME"), filepath.Join(home, ".local", "share"); got != want {
		t.Fatalf("XDG_DATA_HOME = %q, want %q", got, want)
	}
	if got, want := os.Getenv("XDG_CACHE_HOME"), filepath.Join(home, ".cache"); got != want {
		t.Fatalf("XDG_CACHE_HOME = %q, want %q", got, want)
	}
	if val, ok := os.LookupEnv("GIT_CONFIG_GLOBAL"); ok {
		t.Fatalf("expected GIT_CONFIG_GLOBAL to be unset, got %q", val)
	}
}

func TestIsolateHomeCreatesSeparateDirAndSetsEnv(t *testing.T) {
	outerHome := os.Getenv("HOME")
	isolated := IsolateHome(t)
	if isolated == "" {
		t.Fatal("expected non-empty isolated home")
	}
	if isolated == outerHome {
		t.Fatalf("expected IsolateHome to create a separate dir from %q", outerHome)
	}
	if _, err := os.Stat(isolated); err != nil {
		t.Fatalf("isolated dir %q should exist: %v", isolated, err)
	}

	userHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("os.UserHomeDir: %v", err)
	}
	if filepath.Clean(userHome) != filepath.Clean(isolated) {
		t.Fatalf("os.UserHomeDir() = %q, want %q", userHome, isolated)
	}
	if got := os.Getenv("HOME"); got != isolated {
		t.Fatalf("HOME = %q, want %q", got, isolated)
	}
	if got := os.Getenv("USERPROFILE"); got != isolated {
		t.Fatalf("USERPROFILE = %q, want %q", got, isolated)
	}
	if got, want := os.Getenv("YAH_HOME"), filepath.Join(isolated, ".yah"); got != want {
		t.Fatalf("YAH_HOME = %q, want %q", got, want)
	}
	if got, want := os.Getenv("XDG_CONFIG_HOME"), filepath.Join(isolated, ".config"); got != want {
		t.Fatalf("XDG_CONFIG_HOME = %q, want %q", got, want)
	}
	if got, want := os.Getenv("XDG_DATA_HOME"), filepath.Join(isolated, ".local", "share"); got != want {
		t.Fatalf("XDG_DATA_HOME = %q, want %q", got, want)
	}
	if got, want := os.Getenv("XDG_CACHE_HOME"), filepath.Join(isolated, ".cache"); got != want {
		t.Fatalf("XDG_CACHE_HOME = %q, want %q", got, want)
	}
	if got, want := os.Getenv("GIT_CONFIG_GLOBAL"), filepath.Join(isolated, ".gitconfig"); got != want {
		t.Fatalf("GIT_CONFIG_GLOBAL = %q, want %q", got, want)
	}
}
