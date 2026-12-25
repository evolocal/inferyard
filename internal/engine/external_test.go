package engine

import (
	"slices"
	"sync"
	"testing"
)

type fakeExternalDriver struct {
	id      string
	aliases []string
	meta    Metadata
	caps    Capabilities
	proto   ProtocolSpec
}

func (f *fakeExternalDriver) ID() string                 { return f.id }
func (f *fakeExternalDriver) Aliases() []string          { return f.aliases }
func (f *fakeExternalDriver) Meta() Metadata             { return f.meta }
func (f *fakeExternalDriver) Capabilities() Capabilities { return f.caps }
func (f *fakeExternalDriver) Protocol() ProtocolSpec     { return f.proto }

func newFakeExternal(id string, aliases ...string) *fakeExternalDriver {
	return &fakeExternalDriver{
		id:      id,
		aliases: aliases,
		meta: Metadata{
			ID:            id,
			DisplayName:   "Fake " + id,
			PrimaryFormat: ModelFormatGGUF,
			ModelFormats:  []ModelFormat{ModelFormatGGUF},
		},
		caps: Capabilities{
			SupportsExtraArgs: true,
			SupportsWebUI:     true,
		},
		proto: ProtocolSpec{
			DefaultAdapterID: "local_openai_v1",
			VersionPath:      "/v1/version",
		},
	}
}

func TestLaunchArgRequestCommonSpec(t *testing.T) {
	req := LaunchArgRequest{
		Executable:         "/opt/custom/bin/serve",
		WorkingDirectory:   "/opt/custom",
		ModelPath:          "/models/qwen.gguf",
		ServedModel:        "qwen-test",
		ContextSize:        16384,
		NetworkArgs:        []string{"--host", "127.0.0.1", "--port", "48857"},
		System:             "Darwin",
		Backend:            "metal",
		Standalone:         true,
		RuntimeConfig:      "/tmp/runtime.json",
		ServerScriptPath:   "/tmp/server.py",
		PLEPaths:           []string{"/tmp/ple.bin"},
		OMLXBasePath:       "/tmp/omlx",
		ExecutableIsPython: true,
		UseMLXVLM:          true,
		HasMTP:             true,
		VLLMEager:          true,
	}

	got := req.CommonSpec()
	if got.Executable != req.Executable ||
		got.WorkingDirectory != req.WorkingDirectory ||
		got.ModelPath != req.ModelPath ||
		got.ServedModel != req.ServedModel ||
		got.ContextSize != req.ContextSize ||
		!slices.Equal(got.NetworkArgs, req.NetworkArgs) ||
		got.System != req.System ||
		got.Backend != req.Backend ||
		got.Standalone != req.Standalone ||
		got.RuntimeConfig != req.RuntimeConfig {
		t.Fatalf("CommonSpec() mismatch:\n got = %+v\n req = %+v", got, req)
	}

	// Mutating returned NetworkArgs must not mutate original request.
	got.NetworkArgs[0] = "--mutated"
	if req.NetworkArgs[0] != "--host" {
		t.Fatalf("CommonSpec() shared NetworkArgs backing array: req.NetworkArgs=%v", req.NetworkArgs)
	}

	// Nil NetworkArgs stays nil.
	empty := (LaunchArgRequest{Executable: "/bin/true"}).CommonSpec()
	if empty.NetworkArgs != nil {
		t.Fatalf("expected nil NetworkArgs, got %v", empty.NetworkArgs)
	}
}

