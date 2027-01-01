//go:build darwin

package plugins

import (
	"encoding/binary"
	"syscall"
)

func readMachineLoadAvg() (float64, bool) {
	raw, err := syscall.Sysctl("vm.loadavg")
	if err != nil {
		return 0, false
	}
	// struct loadavg on Darwin:
	//   uint32 ldavg[3] (12 bytes)
	//   [4 bytes padding on 64-bit]
	//   long fscale (8 bytes on 64-bit, 4 bytes on 32-bit)
	// Note: syscall.Sysctl trims a single trailing NUL byte if present, so we
	// copy into a zero-initialized fixed buffer.
	if len(raw) >= 18 {
		var buf [24]byte
		copy(buf[:], raw)
		ldavg0 := binary.NativeEndian.Uint32(buf[0:4])
		fscale := binary.NativeEndian.Uint64(buf[16:24])
		if fscale == 0 {
			return 0, false
		}
		return float64(ldavg0) / float64(fscale), true
	}
	if len(raw) >= 15 {
		var buf [16]byte
		copy(buf[:], raw)
		ldavg0 := binary.NativeEndian.Uint32(buf[0:4])
		fscale := binary.NativeEndian.Uint32(buf[12:16])
		if fscale == 0 {
			return 0, false
		}
		return float64(ldavg0) / float64(fscale), true
	}
	return 0, false
}
