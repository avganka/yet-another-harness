package internal_test

import (
	"os"
	"testing"

	"yah/internal/testutil"
)

func TestMain(m *testing.M) {
	os.Exit(testutil.RunWithIsolatedHome(m))
}
