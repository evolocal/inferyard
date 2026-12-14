package core

import "testing"

func TestCatalogModelURLsArePinned(t *testing.T) {
	for _, entry := range Catalog() {
		if entry.Kind != CatalogModel {
			continue
		}
		if entry.Format == "strata_pack" {
			if entry.PolystrataFamily == "" || entry.PolystrataModel == "" || !entry.Downloadable() {
				t.Errorf("invalid strata_pack catalog model %s: %+v", entry.ID, entry)
			}
		} else {
			urls := []string{entry.URL}
			if entry.MirrorURL != "" {
				urls = append(urls, entry.MirrorURL)
			}
			for _, raw := range urls {
				if (entry.Format == "directory" && !validDirectorySource(raw)) || (entry.Format != "directory" && !validSource(raw)) {
					t.Errorf("catalog model %s URL is not pinned: %s", entry.ID, raw)
				}
				if PinnedSourceRevision(raw) == "" {
					t.Errorf("PinnedSourceRevision(%s) = empty", raw)
				}
				if got, ok := CatalogEntryByURL(raw); !ok || got.ID != entry.ID {
					t.Errorf("CatalogEntryByURL(%s) = (%q, %v), want %q", raw, got.ID, ok, entry.ID)
				}
				if entry.Bytes > 0 {
					if total := catalogTotalBytes(raw); total == nil || *total != entry.Bytes {
						t.Errorf("catalogTotalBytes(%s) = %v, want %d", raw, total, entry.Bytes)
					}
				}
			}
		}
		if entry.Publisher == "" || entry.Parameters == "" || entry.Quantization == "" || entry.Summary == "" || entry.MinRAMBytes <= 0 || entry.RecommendedContext <= 0 {
			t.Errorf("catalog model %s missing metadata/specs: %+v", entry.ID, entry)
		}
	}
}
