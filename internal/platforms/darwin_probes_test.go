//go:build darwin

package platforms

import (
	"context"
	"math"
	"os"
	"strings"
	"testing"
	"unsafe"
)

func TestMacOSNativeProbesAndProcessPrimitives(t *testing.T) {
	if unsafe.Sizeof(smcKeyData{}) != smcExpectedKeyDataSize {
		t.Fatalf("smcKeyData size=%d, want %d", unsafe.Sizeof(smcKeyData{}), smcExpectedKeyDataSize)
	}

	bootID, err := BootID()
	if err != nil || len(bootID) != 36 {
		t.Fatalf("BootID() failed: id=%q err=%v", bootID, err)
	}

	pid := os.Getpid()
	exe, err := ProcessExecutable(pid)
	if err != nil || exe == "" {
		t.Fatalf("ProcessExecutable(self) failed: exe=%q err=%v", exe, err)
	}

	args, err := ProcessArguments(pid)
	if err != nil || len(args) == 0 {
		t.Fatalf("ProcessArguments(self) failed: args=%v err=%v", args, err)
	}
	if !strings.Contains(args[0], ".test") && args[0] != os.Args[0] {
		t.Fatalf("unexpected argv[0]=%q (os.Args[0]=%q)", args[0], os.Args[0])
	}

	allPIDs, err := ListAllPIDs()
	if err != nil || len(allPIDs) == 0 {
		t.Fatalf("ListAllPIDs failed: len=%d err=%v", len(allPIDs), err)
	}
	foundSelf := false
	for _, p := range allPIDs {
		if p == pid {
			foundSelf = true
			break
		}
	}
	if !foundSelf {
		t.Fatalf("ListAllPIDs did not include self pid %d", pid)
	}

	uidPIDs, err := ListUIDPIDs(-1)
	if err != nil || len(uidPIDs) == 0 {
		t.Fatalf("ListUIDPIDs failed: len=%d err=%v", len(uidPIDs), err)
	}

	if _, err := ListChildPIDs(pid); err != nil {
		t.Fatalf("ListChildPIDs(self) failed: %v", err)
	}

	rss, err := ProcessRSS(pid)
	if err != nil || rss == 0 {
		t.Fatalf("ProcessRSS(self) failed: rss=%d err=%v", rss, err)
	}

	swap := SwapSnapshot()
	if swap["page_size_bytes"] == nil {
		t.Fatalf("SwapSnapshot missing page_size_bytes: %+v", swap)
	}

	ac, _ := ReadNativePower()
	if ac == nil {
		t.Log("ReadNativePower returned nil AC (headless/VM host)")
	}

	cltOK, _ := XcodeCLTInstalled(context.Background())
	if cltOK == nil {
		t.Fatalf("XcodeCLTInstalled returned nil")
	}

	// Verify system_profiler JSON parser for both Metal supported and unsupported cases.
	parsed := ParseSystemProfilerDisplays(`{"SPDisplaysDataType":[{"sppci_model":"Apple M4","spdisplays_vendor":"sppci_vendor_Apple","sppci_cores":"10","spdisplays_mtlgpufamilysupport":"spdisplays_metal3"}]}`, true)
	devs := asMapSlice(parsed["devices"])
	if parsed["status"] != "observed" || len(devs) != 1 || devs[0]["metal_supported"] != true || devs[0]["cores"] != int64(10) || devs[0]["vendor"] != "apple" {
		t.Fatalf("unexpected parsed system_profiler: %+v", parsed)
	}

	meta, samples := ReadMacOSSensors("test", nil)
	if meta == nil {
		t.Fatalf("ReadMacOSSensors returned nil metadata")
	}
	if len(asMapSlice(meta["sources"])) != len(samples) {
		t.Fatalf("sensor sources/samples len mismatch: %d vs %d", len(asMapSlice(meta["sources"])), len(samples))
	}
}

func TestDarwinHostTicksToMicrosExactAt100Hz(t *testing.T) {
	// Float64 conversion (float64(t)/100*1e6) loses 1 ULP at values like 1638395 and 3276800,
	// truncating a 10-tick delta to 99,999 us (< 100,000 us resolution floor).
	for _, start := range []uint32{0, 1638394, 1638395, 3276800, 100_000_000} {
		a, okA := darwinHostTicksToMicros(start, 100)
		b, okB := darwinHostTicksToMicros(start+6, 100)
		c, okC := darwinHostTicksToMicros(start+10, 100)
		if !okA || !okB || !okC {
			t.Fatalf("start=%d conversion failed: ok=%v,%v,%v", start, okA, okB, okC)
		}
		if got := b - a; got != 60_000 {
			t.Fatalf("start=%d (+6 ticks) delta = %d us, want exact 60000", start, got)
		}
		if got := c - a; got != 100_000 {
			t.Fatalf("start=%d (+10 ticks) delta = %d us, want exact 100000", start, got)
		}
	}
	maxUS, ok := darwinHostTicksToMicros(math.MaxUint32, 100)
	if !ok || maxUS != int64(math.MaxUint32)*10_000 {
		t.Fatalf("MaxUint32 conversion = (%d, %v), want (%d, true)", maxUS, ok, int64(math.MaxUint32)*10_000)
	}
	if _, ok := darwinHostTicksToMicros(10, 0); ok {
		t.Fatal("expected clkTck=0 to fail conversion")
	}
}
