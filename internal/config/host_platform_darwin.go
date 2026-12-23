//go:build darwin

package config

import (
	"strings"

	"golang.org/x/sys/unix"
)

func hostDarwinHardwareInfo() (osVersion, cpuBrand string) {
	if v, err := unix.Sysctl("kern.osproductversion"); err == nil {
		osVersion = strings.TrimSpace(v)
	}
	if b, err := unix.Sysctl("machdep.cpu.brand_string"); err == nil {
		cpuBrand = strings.TrimSpace(b)
	}
	return osVersion, cpuBrand
}
