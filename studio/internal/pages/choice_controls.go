package pages

import (
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
)

const selectSearchThreshold = 6

type selectSearchState struct {
	query string
}

type richSelectOption[T comparable] struct {
	Value    T
	Label    string
	Display  string
	Disabled bool
	Leading  func()
	Trailing func()
}

func selectQueryMatches(query string, fields ...string) bool {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return true
	}
	for _, f := range fields {
		if strings.Contains(strings.ToLower(f), q) {
			return true
		}
	}
	return false
}

func labeledCheckboxRow(c *ui.Context, label, description string, checked *bool) ui.Element {
	return labeledCheckboxRowDisabled(c, label, description, label, "", checked, false)
}

func labeledCheckboxRowDisabled(c *ui.Context, label, description, checkboxLabel, disabledReason string, checked *bool, disabled bool) ui.Element {
	t := tokens(c)
	row := ui.Column(c).FillWidth().MinWidth(0).Gap(t.Space.Rel.Atomic)
	row.Children(func() {
		cb := components.Checkbox(c, checked, label).Disabled(disabled)
		if checkboxLabel != "" && checkboxLabel != label {
			cb.Label(checkboxLabel)
		}
		if description != "" {
			desc := prettyText(c, description).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary).
				Padding(0, 0, 0, t.Space.Scale.S6)
			if !disabled && checked != nil && desc.Clicked() {
				*checked = !*checked
			}
		}
	})
	if disabled && disabledReason != "" {
		studioTooltip(c, row, disabledReason)
	}
	return row
}

func labeledSwitchRowDisabled(c *ui.Context, label, description, switchLabel, disabledReason string, on *bool, disabled bool) ui.Element {
	t := tokens(c)
	row := ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(t.Space.Rel.Section)
	row.Children(func() {
		labelCol := ui.Column(c).Grow(1).MinWidth(0).Gap(t.Space.Rel.Atomic)
		if !disabled && on != nil && labelCol.Clicked() {
			*on = !*on
		}
		titleColor := t.Color.FgPrimary
		if disabled {
			titleColor = t.Color.FgTertiary
		}
		labelCol.Children(func() {
			ui.Text(c, label).FontSize(t.Type.Body).TextColor(titleColor).Pretty()
			if description != "" {
				prettyText(c, description).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
			}
		})
		components.Switch(c, on, switchLabel, components.SwitchOptions{HideLabel: true}).Disabled(disabled)
	})
	if disabled && disabledReason != "" {
		studioTooltip(c, row, disabledReason)
	}
	return row
}

func studioSelectItemRow(c *ui.Context, label string, active, disabled bool) {
	studioSelectItemRowEl(c, label, active, disabled)
}

func studioSelectItemRowEl(c *ui.Context, label string, active, disabled bool) ui.Element {
	txt, _ := studioSelectItemRowFaded(c, label, active, disabled)
	return txt
}

func studioSelectItemRowFaded(c *ui.Context, label string, active, disabled bool) (ui.Element, bool) {
	t := tokens(c)
	fg := t.Color.FgPrimary
	if disabled {
		fg = t.Color.FgTertiary
	}
	weight := pick(active, 500, 400)
	var txt ui.Element
	var overflowed bool
	ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
		txt, overflowed = fadedMenuText(c, label, t.Type.Body, weight, fg)
		ui.Box(c).Size(14, 14).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
			if active {
				components.Icon(c, remixicon.Check).Size(14, 14).TextColor(t.Color.Accent).Role(ui.RoleNone)
			}
		})
	})
	return txt, overflowed
}

func studioSelectNoMatch(c *ui.Context, query string, total int) {
	t := tokens(c)
	msg := tr(c, "common.select.empty")
	if total > 0 && strings.TrimSpace(query) != "" {
		msg = trf(c, "common.select.no_match", "query", strings.TrimSpace(query))
	}
	ui.Box(c).FillWidth().Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX).Children(func() {
		prettyText(c, msg).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
	})
}

type studioSelectFieldSpec[T comparable] struct {
	Key         string
	Name        string
	Description string
	Selected    *T
	Options     []components.NativeSelectOption[T]
	StableHint  bool
}

