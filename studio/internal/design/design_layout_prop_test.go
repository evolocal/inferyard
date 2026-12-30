package design

import (
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"pgregory.net/rapid"
)

func TestPropHostedDrawerHeaderAXStability(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		outerRev := ui.NewSignal(uint64(0))
		open := ui.NewSignal(false)
		headerKey := "hdr-v1"
		darkTheme := false
		themeCopy := *ui.LightTheme()
		themeSig := ui.NewSignal(&themeCopy)

		headerMounts := 0
		headerCleanups := 0

		tt := ui.NewTester(func() {
			OverlayHost()
			ui.Themed(themeSig.Get).Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				ui.DynamicOn(outerRev.Get, func(rev uint64) {
					ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
						DrawerFrame(open, DrawerFrameOptions{
							Key:       "prop-drawer",
							Label:     "Hosted Prop Drawer",
							Width:     420,
							HeaderKey: headerKey,
							Header: func(requestClose func()) {
								headerMounts++
								ui.OnCleanup(func() { headerCleanups++ })
								Button("Drawer Header Action", ButtonSecondary).OnClick(requestClose)
							},
						}, func(_ ui.Element) {
							ui.Text(fmt.Sprintf("body-rev-%d", rev))
						})
					})
				})
			})
		}, 900, 600)
		defer tt.Close()

		tt.Frame()
		open.Set(true)
		tt.Frame()
		if headerMounts != 1 || headerCleanups != 0 {
			rt.Fatalf("initial open: mounts=%d cleanups=%d, want 1, 0", headerMounts, headerCleanups)
		}
		if _, ok := tt.AccessByRole(ui.RoleButton, "Drawer Header Action"); !ok {
			rt.Fatal("expected Drawer Header Action in AX tree after initial open")
		}

		steps := rapid.IntRange(1, 16).Draw(rt, "steps")
		keyCounter := 1
		for step := 0; step < steps; step++ {
			action := rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("act_%d", step))
			prevMounts := headerMounts
			prevCleanups := headerCleanups

			switch action {
			case 0:
				outerRev.Update(func(n uint64) uint64 { return n + 1 })
				tt.Frame()
				if headerMounts != prevMounts || headerCleanups != prevCleanups {
					rt.Fatalf("body rebuild tore down header: mounts %d->%d cleanups %d->%d",
						prevMounts, headerMounts, prevCleanups, headerCleanups)
				}
			case 1:
				cloned := *themeSig.Peek()
				themeSig.Set(&cloned)
				outerRev.Update(func(n uint64) uint64 { return n + 1 })
				tt.Frame()
				if headerMounts != prevMounts || headerCleanups != prevCleanups {
					rt.Fatalf("equal-value distinct *ui.Theme pointer tore down header: mounts %d->%d cleanups %d->%d",
						prevMounts, headerMounts, prevCleanups, headerCleanups)
				}
			case 2:
				keyCounter++
				headerKey = fmt.Sprintf("hdr-v%d", keyCounter)
				outerRev.Update(func(n uint64) uint64 { return n + 1 })
				tt.Frame()
				if headerMounts != prevMounts+1 || headerCleanups != prevCleanups+1 {
					rt.Fatalf("HeaderKey change did not remount header once: mounts %d->%d cleanups %d->%d",
						prevMounts, headerMounts, prevCleanups, headerCleanups)
				}
			default:
				darkTheme = !darkTheme
				var nextTheme ui.Theme
				if darkTheme {
					nextTheme = *ui.DarkTheme()
				} else {
					nextTheme = *ui.LightTheme()
				}
				themeSig.Set(&nextTheme)
				outerRev.Update(func(n uint64) uint64 { return n + 1 })
				tt.Frame()
				if headerMounts != prevMounts+1 || headerCleanups != prevCleanups+1 {
					rt.Fatalf("theme value change did not remount header once: mounts %d->%d cleanups %d->%d",
						prevMounts, headerMounts, prevCleanups, headerCleanups)
				}
			}

			if _, ok := tt.AccessByRole(ui.RoleButton, "Drawer Header Action"); !ok {
				rt.Fatalf("step %d: Drawer Header Action missing from AX tree while drawer is open", step)
			}
		}

		open.Set(false)
		tt.Frame()
		tt.Advance(time.Second)
		tt.Frame()
		if headerCleanups != headerMounts {
			rt.Fatalf("after close: mounts=%d cleanups=%d (unbalanced cleanup)", headerMounts, headerCleanups)
		}
		if w := tt.OwnedWrites(); len(w) > 0 {
			rt.Fatalf("unexpected OwnedWrites: %v", w)
		}
	})
}

