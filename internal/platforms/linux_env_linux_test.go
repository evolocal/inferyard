//go:build linux

package platforms

import "testing"

func TestParseLinuxEnvCPUInfo(t *testing.T) {
	model, flags := parseLinuxEnvCPUInfo("processor\t: 0\nmodel name\t: AMD Ryzen 9 9950X\nflags\t\t: fpu avx2 avx512f\n")
	if model != "AMD Ryzen 9 9950X" || len(flags.([]string)) != 3 {
		t.Fatalf("got model=%v flags=%#v", model, flags)
	}
	if m, _ := parseLinuxEnvCPUInfo("Hardware\t: NVIDIA Jetson AGX Orin\n"); m != "NVIDIA Jetson AGX Orin" {
		t.Fatalf("Hardware fallback got %v", m)
	}
	if m, _ := parseLinuxEnvCPUInfo("Processor\t: ARMv8 Processor\n"); m != "ARMv8 Processor" {
		t.Fatalf("Processor fallback got %v", m)
	}
	if m, _ := parseLinuxEnvCPUInfo("model name\t:   \nHardware\t: Raspberry Pi 5\n"); m != "Raspberry Pi 5" {
		t.Fatalf("empty model name fallback got %v", m)
	}
}