func TestSetExternalDriversRegisterLookupAndReset(t *testing.T) {
	t.Cleanup(func() { SetExternalDrivers(nil) })

	baselineAll := All()
	baselineIDs := IDs()
	if len(ExternalIDs()) != 0 {
		t.Fatalf("initial ExternalIDs() = %v, want empty", ExternalIDs())
	}

	extZ := newFakeExternal("zeta-rt", "ZetaRuntime", "z-rt")
	extA := newFakeExternal("alpha-rt", "alpha_rt")

	if errs := SetExternalDrivers([]Driver{extZ, extA}); len(errs) != 0 {
		t.Fatalf("SetExternalDrivers returned unexpected errors: %v", errs)
	}

	// ExternalIDs must be sorted and cloned.
	extIDs := ExternalIDs()
	wantExtIDs := []string{"alpha-rt", "zeta-rt"}
	if !slices.Equal(extIDs, wantExtIDs) {
		t.Fatalf("ExternalIDs() = %v, want %v", extIDs, wantExtIDs)
	}
	extIDs[0] = "tampered"
	if !slices.Equal(ExternalIDs(), wantExtIDs) {
		t.Fatalf("ExternalIDs() returned non-cloned slice: %v", ExternalIDs())
	}

	// IDs must be lexicographically sorted across built-in + external.
	wantAllIDs := append(slices.Clone(baselineIDs), wantExtIDs...)
	slices.Sort(wantAllIDs)
	if got := IDs(); !slices.Equal(got, wantAllIDs) {
		t.Fatalf("IDs() = %v, want %v", got, wantAllIDs)
	}

	// All must preserve built-ins first in original order, followed by externals sorted by ID.
	gotAll := All()
	if len(gotAll) != len(baselineAll)+2 {
		t.Fatalf("len(All()) = %d, want %d", len(gotAll), len(baselineAll)+2)
	}
	for i, b := range baselineAll {
		if gotAll[i].ID() != b.ID() {
			t.Fatalf("All()[%d] = %q, want built-in %q", i, gotAll[i].ID(), b.ID())
		}
	}
	if gotAll[len(baselineAll)].ID() != "alpha-rt" || gotAll[len(baselineAll)+1].ID() != "zeta-rt" {
		t.Fatalf("external tail of All() = [%q, %q], want [alpha-rt, zeta-rt]",
			gotAll[len(baselineAll)].ID(), gotAll[len(baselineAll)+1].ID())
	}

	// Get / Has / Lookup / CapabilitiesOf / ProtocolOf / IsBuiltin checks.
	if d, ok := Get("  ZETA-RT "); !ok || d.ID() != "zeta-rt" {
		t.Fatalf("Get(ZETA-RT) = (%v, %v)", d, ok)
	}
	if !Has("alpha-rt") || Has("alpha_rt") {
		t.Fatalf("Has must match canonical ID only: Has(alpha-rt)=%v Has(alpha_rt)=%v", Has("alpha-rt"), Has("alpha_rt"))
	}
	if d, ok := Lookup("zetaruntime"); !ok || d.ID() != "zeta-rt" {
		t.Fatalf("Lookup(zetaruntime) = (%v, %v)", d, ok)
	}
	if d, ok := Lookup("  Z-RT "); !ok || d.ID() != "zeta-rt" {
		t.Fatalf("Lookup(Z-RT) = (%v, %v)", d, ok)
	}
	if caps, ok := CapabilitiesOf("alpha_rt"); !ok || !caps.SupportsWebUI {
		t.Fatalf("CapabilitiesOf(alpha_rt) = (%+v, %v)", caps, ok)
	}
	if proto, ok := ProtocolOf("z-rt"); !ok || proto.VersionPath != "/v1/version" {
		t.Fatalf("ProtocolOf(z-rt) = (%+v, %v)", proto, ok)
	}

	for _, builtinRef := range []string{"llama-cpp", " MLX-LM ", "llamacpp", "mlx", "vllm-metal"} {
		if !IsBuiltin(builtinRef) {
			t.Fatalf("IsBuiltin(%q) = false, want true", builtinRef)
		}
	}
	for _, nonBuiltinRef := range []string{"alpha-rt", "alpha_rt", "zeta-rt", "z-rt", "unknown", ""} {
		if IsBuiltin(nonBuiltinRef) {
			t.Fatalf("IsBuiltin(%q) = true, want false", nonBuiltinRef)
		}
	}

	// Reset with empty slice restores pure built-in state.
	if errs := SetExternalDrivers([]Driver{}); len(errs) != 0 {
		t.Fatalf("SetExternalDrivers(empty) errs = %v", errs)
	}
	if len(ExternalIDs()) != 0 || !slices.Equal(IDs(), baselineIDs) || len(All()) != len(baselineAll) {
		t.Fatalf("empty reset did not restore baseline: ext=%v ids=%v all=%d", ExternalIDs(), IDs(), len(All()))
	}
	if _, ok := Get("alpha-rt"); ok {
		t.Fatal("external driver still present after reset")
	}
	if _, ok := Lookup("z-rt"); ok {
		t.Fatal("external alias still present after reset")
	}
}