func studioSelectField[T comparable](c *ui.Context, spec studioSelectFieldSpec[T]) {
	rich := make([]richSelectOption[T], len(spec.Options))
	for i, opt := range spec.Options {
		rich[i] = richSelectOption[T]{Value: opt.Value, Label: opt.Label, Disabled: opt.Disabled}
	}
	renderControl := func() {
		renderStudioSelect(c, studioSelectSpec[T]{
			Key: spec.Key, Name: spec.Name, Selected: spec.Selected, Options: rich, MinPopupW: 220,
		})
	}
	if spec.StableHint {
		t := tokens(c)
		var msgEl ui.Element
		f := ui.Field(c, spec.Name, func() {
			ui.Column(c).FillWidth().Gap(t.Space.Rel.Atomic).Children(func() {
				renderControl()
				msgEl = stableFieldMessageSlot(c, spec.Description, "")
			})
		})
		if spec.Description != "" && msgEl.Valid() {
			f.DescribedBy(msgEl)
		}
		return
	}
	f := ui.Field(c, spec.Name, renderControl)
	if spec.Description != "" {
		f.Description(spec.Description)
	}
}

func richSelectField[T comparable](c *ui.Context, key, name, description string, selected *T, options []richSelectOption[T]) {
	t := tokens(c)
	var msgEl ui.Element
	f := ui.Field(c, name, func() {
		ui.Column(c).FillWidth().Gap(t.Space.Rel.Atomic).Children(func() {
			renderStudioSelect(c, studioSelectSpec[T]{
				Key: key, Name: name, Selected: selected, Options: options, MinPopupW: 240, Rich: true,
			})
			msgEl = stableFieldMessageSlot(c, description, "")
		})
	})
	if description != "" && msgEl.Valid() {
		f.DescribedBy(msgEl)
	}
}

func stripComputeBackendPrefix(label, backend string) string {
	badgeLabel := core.ComputeBackendLabel(backend)
	if badgeLabel == "" {
		return label
	}
	return strings.TrimPrefix(label, "["+badgeLabel+"] ")
}

func (s *viewState) engineSelectField(c *ui.Context, key, name, description string, selected *string, options []components.NativeSelectOption[string]) {
	t := tokens(c)
	rich := make([]richSelectOption[string], len(options))
	for i, opt := range options {
		opt := opt
		item := richSelectOption[string]{Value: opt.Value, Label: opt.Label, Display: opt.Label, Disabled: opt.Disabled}
		if strings.TrimSpace(opt.Value) != "" {
			hint, backend := s.engineIconHint(opt.Value), s.engineComputeBackendByName(opt.Value)
			item.Leading = func() {
				ui.Box(c).Size(16, 16).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
					renderBrandEngineIcon(c, hint, 15, t.Color.FgPrimary)
				})
			}
			if core.ComputeBackendLabel(backend) != "" {
				item.Display = stripComputeBackendPrefix(opt.Label, backend)
				item.Trailing = func() { computeBackendBadgeCompact(c, backend) }
			}
		}
		rich[i] = item
	}
	richSelectField(c, key, name, description, selected, rich)
}

func (s *viewState) modelSelectField(c *ui.Context, key, name, description string, selected *string, options []components.NativeSelectOption[string]) {
	rich := make([]richSelectOption[string], len(options))
	for i, opt := range options {
		opt := opt
		item := richSelectOption[string]{Value: opt.Value, Label: opt.Label, Display: opt.Label, Disabled: opt.Disabled}
		if strings.TrimSpace(opt.Value) != "" {
			hint := strings.TrimSpace(s.modelIconHint(opt.Value) + " " + opt.Label)
			item.Leading = func() {
				ui.Box(c).Size(16, 16).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
					renderBrandModelIcon(c, hint, 15)
				})
			}
		}
		rich[i] = item
	}
	richSelectField(c, key, name, description, selected, rich)
}

