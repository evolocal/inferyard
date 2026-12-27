package pages

import (
	"context"
	"slices"

	sy "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/clientconnect"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
)

type clientTerminalUIState struct {
	loaded, prefLoaded, detecting    bool
	seq                              uint64
	installed                        []core.ClientTerminalApp
	selected                         string
	barDraft, detailDraft, dockDraft string
	detectFn                         func() []core.ClientTerminalApp
	loadPrefFn                       func() string
	savePrefFn                       func(string)
}

func (s *viewState) ensureClientTerminalsLoaded() {
	if !s.clients.terminals.loaded && !s.clients.terminals.detecting {
		s.probeClientTerminals(false)
	}
}

func (s *viewState) probeClientTerminals(force bool) {
	ts := &s.clients.terminals
	if ts.detecting && !force {
		return
	}
	detectFn := ts.detectFn
	if detectFn == nil && s.service != nil {
		detectFn = s.service.DetectClientTerminals
	}
	if detectFn == nil {
		return
	}
	loadPrefFn := ts.loadPrefFn
	if loadPrefFn == nil && s.service != nil {
		loadPrefFn = s.service.PreferredClientTerminal
	}
	needPref := !ts.prefLoaded && loadPrefFn != nil

	if s.win == nil {
		ts.installed = detectFn()
		if needPref {
			ts.selected = clientconnect.NormalizeTerminalID(loadPrefFn())
			ts.prefLoaded = true
		}
		ts.loaded, ts.detecting = true, false
		s.syncClientTerminalDrafts()
		return
	}

	ts.detecting, ts.seq = true, ts.seq+1
	seq := ts.seq
	type terminalProbeResult struct {
		installed []core.ClientTerminalApp
		pref      string
		hasPref   bool
	}
	runAsyncUI(s, s.ctx, func(context.Context) terminalProbeResult {
		res := terminalProbeResult{installed: detectFn()}
		if needPref {
			res.pref = clientconnect.NormalizeTerminalID(loadPrefFn())
			res.hasPref = true
		}
		return res
	}, func(res terminalProbeResult) {
		if ts.seq != seq {
			return
		}
		ts.installed = res.installed
		if res.hasPref && !ts.prefLoaded {
			ts.selected = res.pref
			ts.prefLoaded = true
		}
		ts.loaded, ts.detecting = true, false
		s.syncClientTerminalDrafts()
	})
}

func (s *viewState) installedClientTerminals() []core.ClientTerminalApp {
	s.ensureClientTerminalsLoaded()
	return s.clients.terminals.installed
}

func (s *viewState) effectiveClientTerminal() string {
	terms := s.installedClientTerminals()
	sel := clientconnect.NormalizeTerminalID(s.clients.terminals.selected)
	if sel == "" {
		return ""
	}
	if slices.ContainsFunc(terms, func(app core.ClientTerminalApp) bool {
		return clientconnect.NormalizeTerminalID(app.ID) == sel
	}) {
		return sel
	}
	return ""
}

func (s *viewState) syncClientTerminalDrafts() {
	eff := s.effectiveClientTerminal()
	s.clients.terminals.barDraft = eff
	s.clients.terminals.detailDraft = eff
	s.clients.terminals.dockDraft = eff
}

func (s *viewState) setSelectedClientTerminal(raw string) {
	norm := clientconnect.NormalizeTerminalID(raw)
	ts := &s.clients.terminals
	if norm == ts.selected && ts.prefLoaded {
		return
	}
	ts.selected, ts.prefLoaded = norm, true
	ts.barDraft, ts.detailDraft, ts.dockDraft = norm, norm, norm
	if ts.savePrefFn != nil {
		ts.savePrefFn(norm)
		return
	}
	if s.service != nil {
		svc := s.service
		if s.win == nil {
			svc.SavePreferredClientTerminal(norm)
			return
		}
		go svc.SavePreferredClientTerminal(norm)
	}
}

