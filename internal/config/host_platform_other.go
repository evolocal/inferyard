//go:build !darwin

package config

func hostDarwinHardwareInfo() (osVersion, cpuBrand string) {
	return "", ""
}
