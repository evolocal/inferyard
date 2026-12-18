package pages

import (
	"sync"
	"testing"
)

// Captured at package initialization before any test resolves a brand icon.
var loadedBrandSVGsAtInit = loadedBrandSVGCount()

func TestBrandIconsLazyLoadedOnDemand(t *testing.T) {
	if loadedBrandSVGsAtInit != 0 {
		t.Fatalf("expected 0 brand SVGs parsed during package init, got %d", loadedBrandSVGsAtInit)
	}

	// Verify an isolated lazyBrandSVG parses on demand and returns a stable pointer across goroutines.
	entry := newLazyBrandSVG("qwen-color.svg")
	if entry.loaded.Load() {
		t.Fatal("fresh lazyBrandSVG must not be loaded before first get()")
	}
	var wg sync.WaitGroup
	results := make([]any, 8)
	for i := range results {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx] = entry.get()
		}(i)
	}
	wg.Wait()
	if !entry.loaded.Load() || results[0] == nil {
		t.Fatal("expected lazyBrandSVG to load valid SVG")
	}
	for i := 1; i < len(results); i++ {
		if results[i] != results[0] {
			t.Fatalf("expected stable *ui.SVG pointer across calls, mismatch at %d", i)
		}
	}

	// Verify resolving one icon leaves the vast majority of the 43 brand icons unloaded.
	svgAppleOS, mono := resolveBrandOSIcon("darwin")
	if svgAppleOS == nil || !mono {
		t.Fatalf("resolveBrandOSIcon(darwin) = (%v, %v), want non-nil monochrome", svgAppleOS, mono)
	}
	svgAppleHW, _ := resolveBrandHardwareIcon("Apple M4 Max")
	if svgAppleHW != svgAppleOS {
		t.Fatal("expected OS and hardware Apple icon lookups to share the same *ui.SVG pointer")
	}
	if loaded := loadedBrandSVGCount(); loaded >= len(allLazyBrandSVGs) {
		t.Fatalf("expected lazy loading to avoid parsing all %d brand icons, loaded=%d", len(allLazyBrandSVGs), loaded)
	}

	// Verify all 43 embedded brand icons exist and parse without panicking.
	for _, item := range allLazyBrandSVGs {
		if got := item.get(); got == nil {
			t.Fatalf("embedded brand icon %q parsed to nil", item.file)
		}
	}
}
