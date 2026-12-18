package core

import (
	"testing"

	"inferyard/studio/internal/inferyard"
)

func TestCloneStudioRunLightPreservesAndIsolatesMachineGPU(t *testing.T) {
	cpu := "Intel Core i9-14900K"
	gpu := "NVIDIA GeForce RTX 4090"
	cores := int64(32)
	mem := int64(64) << 30
	orig := inferyard.StudioRun{
		Profile: inferyard.StudioProfile{
			Machine: inferyard.StudioMachine{
				CPU:              &cpu,
				GPU:              &gpu,
				LogicalCPUs:      &cores,
				MemoryTotalBytes: &mem,
			},
		},
	}
	cloned := cloneStudioRunLight(orig)
	if cloned.Profile.Machine.GPU == nil || *cloned.Profile.Machine.GPU != gpu {
		t.Fatalf("cloned Machine.GPU = %v, want %q", cloned.Profile.Machine.GPU, gpu)
	}
	*cloned.Profile.Machine.GPU = "mutated"
	if *orig.Profile.Machine.GPU != gpu {
		t.Fatalf("mutating cloned GPU affected original: %q", *orig.Profile.Machine.GPU)
	}
}
