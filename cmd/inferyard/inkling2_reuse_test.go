package main

import (
	"path/filepath"
	"testing"
)

func TestModelAcquireMuseGlimmerPrismReusePriority(t *testing.T) {
	for _, tc := range []struct {
		name        string
		expectReuse bool
	}{
		{"Other-PTQ1_0", true},
		{"Muse-Glimmer-PTQ1_0", true},
		{"Muse-Glimmer-PQ2_0", true},
		{"Muse-Glimmer-Q4_K_M", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			stubMacAcquireEnv(t, []M{{"family": "llama-cpp", "executable": filepath.Join(dir, "prism-b12397", "llama-server"), "version": "prism-b12397-30256a2"}})
			src := "https://huggingface.co/org/repo/blob/0123456789abcdef0123456789abcdef01234567/" + tc.name + ".gguf"
			code, doc, _, _ := captureModelCLI(t, "--source", src, "--out", filepath.Join(dir, "models"), "--with-engine")
			if !tc.expectReuse {
				if code != exitBlocked || stringSliceFromAny(doc["limitations"])[0] != "engine_install_confirmation_required" {
					t.Fatalf("expected incompatible PrismML to require install confirmation, got code=%d doc=%v", code, doc)
				}
				return
			}
			if code != exitOK || doc["details"].(M)["engine"].(M)["status"] != "already_installed" {
				t.Fatalf("expected installed PrismML reuse, got code=%d limitations=%v details=%v", code, doc["limitations"], doc["details"])
			}
		})
	}
}
