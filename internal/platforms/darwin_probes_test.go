//go:build darwin

package platforms

import (
	"context"
	"math"
	"os"
	"slices"
	"strings"
	"testing"
	"unsafe"
)

func TestMacOSNativeProbesAndTicks(t *testing.T) {
	if unsafe.Sizeof(smcKeyData{}) != smcExpectedKeyDataSize {
		t.Fatalf("smcKeyData size=%d, want %d", unsafe.Sizeof(smcKeyData{}), smcExpectedKeyDataSize)
	}
	if bootID, err := BootID(); err != nil || len(bootID) != 36 {
		t.Fatalf("BootID() = (%q, %v)", bootID, err)
	}
	pid := os.Getpid()
	if exe, err := ProcessExecutable(pid); err != nil || exe == "" {
		t.Fatalf("ProcessExecutable(self) = (%q, %v)", exe, err)
	}
	if args, err := ProcessArguments(pid); err != nil || len(args) == 0 || (!strings.Contains(args[0], ".test") && args[0] != os.Args[0]) {
		t.Fatalf("ProcessArguments(self) = (%v, %v)", args, err)
	}
	if allPIDs, err := ListAllPIDs(); err != nil || !slices.Contains(allPIDs, pid) {
		t.Fatalf("ListAllPIDs missing self %d (err=%v)", pid, err)
	}
	if _, err := ListChildPIDs(pid); err != nil {
		t.Fatalf("ListChildPIDs(self): %v", err)
	}
	if rss, _, _, err := darwinReadTaskInfo(pid); err != nil || rss == 0 {
		t.Fatalf("darwinReadTaskInfo(self) = (%d, %v)", rss, err)
	}
	if swap := SwapSnapshot(); swap["page_size_bytes"] == nil {
		t.Fatalf("SwapSnapshot missing page_size_bytes: %+v", swap)
	}
	if cltOK, _ := XcodeCLTInstalled(context.Background()); cltOK == nil {
		t.Fatal("XcodeCLTInstalled returned nil")
	}
	if gpu := AppleGPUSnapshot(context.Background(), true); gpu["status"] == "" {
		t.Fatalf("unexpected AppleGPUSnapshot: %+v", gpu)
	}
	s := NewMacOSSensors()
	meta, samples := s.Metadata(), s.Collect("test", nil)
	s.Close()
	if meta == nil || len(asMapSlice(meta["sources"])) != len(samples) {
		t.Fatalf("MacOSSensors mismatch: meta=%+v samples=%d", meta, len(samples))
	}
	for _, start := range []uint32{0, 1638394, 1638395, 3276800, 100_000_000} {
		a, okA := darwinHostTicksToMicros(start, 100)
		b, okB := darwinHostTicksToMicros(start+10, 100)
		if !okA || !okB || b-a != 100_000 {
			t.Fatalf("start=%d delta=%d want 100000", start, b-a)
		}
	}
	if maxUS, ok := darwinHostTicksToMicros(math.MaxUint32, 100); !ok || maxUS != int64(math.MaxUint32)*10_000 {
		t.Fatalf("MaxUint32 conversion = (%d, %v)", maxUS, ok)
	}
	if _, ok := darwinHostTicksToMicros(10, 0); ok {
		t.Fatal("expected clkTck=0 to fail")
	}
}
