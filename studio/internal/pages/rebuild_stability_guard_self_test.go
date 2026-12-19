package pages

import (
	"strings"
	"testing"
)

func TestPagesRebuildGuardrailsRejectViolations(t *testing.T) {
	cases := []struct {
		name, rel, src, wantSubstr string
		want                       int
	}{
		{
			name: "rejects_after_timer_global_notify", rel: "studio/internal/pages/bad_after.go", want: 6, wantSubstr: "liveElapsedSignal",
			src: `package pages; func bad(c, s any) {
	c.After(1, func() { s.notify() }); c.After(1, func() { notifyActiveView() }); c.After(1, func() { s.notifyAsync() })
	c.After(1, func() { s.updateView(func() {}) }); c.After(1, func() { s.updateViewIfActive(func() {}) })
	cb := func() { s.notify() }; c.After(1, cb)
}`,
		},
		{
			name: "rejects_after_timer_direct_function_and_method_values", rel: "studio/internal/pages/bad_after_direct.go", want: 3, wantSubstr: "liveElapsedSignal",
			src: `package pages; func bad(c, s, ui, time any) {
	ui.OnCleanup(c.After(time.Second, s.notify))
	c.After(time.Second, notifyActiveView)
	c.After(time.Second, s.notifyAsync)
}`,
		},
		{
			name: "rejects_baseline_sweep_and_copy_strip_direct_callbacks", rel: "studio/internal/pages/sweep_list_rows.go", want: 2, wantSubstr: "liveElapsedSignal",
			src: `package pages; func baseline(c, s, ui, time any) {
	ui.OnCleanup(c.After(time.Second, s.notify))
	cancel := c.After(time.Second, notifyActiveView)
	ui.OnCleanup(cancel)
}`,
		},
		{
			name: "rejects_ui_loop", rel: "studio/internal/pages/bad_loop.go", want: 1, wantSubstr: "RepaintNext",
			src: `package pages; func bad() { ui.Loop(1, func() {}) }`,
		},
		{
			name: "rejects_direct_entrance_and_bare_overlay", rel: "studio/internal/pages/bad_overlay.go", want: 2, wantSubstr: "OverlayHost",
			src: `package pages; func bad(el any) { design.Entrance{}.Play(el); ui.Overlay(func() {}) }`,
		},
		{
			name: "rejects_empty_stagger_and_bindSettingDraft_targets", rel: "studio/internal/pages/bad_keys.go", want: 8,
			src: `package pages; func bad(a any) {
	staggerColumn("", 8, func(items any) {}); _ = beginStaggerList("  ", 0); _ = design.BeginStaggerListKeyed("", 0)
	drawer(bindSettingDraft(false, nil), drawerOptions{}, nil); _ = studioSelect(bindSettingDraft(0, nil))
	studioPopover(a, bindSettingDraft(false, nil), popoverMotion{}, nil)
	dOpen := bindSettingDraft(false, nil); drawer(dOpen, drawerOptions{}, nil)
	dSel := bindSettingDraft("a", nil); _ = studioSelect(dSel)
}`,
		},
		{
			name: "accepts_valid_local_signals_and_stable_keys", rel: "studio/internal/pages/good.go", want: 0,
			src: `package pages; func good(c, sig any, open *bool, sel *string) {
	c.After(1, func() { sig.Set(true) }); staggerColumn("stable-list", 8, func(items any) {})
	drawer(open, drawerOptions{}, nil); _ = studioSelect(sel)
	notify := func() { sig.Set(true) }; c.After(1, notify); c.After(1, func() { notify() })
}`,
		},
		{
			name: "rejects_shadowed_local_closure_calling_global_notify", rel: "studio/internal/pages/bad_shadow.go", want: 3, wantSubstr: "liveElapsedSignal",
			src: `package pages; func bad(c, s, sig any) {
	notify := func() { s.notify() }; c.After(1, notify)
	notify2 := func() { notifyActiveView() }; c.After(1, func() { notify2() })
	notifyActiveView := func() { sig.Set(false); notifyActiveView() }; c.After(1, notifyActiveView)
}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := scanPagesRebuildGuardrails([]pagesGuardFile{{rel: tc.rel, src: []byte(tc.src)}})
			if err != nil {
				t.Fatalf("unexpected parse error: %v", err)
			}
			if len(res.violations) != tc.want {
				t.Fatalf("got %d violations, want %d: %v", len(res.violations), tc.want, res.violations)
			}
			if tc.wantSubstr != "" {
				for _, v := range res.violations {
					if !strings.Contains(v, tc.wantSubstr) {
						t.Fatalf("expected diagnostic containing %q, got: %s", tc.wantSubstr, v)
					}
				}
			}
		})
	}
	t.Run("rejects_unclassified_bus_publish", func(t *testing.T) {
		src := []byte(`package core; func bad(s, bus any) { s.Bus.Publish("engine.state", nil); s.Bus.Publish("rogue.ev", nil); bus.Publish("rogue2.ev", nil) }`)
		hits, total, err := scanCoreBusPublishClassification([]pagesGuardFile{{rel: "studio/internal/core/bad_bus.go", src: src}}, map[string]bool{"engine.state": true})
		if err != nil || total != 3 || len(hits) != 2 {
			t.Fatalf("got total=%d hits=%v err=%v, want total=3 and 2 violations", total, hits, err)
		}
	})
}
