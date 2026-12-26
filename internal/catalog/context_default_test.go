package catalog

import "testing"

func TestSelectDefaultContext(t *testing.T) {
	estFor := func(sizeGiB int64, arch ModelKVArch) func(int64) (float64, bool) {
		return func(ctx int64) (float64, bool) {
			_, _, totalGB, ok := EstimateModelMemoryWithArch(sizeGiB*GiB, ctx, 1.0, arch)
			return totalGB, ok
		}
	}

	if got := SelectDefaultContext(131072, 0, false, estFor(5, ModelKVArch{})); got != 32768 {
		t.Fatalf("unknown memory 131K model = %d, want 32768", got)
	}
	if got := SelectDefaultContext(16384, 0, false, estFor(5, ModelKVArch{})); got != 16384 {
		t.Fatalf("unknown memory 16K model = %d, want 16384", got)
	}
	if got := SelectDefaultContext(0, 0, false, estFor(5, ModelKVArch{})); got != 32768 {
		t.Fatalf("unknown memory unknown max = %d, want 32768", got)
	}

	if got := SelectDefaultContext(131072, 48.0, true, estFor(5, ModelKVArch{})); got != 131072 {
		t.Fatalf("64G Mac 5GiB 131K model = %d, want 131072", got)
	}

	if got := SelectDefaultContext(131072, 30.0, true, estFor(18, ModelKVArch{})); got != 32768 {
		t.Fatalf("30G budget 18GiB model = %d, want 32768", got)
	}
	if got := SelectDefaultContext(131072, 36.0, true, estFor(18, ModelKVArch{})); got != 65536 {
		t.Fatalf("36G budget 18GiB model = %d, want 65536", got)
	}

	if got := SelectDefaultContext(131072, 12.0, true, estFor(9, ModelKVArch{})); got != 16384 {
		t.Fatalf("12G budget 9GiB model = %d, want 16384", got)
	}

	if got := SelectDefaultContext(131072, 8.0, true, estFor(20, ModelKVArch{})); got != 8192 {
		t.Fatalf("over-budget model = %d, want 8192", got)
	}

	if got := SelectDefaultContext(4096, 48.0, true, estFor(2, ModelKVArch{})); got != 4096 {
		t.Fatalf("4K model = %d, want 4096", got)
	}

	if got := SelectDefaultContext(0, 48.0, true, estFor(5, ModelKVArch{})); got != 32768 {
		t.Fatalf("unknown max context with ample RAM = %d, want 32768", got)
	}

	if got := ClampContextToBudget(131072, 32768, 12.0, true, estFor(9, ModelKVArch{})); got != 16384 {
		t.Fatalf("ClampContextToBudget tight 12G = %d, want 16384", got)
	}
	if got := ClampContextToBudget(131072, 32768, 48.0, true, estFor(9, ModelKVArch{})); got != 32768 {
		t.Fatalf("ClampContextToBudget ample 48G = %d, want 32768", got)
	}
}
