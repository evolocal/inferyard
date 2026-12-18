//go:build linux

package platforms

import "testing"

func TestParseLinuxEnvCPUInfo(t *testing.T) {
	t.Run("x86 model name and flags", func(t *testing.T) {
		content := "processor\t: 0\nmodel name\t: AMD Ryzen 9 9950X 16-Core Processor\nflags\t\t: fpu avx2 avx512f\n"
		model, flags := parseLinuxEnvCPUInfo(content)
		if model != "AMD Ryzen 9 9950X 16-Core Processor" {
			t.Fatalf("model = %v, want AMD Ryzen 9 9950X 16-Core Processor", model)
		}
		gotFlags, ok := flags.([]string)
		if !ok || len(gotFlags) != 3 || gotFlags[1] != "avx2" {
			t.Fatalf("flags = %#v, want [fpu avx2 avx512f]", flags)
		}
	})

	t.Run("arm64 Hardware fallback when model name absent", func(t *testing.T) {
		content := "processor\t: 0\nBogoMIPS\t: 48.00\nFeatures\t: fp asimd\nHardware\t: NVIDIA Jetson AGX Orin\n"
		model, _ := parseLinuxEnvCPUInfo(content)
		if model != "NVIDIA Jetson AGX Orin" {
			t.Fatalf("model = %v, want NVIDIA Jetson AGX Orin", model)
		}
	})

	t.Run("arm64 Processor fallback when model name and Hardware absent", func(t *testing.T) {
		content := "Processor\t: ARMv8 Processor rev 0 (v8l)\nprocessor\t: 0\n"
		model, _ := parseLinuxEnvCPUInfo(content)
		if model != "ARMv8 Processor rev 0 (v8l)" {
			t.Fatalf("model = %v, want ARMv8 Processor rev 0 (v8l)", model)
		}
	})

	t.Run("empty model name falls through to Hardware", func(t *testing.T) {
		content := "model name\t:   \nHardware\t: Raspberry Pi 5 Model B\n"
		model, _ := parseLinuxEnvCPUInfo(content)
		if model != "Raspberry Pi 5 Model B" {
			t.Fatalf("model = %v, want Raspberry Pi 5 Model B", model)
		}
	})
}
