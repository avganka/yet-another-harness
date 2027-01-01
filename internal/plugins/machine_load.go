package plugins

import (
	"fmt"
	"runtime"
)

// CheckMachineLoad checks whether the 1-minute system load average exceeds
// the number of logical CPU cores, returning a non-blocking warning if so.
func CheckMachineLoad() (string, bool) {
	return CheckMachineLoadWith(readMachineLoadAvg, runtime.NumCPU)
}

// CheckMachineLoadWith evaluates loadavg > cores using injectable providers.
func CheckMachineLoadWith(readLoad func() (float64, bool), numCPU func() int) (string, bool) {
	if readLoad == nil || numCPU == nil {
		return "", false
	}
	load, ok := readLoad()
	if !ok {
		return "", false
	}
	cores := numCPU()
	if cores <= 0 {
		return "", false
	}
	if load > float64(cores) {
		return fmt.Sprintf("Высокая нагрузка CPU: loadavg(1m)=%.2f > %d ядер — проектные гейты могут выполняться медленнее.", load, cores), true
	}
	return "", false
}
