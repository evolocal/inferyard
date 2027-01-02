package pages

import (
	"testing"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func TestRunningServiceDockPrioritizesLaunchOverDisconnectForConnectedCLIApp(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	f := c3SeedClientsFixture(t, 1740, 950)
	svc := runningStandaloneSvc("svc-qwen", "Qwen3-8B-Q4.gguf", "llama.cpp · Metal", "llama-cpp", 8192, 8081)
	svc.Endpoint, svc.EstimatedMemoryGB = "http://127.0.0.1:8081", 6.2
	f.s.managedServices, f.s.engineState = []core.EngineState{svc}, svc
	f.focus(t, "initial client detection")

	click(t, f.tt, trf("services.card.clients_dock.connect_for", "client", "Codex"))
	f.drain(t, "connect codex from service dock")

	requireFind(t, f.tt, trf("services.clients.action.launch", "client", "Codex"))
	requireNoTexts(t, f.tt, trf("services.card.clients_dock.disconnect_for", "client", "Codex"))
	rdCapture(t, f.tt, "ux-dock-connected-launch.png", 1740, 950)
}
