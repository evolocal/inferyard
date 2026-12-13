package core

import (
	"os"
	"path/filepath"
	"testing"
)

func newOwnerReopenService(t *testing.T, ws string, rec engineOwner, ticks func(int64) (int64, error)) *Service {
	t.Helper()
	must(t, writeEngineOwner(ownerPath(ws), rec))
	settingsPath := filepath.Join(t.TempDir(), "settings.json")
	mustWriteJSON(t, settingsPath, UserSettings{WorkspaceRoot: &ws}, 0o600)
	return newTestService(t, Options{
		SettingsPath: settingsPath, ProcessStartTicks: ticks,
	})
}

func TestAdoptionRefusedWhenIdentityUnreadable(t *testing.T) {
	s := newOwnerReopenService(t, t.TempDir(), engineOwner{
		PID: 4242, StartTicks: 123, Origin: EngineOriginStandalone, Family: "llama-cpp", Engine: "llama-cpp",
		Model: "/models/qwen.gguf", ModelName: "qwen.gguf", Endpoint: "http://127.0.0.1:48857", LogFile: "engine.log", Candidate: "qwen-llama-8192",
	}, func(int64) (int64, error) { return 0, os.ErrPermission })
	if got := s.Engine(); got.State != "orphaned" || got.Adopted || got.Error == nil || got.Error.Code != "service_identity_unreadable" {
		t.Fatalf("expected orphaned with service_identity_unreadable, got %+v", got)
	}
}
