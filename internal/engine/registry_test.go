package engine

import (
	"context"
	"slices"
	"testing"
)

type stubDriver struct {
	id      string
	aliases []string
	meta    Metadata
	caps    Capabilities
	proto   ProtocolSpec
}

func (s stubDriver) ID() string                 { return s.id }
func (s stubDriver) Aliases() []string          { return s.aliases }
func (s stubDriver) Meta() Metadata             { return s.meta }
func (s stubDriver) Capabilities() Capabilities { return s.caps }
func (s stubDriver) Protocol() ProtocolSpec     { return s.proto }

type unloadableStub struct {
	stubDriver
	unloaded bool
}

func (u *unloadableStub) UnloadBeforeStop(_ context.Context, _ string) error {
	u.unloaded = true
	return nil
}

func TestRegistryRegisterLookupAndIsolation(t *testing.T) {
	reg := NewRegistry()

	strata := stubDriver{
		id:   "strata",
		meta: Metadata{ID: "strata", DisplayName: "Strata"},
		caps: Capabilities{RequiresRuntimeConfig: true, SupportsGracefulUnload: true},
		proto: ProtocolSpec{
			DefaultAdapterID: "local_openai_v1",
			Reasoning:        ReasoningStyleReasoningEffort,
		},
	}
	poly := &unloadableStub{
		stubDriver: stubDriver{
			id:      "polystrata",
			aliases: []string{"polystrata-server"},
			meta:    Metadata{ID: "polystrata", DisplayName: "PolyStrata"},
			caps:    Capabilities{RequiresRuntimeConfig: true, SupportsGracefulUnload: true},
			proto: ProtocolSpec{
				DefaultAdapterID: "local_openai_v1",
				Reasoning:        ReasoningStyleReasoningEffort,
			},
		},
	}

	if err := reg.Register(strata); err != nil {
		t.Fatalf("register strata: %v", err)
	}
	if err := reg.Register(poly); err != nil {
		t.Fatalf("register polystrata: %v", err)
	}

	if !reg.Has("strata") || !reg.Has("POLYSTRATA") {
		t.Fatalf("expected Has to normalize and resolve both drivers")
	}
	if reg.Has("polystrata-server") {
		t.Fatalf("Has must match canonical IDs only, not aliases")
	}

	got, ok := reg.Lookup("polystrata-server")
	if !ok || got.ID() != "polystrata" {
		t.Fatalf("Lookup alias failed: ok=%v got=%v", ok, got)
	}

	if ids := reg.IDs(); !slices.Equal(ids, []string{"polystrata", "strata"}) {
		t.Fatalf("unexpected sorted IDs: %v", ids)
	}

	unloader, ok := As[GracefulUnloader](got)
	if !ok {
		t.Fatalf("expected polystrata stub to satisfy GracefulUnloader")
	}
	if err := unloader.UnloadBeforeStop(context.Background(), "http://127.0.0.1:8080"); err != nil {
		t.Fatalf("UnloadBeforeStop failed: %v", err)
	}
	if !poly.unloaded {
		t.Fatalf("expected UnloadBeforeStop side effect")
	}

	if _, ok := As[GracefulUnloader](strata); ok {
		t.Fatalf("strata stub should not satisfy GracefulUnloader")
	}
}

func TestRegistryRejectsDuplicatesAndInvalidIDs(t *testing.T) {
	reg := NewRegistry()

	badCases := []Driver{
		nil,
		stubDriver{id: "Strata", meta: Metadata{DisplayName: "Strata"}, proto: ProtocolSpec{DefaultAdapterID: "local_openai_v1"}},
		stubDriver{id: "plugin:strata", meta: Metadata{DisplayName: "Strata"}, proto: ProtocolSpec{DefaultAdapterID: "local_openai_v1"}},
		stubDriver{id: "strata", meta: Metadata{DisplayName: ""}, proto: ProtocolSpec{DefaultAdapterID: "local_openai_v1"}},
		stubDriver{id: "strata", meta: Metadata{DisplayName: "Strata"}, proto: ProtocolSpec{}},
		stubDriver{id: "strata", aliases: []string{"strata"}, meta: Metadata{DisplayName: "Strata"}, proto: ProtocolSpec{DefaultAdapterID: "local_openai_v1"}},
	}
	for i, drv := range badCases {
		if err := reg.Register(drv); err == nil {
			t.Errorf("case %d: expected registration error, got nil", i)
		}
	}

	valid := stubDriver{
		id:      "strata",
		aliases: []string{"strata-legacy"},
		meta:    Metadata{DisplayName: "Strata"},
		proto:   ProtocolSpec{DefaultAdapterID: "local_openai_v1"},
	}
	if err := reg.Register(valid); err != nil {
		t.Fatalf("unexpected error registering valid driver: %v", err)
	}
	if err := reg.Register(valid); err == nil {
		t.Fatalf("expected duplicate registration to fail")
	}
	collidingAlias := stubDriver{
		id:    "strata-legacy",
		meta:  Metadata{DisplayName: "Colliding"},
		proto: ProtocolSpec{DefaultAdapterID: "local_openai_v1"},
	}
	if err := reg.Register(collidingAlias); err == nil {
		t.Fatalf("expected driver ID colliding with existing alias to fail")
	}
}
