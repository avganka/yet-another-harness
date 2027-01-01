package testutil

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// RunWithIsolatedHome redirects HOME and related user-config environment variables
// to a temporary directory for the duration of m.Run(), cleans up the directory,
// and returns the test exit code without calling os.Exit.
func RunWithIsolatedHome(m *testing.M) int {
	home, err := os.MkdirTemp("", "yah-test-home-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "testutil: create isolated home: %v\n", err)
		return 1
	}
	defer func() {
		_ = os.RemoveAll(home)
	}()

	for k, v := range isolatedEnvMap(home) {
		if err := os.Setenv(k, v); err != nil {
			fmt.Fprintf(os.Stderr, "testutil: set %s: %v\n", k, err)
			return 1
		}
	}
	if err := os.Unsetenv("GIT_CONFIG_GLOBAL"); err != nil {
		fmt.Fprintf(os.Stderr, "testutil: unset GIT_CONFIG_GLOBAL: %v\n", err)
		return 1
	}

	return m.Run()
}

// IsolateHome creates a per-test temporary home directory, configures HOME,
// USERPROFILE, YAH_HOME, XDG_* and GIT_CONFIG_GLOBAL via t.Setenv, and returns its path.
func IsolateHome(t testing.TB) string {
	t.Helper()
	home := t.TempDir()
	for k, v := range isolatedEnvMap(home) {
		t.Setenv(k, v)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, ".gitconfig"))
	return home
}

func isolatedEnvMap(home string) map[string]string {
	return map[string]string{
		"HOME":            home,
		"USERPROFILE":     home,
		"YAH_HOME":        filepath.Join(home, ".yah"),
		"XDG_CONFIG_HOME": filepath.Join(home, ".config"),
		"XDG_DATA_HOME":   filepath.Join(home, ".local", "share"),
		"XDG_CACHE_HOME":  filepath.Join(home, ".cache"),
	}
}