func TestSetExternalDriversRejectsConflictsAndInvalid(t *testing.T) {
	t.Cleanup(func() { SetExternalDrivers(nil) })

	origLlama, ok := Get("llama-cpp")
	if !ok {
		t.Fatal("expected built-in llama-cpp")
	}

	badID := newFakeExternal("Bad_ID")
	missingName := newFakeExternal("no-name")
	missingName.meta.DisplayName = "  "
	missingAdapter := newFakeExternal("no-adapter")
	missingAdapter.proto.DefaultAdapterID = ""

	hijackBuiltinID := newFakeExternal("llama-cpp", "fake-llama-alias")
	hijackBuiltinAliasAsID := newFakeExternal("llamacpp", "safe-unused-alias")
	hijackBuiltinIDAsAlias := newFakeExternal("ext-builtin-id-alias", "ok-alias", "vllm")
	hijackBuiltinAliasAsAlias := newFakeExternal("ext-builtin-alias", "safe-alias-2", "MLX_LM")

	validFirst := newFakeExternal("custom-one", "shared-alias", "alias-taken-as-id")
	dupExternalID := newFakeExternal("custom-one", "unique-alias-ignored")
	dupExternalAlias := newFakeExternal("custom-two", "SHARED-ALIAS")
	idHitsEarlierAlias := newFakeExternal("alias-taken-as-id")
	aliasHitsEarlierID := newFakeExternal("custom-three", "custom-one")
	validSecond := newFakeExternal("custom-four", "c4")

	errs := SetExternalDrivers([]Driver{
		nil,
		badID,
		missingName,
		missingAdapter,
		hijackBuiltinID,
		hijackBuiltinAliasAsID,
		hijackBuiltinIDAsAlias,
		hijackBuiltinAliasAsAlias,
		validFirst,
		dupExternalID,
		dupExternalAlias,
		idHitsEarlierAlias,
		aliasHitsEarlierID,
		validSecond,
	})

	if len(errs) != 12 {
		t.Fatalf("expected 12 validation/conflict errors, got %d: %v", len(errs), errs)
	}
	if got := ExternalIDs(); !slices.Equal(got, []string{"custom-four", "custom-one"}) {
		t.Fatalf("ExternalIDs() = %v, want [custom-four custom-one]", got)
	}

	// Built-in drivers and aliases must remain completely intact.
	if got, ok := Get("llama-cpp"); !ok || got != origLlama {
		t.Fatalf("built-in llama-cpp was overwritten: %v", got)
	}
	if got, ok := Lookup("llamacpp"); !ok || got != origLlama {
		t.Fatalf("built-in alias llamacpp was overwritten: %v", got)
	}
	if got, ok := Lookup("mlx_lm"); !ok || got.ID() != "mlx-lm" {
		t.Fatalf("built-in alias mlx_lm was overwritten: %v", got)
	}

	// Skipped drivers must not leak any of their non-conflicting aliases.
	for _, leaked := range []string{"fake-llama-alias", "safe-unused-alias", "ok-alias", "safe-alias-2", "unique-alias-ignored"} {
		if _, found := Lookup(leaked); found {
			t.Fatalf("skipped driver leaked alias %q into Lookup", leaked)
		}
	}

	// Passing only conflicting drivers replaces prior externals back to pure built-in table.
	errs2 := SetExternalDrivers([]Driver{hijackBuiltinID})
	if len(errs2) != 1 {
		t.Fatalf("expected 1 error, got %v", errs2)
	}
	if len(ExternalIDs()) != 0 {
		t.Fatalf("expected pure built-in fallback when all entries fail, got ExternalIDs=%v", ExternalIDs())
	}
}

func TestSetExternalDriversConcurrentReadWriteRace(t *testing.T) {
	t.Cleanup(func() { SetExternalDrivers(nil) })

	baselineIDs := IDs()
	setA := []Driver{newFakeExternal("race-a", "ra"), newFakeExternal("race-b", "rb")}
	setB := []Driver{newFakeExternal("race-c", "rc")}

	const (
		writers    = 4
		readers    = 8
		iterations = 200
	)
	var wg sync.WaitGroup
	wg.Add(writers + readers)

	for w := 0; w < writers; w++ {
		go func(idx int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				switch (i + idx) % 3 {
				case 0:
					_ = SetExternalDrivers(setA)
				case 1:
					_ = SetExternalDrivers(setB)
				default:
					_ = SetExternalDrivers(nil)
				}
			}
		}(w)
	}

	for r := 0; r < readers; r++ {
		go func() {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				ids := IDs()
				if !slices.IsSorted(ids) || len(ids) < len(baselineIDs) {
					t.Errorf("invalid IDs snapshot: %v", ids)
					return
				}
				all := All()
				if len(all) < len(baselineIDs) || all[0].ID() != "llama-cpp" {
					t.Errorf("invalid All snapshot len=%d", len(all))
					return
				}
				ext := ExternalIDs()
				if !slices.IsSorted(ext) {
					t.Errorf("unsorted ExternalIDs snapshot: %v", ext)
					return
				}
				if d, ok := Get("llama-cpp"); !ok || d.ID() != "llama-cpp" {
					t.Errorf("built-in Get(llama-cpp) failed during concurrent update")
					return
				}
				if d, ok := Lookup("llamacpp"); !ok || d.ID() != "llama-cpp" {
					t.Errorf("built-in Lookup(llamacpp) failed during concurrent update")
					return
				}
				_, _ = Lookup("ra")
				_, _ = CapabilitiesOf("rc")
				_, _ = ProtocolOf("rb")
				_ = Has("race-a")
				if !IsBuiltin("llama-cpp") || IsBuiltin("race-a") {
					t.Errorf("IsBuiltin invariant violated")
					return
				}
			}
		}()
	}

	wg.Wait()
}
