package plugins

import (
	"runtime"
	"strings"
	"testing"
)

func TestCheckMachineLoadWith_AboveCores(t *testing.T) {
	warn, high := CheckMachineLoadWith(
		func() (float64, bool) { return 8.5, true },
		func() int { return 4 },
	)
	if !high {
		t.Fatal("expected high=true when loadavg > cores")
	}
	if !strings.Contains(warn, "8.50") || !strings.Contains(warn, "4") {
		t.Fatalf("expected loadavg and core count in warning, got %q", warn)
	}
}

func TestCheckMachineLoadWith_BelowOrEqualCores(t *testing.T) {
	for _, load := range []float64{4.0, 2.5, 0.0} {
		warn, high := CheckMachineLoadWith(
			func() (float64, bool) { return load, true },
			func() int { return 4 },
		)
		if high || warn != "" {
			t.Fatalf("load=%.2f: expected high=false and empty warning, got high=%v warn=%q", load, high, warn)
		}
	}
}

func TestCheckMachineLoadWith_UnavailableFallback(t *testing.T) {
	warn, high := CheckMachineLoadWith(
		func() (float64, bool) { return 0, false },
		func() int { return 4 },
	)
	if high || warn != "" {
		t.Fatalf("expected graceful fallback with no warning, got high=%v warn=%q", high, warn)
	}
}

func TestReadMachineLoadAvg_Smoke(t *testing.T) {
	load, ok := readMachineLoadAvg()
	if runtime.GOOS == "darwin" || runtime.GOOS == "linux" {
		if !ok || load < 0 {
			t.Fatalf("expected valid loadavg on %s, got load=%v ok=%v", runtime.GOOS, load, ok)
		}
	}
}