func (s *viewState) clientTerminalOptions(terms []core.ClientTerminalApp) []richSelectOption[string] {
	if len(terms) == 0 {
		return nil
	}
	defaultName := ""
	for _, app := range terms {
		if app.IsDefault && trim(app.DisplayName) != "" {
			defaultName = trim(app.DisplayName)
			break
		}
	}
	defaultID := defaultClientTerminalID(terms)
	autoLabel := tr("services.clients.terminal.auto")
	if defaultName != "" {
		autoLabel = trf("services.clients.terminal.auto_with_name", "terminal", defaultName)
	}
	leadingFor := func(termID string) func() {
		return func() {
			renderTerminalBrandIcon(termID, 15, design.TokensOf().Color.FgPrimary)
		}
	}
	opts := make([]richSelectOption[string], 0, len(terms)+1)
	opts = append(opts, richSelectOption[string]{
		Value:   "",
		Label:   autoLabel,
		Display: autoLabel,
		Leading: leadingFor(defaultID),
	})
	seen := map[string]bool{}
	for _, app := range terms {
		id := clientconnect.NormalizeTerminalID(app.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		name := trim(app.DisplayName)
		if name == "" {
			name = id
		}
		opts = append(opts, richSelectOption[string]{
			Value:   id,
			Label:   name,
			Display: name,
			Leading: leadingFor(id),
		})
	}
	return opts
}

func (s *viewState) renderClientsBarTerminalSelect() {
	terms := s.installedClientTerminals()
	if len(terms) == 0 {
		return
	}
	t := design.TokensOf()
	g, c, ty := t.Space.Rel, t.Color, t.Type
	s.clients.terminals.barDraft = s.effectiveClientTerminal()
	bindSignal(&s.clients.terminals.barDraft, true, s.setSelectedClientTerminal)

	row := ui.Row().Key("clients-terminal-bar-select").Style(svcNoShr, sy.Align(sy.Center), sy.Gap(g.Tight))
	row.Children(func() {
		lbl := ui.Text(tr("services.clients.terminal.label")).Style(sy.FontSize(ty.Caption), sy.FontWeight(600), sy.TextColor(c.FgPrimary), svcNoShr, svc1L)
		design.Tooltip(lbl, tr("services.clients.terminal.tip"))
		ui.Box().Style(sy.MinWidth(164), sy.MaxWidth(236)).Children(func() {
			renderStudioSelect(studioSelectSpec[string]{
				Key:       "clients-terminal-select",
				Name:      tr("services.clients.terminal.label"),
				Selected:  &s.clients.terminals.barDraft,
				Options:   s.clientTerminalOptions(terms),
				MinPopupW: 224,
				Rich:      true,
				Prominent: true,
			})
		})
	})
}

func (s *viewState) renderClientDetailTerminalSelect(cs core.ClientStatus) {
	if !cs.CanLaunch || isMagpieClient(cs) {
		return
	}
	terms := s.installedClientTerminals()
	if len(terms) == 0 {
		return
	}
	t := design.TokensOf()
	s.clients.terminals.detailDraft = s.effectiveClientTerminal()
	bindSignal(&s.clients.terminals.detailDraft, true, s.setSelectedClientTerminal)

	vStack(t.Space.Rel.Atomic, func() {
		bodyTxt(tr("services.clients.terminal.detail_label"), t.Color.FgPrimary, sy.FontWeight(600), svc1L)
		renderStudioSelect(studioSelectSpec[string]{
			Key:       "client-detail-terminal-select-" + cs.ClientID,
			Name:      tr("services.clients.terminal.detail_label"),
			Selected:  &s.clients.terminals.detailDraft,
			Options:   s.clientTerminalOptions(terms),
			MinPopupW: 228,
			Rich:      true,
			Prominent: true,
		})
	})
}

func (s *viewState) renderClientsDockTerminalSelect() {
	terms := s.installedClientTerminals()
	if len(terms) == 0 {
		return
	}
	t := design.TokensOf()
	s.clients.terminals.dockDraft = s.effectiveClientTerminal()
	bindSignal(&s.clients.terminals.dockDraft, true, s.setSelectedClientTerminal)

	box := ui.Box().Key("svc-dock-terminal-row").Style(svcNoShr, sy.MinWidth(156), sy.MaxWidth(244))
	design.Tooltip(box, tr("services.clients.terminal.tip"))
	box.Children(func() {
		renderStudioSelect(studioSelectSpec[string]{
			Key:         "svc-dock-terminal-select",
			Name:        tr("services.clients.terminal.label"),
			Prefix:      tr("services.clients.terminal.label"),
			Selected:    &s.clients.terminals.dockDraft,
			Options:     s.clientTerminalOptions(terms),
			MinPopupW:   216,
			MinTriggerH: t.Control.SM,
			CompactRad:  true,
			Rich:        true,
			Prominent:   true,
		})
	})
}
