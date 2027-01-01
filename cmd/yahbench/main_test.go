package main

import (
	"testing"

	"yah/internal/testutil"
)

func TestMain(m *testing.M) {
	testutil.RunWithIsolatedHome(m)
}

func TestSubcommandHelpAndInvalidFlagExitCodes(t *testing.T) {
	for _, sub := range []string{"check", "report", "eval"} {
		if code := run([]string{sub, "--help"}); code != 0 {
			t.Fatalf("run([%q, --help]) = %d, want 0", sub, code)
		}
		if code := run([]string{sub, "--no-such-flag"}); code == 0 {
			t.Fatalf("run([%q, --no-such-flag]) = 0, want non-zero", sub)
		}
	}
}
