package provisioning

import "testing"

func TestInkling2LlamaAutoInstallAndPrismPriority(t *testing.T) {
	if !LlamaVersionSupportsInkling2("b12774") || !LlamaVersionSupportsInkling2("b13526") || !LlamaVersionSupportsInkling2("v1.1.0") ||
		LlamaVersionSupportsInkling2("prism-b12368-cefef7c") || LlamaVersionSupportsInkling2("prism-b12397-30256a2") ||
		LlamaVersionSupportsInkling2("prism-b13999") || LlamaVersionSupportsInkling2("b12368") || LlamaVersionSupportsInkling2("v0.7.0") {
		t.Fatal("LlamaVersionSupportsInkling2 mismatch")
	}

	winNormal := ResolveAutoInstallEngine(AutoEngineResolveRequest{
		Format: "gguf", Architecture: "MuseGlimmer", Name: "Muse-Glimmer-1.5-30B-UD-Q4_K_XL.gguf",
		GOOS: "windows", GOARCH: "amd64",
	})
	if !winNormal.RequiresInkling2 || winNormal.RequiresPrism || winNormal.Build.InstallMode != AutoEngineInstallManual {
		t.Fatalf("unexpected normal Muse-Glimmer resolution on windows/amd64: %+v", winNormal)
	}

	for _, name := range []string{"Muse-Glimmer-PTQ1_0.gguf", "Muse-Glimmer-PQ2_0.gguf"} {
		prismRes := ResolveAutoInstallEngine(AutoEngineResolveRequest{
			Format: "gguf", Architecture: "MuseGlimmer", Name: name,
			GOOS: "darwin", GOARCH: "arm64",
		})
		if !prismRes.RequiresPrism || prismRes.RequiresInkling2 || prismRes.Build.Distribution != "PrismML" {
			t.Fatalf("%s must prioritize PrismML without RequiresInkling2 conflict: %+v", name, prismRes)
		}
	}
}

func TestLoadRuntimeProfileVersionTimeoutFloor(t *testing.T) {
	for _, name := range []string{"prism-b10743-adfffbe-win-cpu-x64", "prism-b10743-adfffbe-win-cuda-12.4-x64"} {
		prof, _, err := loadRuntimeProfile(name)
		if err != nil {
			t.Fatalf("loadRuntimeProfile(%q) failed: %v", name, err)
		}
		if prof.versionTimeoutSeconds < 30 {
			t.Fatalf("loadRuntimeProfile(%q).versionTimeoutSeconds = %d, want >= 30", name, prof.versionTimeoutSeconds)
		}
	}
}
