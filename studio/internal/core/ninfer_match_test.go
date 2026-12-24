package core

import "testing"

func TestMatchNInferReleaseAsset(t *testing.T) {
	assets := []remoteReleaseAsset{
		{Name: "SHA256SUMS-ninfer-windows-x64-cuda12.9-sm60-61-70-75-80-86-89-a6d1d222c949.txt", URL: "https://example.invalid/sums.txt"},
		{Name: "ninfer-linux-x64-cuda12.9-sm60-61-70-75-80-86-89-a6d1d222c949.tar.zst.001", URL: "https://example.invalid/linux.tar.zst.001"},
		{Name: "ninfer-windows-x64-cuda12.9-sm60-61-70-75-80-86-89-a6d1d222c949.7z.001", URL: "https://example.invalid/cuda12.7z.001"},
		{Name: "ninfer-windows-x64-cuda13.4-sm75-80-86-89-120a-a6d1d222c949.7z.001", URL: "https://example.invalid/cuda13.7z.001"},
		{Name: "ninfer-windows-x64-cuda12.9-13.4-a6d1d222c949.7z.001", URL: "https://example.invalid/dual.7z.001"},
	}

	rtx40, ok := matchNInferReleaseAsset(assets, registryEntry{displayName: "NInfer · RTX 40", path: `C:\engines\ninfer-rtx40\ninfer-kvmem-server.exe`})
	if !ok || rtx40.URL != "https://example.invalid/cuda12.7z.001" {
		t.Fatalf("RTX 40 match = (%+v, %v), want cuda12.7z.001", rtx40, ok)
	}

	rtx50, ok := matchNInferReleaseAsset(assets, registryEntry{displayName: "NInfer · RTX 50", path: `C:\engines\ninfer-rtx50\ninfer-serve.exe`})
	if !ok || rtx50.URL != "https://example.invalid/cuda13.7z.001" {
		t.Fatalf("RTX 50 match = (%+v, %v), want cuda13.7z.001", rtx50, ok)
	}

	generic, ok := matchNInferReleaseAsset(assets, registryEntry{displayName: "NInfer", path: `C:\engines\ninfer\ninfer-serve.exe`})
	if !ok || generic.URL != "https://example.invalid/cuda12.7z.001" {
		t.Fatalf("generic match = (%+v, %v), want cuda12.7z.001", generic, ok)
	}
}