func keyValueRowWithIcon(c *ui.Context, label, value string, mono bool, icon func()) {
	t := tokens(c)
	row := ui.Row(c).FillWidth().MinWidth(0).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Section).Padding(t.Space.Inset.ControlY, 0)
	labelW := kvLabelWidthFor(c, containerWidth(c, row, 0))
	row.Children(func() {
		lblEl := ui.Text(c, label).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary).Width(labelW).Shrink(0).SingleLine()
		studioTooltipIfTruncated(c, lblEl, label, label, t.Type.Caption, false)
		ui.Row(c).Grow(1).MinWidth(140).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
			if icon != nil {
				ui.Box(c).Size(16, 16).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(icon)
			}
			text := ui.Text(c, value).FontSize(t.Type.Body).TextColor(t.Color.FgPrimary).Grow(1).MinWidth(0).Selectable()
			if mono {
				text.FontFeatures("tnum")
			}
		})
	})
}

func segmentedControlNoClamp[T comparable](c *ui.Context, key, name string, selected *T, options []components.NativeSelectOption[T]) ui.Element {
	if len(options) == 0 {
		return ui.Element{}
	}
	t := tokens(c)
	trackRadius, trackPad := t.Radius.Floating, t.Space.Inset.ControlY
	itemRadius := concentricRadius(trackRadius, trackPad)
	segHeight := max(float32(20), t.Control.MD-trackPad*2-2)
	stripKey := "segnc-" + key + "-" + name
	var stateHost, activeEl ui.Element
	stripHost := horizontalFadeStrip(c, stripKey, fadeStripOptions{MaxWidthPercent: 100, ShowArrows: true}, func() {
		ctx := c
		if key != "" {
			ctx = c.Key(key)
		}
		stateHost = ui.Box(ctx).Shrink(0)
		stateHost.Children(func() {
			ui.RadioGroup(c, func() {
				for _, option := range options {
					item := ui.RadioBase(c, selected, option.Value)
					active := *selected == option.Value
					styleSegmentedItem(c, item, option.Label, active, option.Disabled, segHeight, itemRadius)
					if active {
						activeEl = item
					}
				}
			}).Row().Shrink(0).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).
				MinHeight(t.Control.MD).Padding(trackPad).Radius(trackRadius).
				Background(t.Color.Sunken).Border(1, t.Color.BorderSubtle).Label(name)
		})
	})
	ensureSelectedVisible(c, stripHost, stateHost, activeEl, "segnc-last", *selected)
	return stripHost
}

func contextSpeedTierField(c *ui.Context, selected *int, maxContext *int64) {
	limit := int64(0)
	if maxContext != nil && *maxContext > 0 {
		limit = *maxContext
	}
	opts := []components.NativeSelectOption[int]{
		{Value: inferyard.ContextSpeed64K, Label: "64K", Disabled: limit > 0 && int64(inferyard.ContextSpeed64K) > limit},
		{Value: inferyard.ContextSpeed128K, Label: "128K", Disabled: limit > 0 && int64(inferyard.ContextSpeed128K) > limit},
		{Value: inferyard.ContextSpeed256K, Label: "256K", Disabled: limit > 0 && int64(inferyard.ContextSpeed256K) > limit},
	}
	desc := ""
	if limit > 0 && int64(inferyard.ContextSpeed256K) > limit {
		desc = trf(c, "models.serve.drawer.context_limit", "limit", formatContextTokens(limit))
	}
	segmentedFieldStableHint(c, tr(c, "speed.select.context_tier"), desc, selected, opts)
}

func multiSelectFilterToolbar(c *ui.Context, key, label string, query *string, total int, allSelected, noneSelected bool, onSelectAll, onClear func()) {
	if total <= 1 {
		return
	}
	t := tokens(c)
	ui.Row(c.Key(key)).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).
		Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY, 0, t.Space.Inset.NestedY).Children(func() {
		if total >= selectSearchThreshold && query != nil {
			ph := tr(c, "common.select.search_placeholder")
			studioTextBox(c.Key(key+"-q"), query, components.TextBoxOptions{LeadingIcon: remixicon.Search()}).
				Grow(1).MinWidth(140).Placeholder(ph).Label(label + " · " + ph)
		} else {
			ui.Box(c).Grow(1)
		}
		if onSelectAll != nil && inlineButton(c, components.ButtonGhost, tr(c, "common.select_all")).Disabled(allSelected).Clicked() {
			onSelectAll()
		}
		if onClear != nil && inlineButton(c, components.ButtonGhost, tr(c, "common.clear_selection")).Disabled(noneSelected).Clicked() {
			onClear()
		}
	})
}
