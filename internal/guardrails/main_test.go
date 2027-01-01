package guardrails

import (
	"os"
	"testing"

	"yah/internal/testutil"
)

func TestMain(m *testing.M) {
	os.Exit(testutil.RunWithIsolatedHome(m))
}