func TestPropOverlayHostSlotRefcountAndCloseStability(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		nOverlays := rapid.IntRange(1, 4).Draw(rt, "nOverlays")
		outerRev := ui.NewSignal(uint64(0))

		type overlayEntry struct {
			key      string
			isDrawer bool
			openSig  *ui.Signal[bool]
			mountedA *ui.Signal[bool]
			mountedB *ui.Signal[bool]
			draft    *ui.Signal[string]
		}
		entries := make([]overlayEntry, nOverlays)
		for i := range entries {
			entries[i] = overlayEntry{
				key:      fmt.Sprintf("ov-%d", i),
				isDrawer: rapid.Bool().Draw(rt, fmt.Sprintf("isDrawer_%d", i)),
				openSig:  ui.NewSignal(false),
				mountedA: ui.NewSignal(true),
				mountedB: ui.NewSignal(false),
				draft:    ui.NewSignal(""),
			}
		}

		var host *overlayHost
		renderEntry := func(e overlayEntry, rev uint64) {
			if e.isDrawer {
				DrawerFrame(e.openSig, DrawerFrameOptions{Key: e.key, Label: "Drawer " + e.key, Width: 360}, func(_ ui.Element) {
					ui.Text(fmt.Sprintf("%s-rev-%d", e.key, rev))
				})
				return
			}
			DialogFrame(e.openSig, DialogFrameOptions{Key: e.key, Label: "Dialog " + e.key, Width: 360}, func(_ ui.Element) {
				ui.Text(fmt.Sprintf("%s-rev-%d", e.key, rev))
			})
		}

		tt := ui.NewTester(func() {
			OverlayHost()
			host = overlayHostFor()
			ui.DynamicOn(outerRev.Get, func(rev uint64) {
				ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
					for _, e := range entries {
						e := e
						ui.Show(e.mountedA, func() { renderEntry(e, rev) })
						ui.Show(e.mountedB, func() { renderEntry(e, rev) })
					}
				})
			})
		}, 900, 600)
		defer tt.Close()

		tt.Frame()
		if host == nil || !host.active {
			rt.Fatal("overlay host did not activate")
		}

		lastSlot := make(map[string]*overlaySlot, nOverlays)

		checkInvariants := func(stage string) {
			slots := host.slots.Peek()
			if len(slots) != len(host.byKey) {
				rt.Fatalf("%s: len(host.slots)=%d != len(host.byKey)=%d", stage, len(slots), len(host.byKey))
			}
			seen := make(map[*overlaySlot]bool, len(slots))
			for _, s := range slots {
				if seen[s] {
					rt.Fatalf("%s: duplicate slot %+v in host.slots", stage, s.key)
				}
				seen[s] = true
			}
			for _, e := range entries {
				kind := overlayDialog
				if e.isDrawer {
					kind = overlayDrawer
				}
				sk := overlaySlotKey{kind: kind, key: e.key}
				wantRefs := 0
				if e.openSig.Peek() {
					if e.mountedA.Peek() {
						wantRefs++
					}
					if e.mountedB.Peek() {
						wantRefs++
					}
				}
				slot, exists := host.byKey[sk]
				if wantRefs == 0 {
					if exists {
						rt.Fatalf("%s: closed/unmounted overlay %q still present in host.byKey (refs=%d)", stage, e.key, slot.refs)
					}
					delete(lastSlot, e.key)
				} else {
					if !exists {
						rt.Fatalf("%s: open overlay %q missing from host.byKey (wantRefs=%d)", stage, e.key, wantRefs)
					}
					if slot.refs != wantRefs {
						rt.Fatalf("%s: overlay %q refs=%d, want %d", stage, e.key, slot.refs, wantRefs)
					}
					if prev, hadPrev := lastSlot[e.key]; hadPrev && prev != slot {
						rt.Fatalf("%s: overlay %q slot pointer replaced across rebuild/update", stage, e.key)
					}
					lastSlot[e.key] = slot
				}
			}
		}

		checkInvariants("init")
		steps := rapid.IntRange(4, 24).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			idx := rapid.IntRange(0, nOverlays-1).Draw(rt, fmt.Sprintf("idx_%d", step))
			op := rapid.IntRange(0, 5).Draw(rt, fmt.Sprintf("op_%d", step))
			e := entries[idx]

			switch op {
			case 0:
				e.openSig.Set(true)
				tt.Frame()
			case 1:
				e.openSig.Set(false)
				tt.Frame()
				outerRev.Update(func(n uint64) uint64 { return n + 1 })
				tt.Frame()
				if e.openSig.Peek() {
					rt.Fatalf("step %d: closed overlay %q re-opened after outer rebuild", step, e.key)
				}
			case 2:
				outerRev.Update(func(n uint64) uint64 { return n + 1 })
				tt.Frame()
			case 3:
				tt.Key(0, ui.KeyEscape)
				tt.Frame()
				closedBefore := make([]bool, nOverlays)
				for i := range entries {
					closedBefore[i] = !entries[i].openSig.Peek()
				}
				outerRev.Update(func(n uint64) uint64 { return n + 1 })
				tt.Frame()
				for i := range entries {
					if closedBefore[i] && entries[i].openSig.Peek() {
						rt.Fatalf("step %d: Escape-dismissed overlay %q re-opened after outer rebuild", step, entries[i].key)
					}
				}
			case 4:
				e.mountedA.Set(!e.mountedA.Peek())
				tt.Frame()
			default:
				e.mountedB.Set(!e.mountedB.Peek())
				tt.Frame()
			}
			checkInvariants(fmt.Sprintf("step_%d_op_%d", step, op))
		}

		for _, e := range entries {
			e.mountedA.Set(false)
			e.mountedB.Set(false)
		}
		tt.Frame()
		if len(host.byKey) != 0 || len(host.slots.Peek()) != 0 {
			rt.Fatalf("unmounting all callers leaked overlay slots: byKey=%d slots=%d", len(host.byKey), len(host.slots.Peek()))
		}
		if w := tt.OwnedWrites(); len(w) > 0 {
			rt.Fatalf("unexpected OwnedWrites: %v", w)
		}
	})
}
