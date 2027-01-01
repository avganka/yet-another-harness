//go:build !linux && !darwin

package plugins

func readMachineLoadAvg() (float64, bool) {
	return 0, false
}
