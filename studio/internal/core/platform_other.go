//go:build !darwin

package core

func hostDarwinHardwareInfo() (osVersion, cpuBrand string) {
	return "", ""
}
