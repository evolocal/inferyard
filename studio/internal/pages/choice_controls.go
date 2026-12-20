package pages

import (
	"inferyard/studio/internal/design"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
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

func studioCheckbox(checked *bool, label string) ui.Element {
	return design.Checkbox(bindSignal(checked, true), label)
}

func studioSwitch(on *bool, label string, opts ...design.SwitchOptions) ui.Element {
	return design.Switch(bindSignal(on, true), label, opts...)
}

func labeledCheckboxRow(label, description string, checked *bool) ui.Element {
	return labeledCheckboxRowDisabled(label, description, label, "", checked, false)
}

func labeledCheckboxRowDisabled(label, description, checkboxLabel, disabledReason string, checked *bool, disabled bool) ui.Element {
	t := design.TokensOf()
	sig := bindSignal(checked, true)
	row := ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic))
	row.Children(func() {
		cb := design.Checkbox(sig, label).Disabled(disabled)
		if checkboxLabel != "" && checkboxLabel != label {
			cb.Label(checkboxLabel)
		}
		if description != "" {
			desc := prettyText(description).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary), style.PaddingStart(t.Space.Scale.S6))
			if !disabled && checked != nil {
				desc.OnClick(func() {
					sig.Set(!sig.Peek())
				})
			}
		}
	})
	if disabled && disabledReason != "" {
		design.Tooltip(row, disabledReason)
	}
	return row
}

func labeledSwitchRowKeyed(key, label, description, switchLabel string, on *bool) ui.Element {
	return labeledSwitchRowDisabledKeyed(key, label, description, switchLabel, "", on, false)
}

func labeledSwitchRowDisabled(label, description, switchLabel, disabledReason string, on *bool, disabled bool) ui.Element {
	return labeledSwitchRowDisabledKeyed("", label, description, switchLabel, disabledReason, on, disabled)
}

func labeledSwitchRowDisabledKeyed(key, label, description, switchLabel, disabledReason string, on *bool, disabled bool) ui.Element {
	t := design.TokensOf()
	sig := bindSignal(on, true)
	row := ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Section))
	row.Children(func() {
		labelCol := ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic))
		if !disabled && on != nil {
			labelCol.OnClick(func() {
				sig.Set(!sig.Peek())
			})
		}
		titleColor := t.Color.FgPrimary
		if disabled {
			titleColor = t.Color.FgTertiary
		}
		labelCol.Children(func() {
			ui.Text(label).Style(style.FontSize(t.Type.Body), style.TextColor(titleColor), style.Pretty(true))
			if description != "" {
				prettyText(description).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
			}
		})
		design.Switch(sig, switchLabel, design.SwitchOptions{HideLabel: true, Key: key}).Disabled(disabled)
	})
	if disabled && disabledReason != "" {
		design.Tooltip(row, disabledReason)
	}
	return row
}

func studioSelectItemRow(label string, active, disabled bool) {
	studioSelectItemRowEl(label, active, disabled)
}

func studioSelectItemRowEl(label string, active, disabled bool) ui.Element {
	txt, _ := studioSelectItemRowFaded(label, active, disabled)
	return txt
}

func studioSelectItemRowFaded(label string, active, disabled bool) (ui.Element, bool) {
	t := design.TokensOf()
	fg := t.Color.FgPrimary
	if disabled {
		fg = t.Color.FgTertiary
	}
	weight := pick(active, 500, 400)
	var txt ui.Element
	var overflowed bool
	ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
		txt, overflowed = fadedMenuText(label, t.Type.Body, weight, fg)
		ui.Box().Style(style.Width(14), style.Height(14), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
			if active {
				design.Icon(remixicon.Check).Style(style.Width(14), style.Height(14), style.TextColor(t.Color.Accent)).Role(ui.RoleNone)
			}
		})
	})
	return txt, overflowed
}

func studioSelectNoMatch(query string, total int) {
	t := design.TokensOf()
	msg := tr("common.select.empty")
	if total > 0 && strings.TrimSpace(query) != "" {
		msg = trf("common.select.no_match", "query", strings.TrimSpace(query))
	}
	ui.Box().Style(style.Width(style.Fill), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX)).Children(func() {
		prettyText(msg).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
	})
}

type studioSelectFieldSpec[T comparable] struct {
	Key         string
	Name        string
	Description string
	Selected    *T
	Options     []design.NativeSelectOption[T]
	StableHint  bool
}

func studioSelectField[T comparable](spec studioSelectFieldSpec[T]) {
	rich := make([]richSelectOption[T], len(spec.Options))
	for i, opt := range spec.Options {
		rich[i] = richSelectOption[T]{Value: opt.Value, Label: opt.Label, Disabled: opt.Disabled}
	}
	renderControl := func() {
		renderStudioSelect(studioSelectSpec[T]{
			Key: spec.Key, Name: spec.Name, Selected: spec.Selected, Options: rich, MinPopupW: 220,
		})
	}
	if spec.StableHint {
		t := design.TokensOf()
		var msgEl ui.Element
		f := ui.Field(spec.Name, func() {
			ui.Column().Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				renderControl()
				msgEl = stableFieldMessageSlot(spec.Description, "")
			})
		})
		if spec.Description != "" && msgEl.Valid() {
			f.DescribedBy(msgEl)
		}
		return
	}
	f := ui.Field(spec.Name, renderControl)
	if spec.Description != "" {
		f.Description(spec.Description)
	}
}

func richSelectField[T comparable](key, name, description string, selected *T, options []richSelectOption[T]) {
	t := design.TokensOf()
	var msgEl ui.Element
	f := ui.Field(name, func() {
		ui.Column().Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			renderStudioSelect(studioSelectSpec[T]{
				Key: key, Name: name, Selected: selected, Options: options, MinPopupW: 240, Rich: true,
			})
			msgEl = stableFieldMessageSlot(description, "")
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

func (s *viewState) engineSelectField(key, name, description string, selected *string, options []design.NativeSelectOption[string]) {
	t := design.TokensOf()
	rich := make([]richSelectOption[string], len(options))
	for i, opt := range options {
		opt := opt
		item := richSelectOption[string]{Value: opt.Value, Label: opt.Label, Display: opt.Label, Disabled: opt.Disabled}
		if strings.TrimSpace(opt.Value) != "" {
			hint, backend := s.engineIconHint(opt.Value), s.engineComputeBackendByName(opt.Value)
			item.Leading = func() {
				ui.Box().Style(style.Width(16), style.Height(16), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
					renderBrandEngineIcon(hint, 15, t.Color.FgPrimary)
				})
			}
			if core.ComputeBackendLabel(backend) != "" {
				item.Display = stripComputeBackendPrefix(opt.Label, backend)
				item.Trailing = func() { computeBackendBadgeCompact(backend) }
			}
		}
		rich[i] = item
	}
	richSelectField(key, name, description, selected, rich)
}

func (s *viewState) modelSelectField(key, name, description string, selected *string, options []design.NativeSelectOption[string]) {
	rich := make([]richSelectOption[string], len(options))
	for i, opt := range options {
		opt := opt
		item := richSelectOption[string]{Value: opt.Value, Label: opt.Label, Display: opt.Label, Disabled: opt.Disabled}
		if strings.TrimSpace(opt.Value) != "" {
			hint := strings.TrimSpace(s.modelIconHint(opt.Value) + " " + opt.Label)
			item.Leading = func() {
				ui.Box().Style(style.Width(16), style.Height(16), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
					renderBrandModelIcon(hint, 15)
				})
			}
		}
		rich[i] = item
	}
	richSelectField(key, name, description, selected, rich)
}

func keyValueRowWithIcon(label, value string, mono bool, icon func()) {
	t := design.TokensOf()
	row := ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Section), style.Padding(t.Space.Inset.ControlY, 0))
	labelW := kvLabelWidthFor(containerWidth(row, 0))
	row.Children(func() {
		lblEl := ui.Text(label).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary), style.Width(labelW), style.NoShrink(true), style.SingleLine(true))
		design.TooltipIfTruncated(lblEl, label, label, t.Type.Caption, false)
		ui.Row().Style(style.Grow(1), style.MinWidth(140), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
			if icon != nil {
				ui.Box().Style(style.Width(16), style.Height(16), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(icon)
			}
			attrs := []style.Attr{style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0)}
			if mono {
				attrs = append(attrs, style.FontFeatures("tnum"))
			}
			ui.Text(value).Style(attrs...).Selectable()
		})
	})
}

func segmentedControlNoClamp[T comparable](key, name string, selected *T, options []design.NativeSelectOption[T]) ui.Element {
	if len(options) == 0 {
		return ui.Element{}
	}
	t := design.TokensOf()
	selSig := bindSignal(selected, true)
	trackRadius, trackPad := t.Radius.Floating, t.Space.Inset.ControlY
	itemRadius := design.ConcentricRadius(trackRadius, trackPad)
	segHeight := max(float32(20), t.Control.MD-trackPad*2-2)
	stripKey := "segnc-" + key + "-" + name
	var stateHost, activeEl ui.Element
	curVal := selSig.Peek()
	trackBorder := style.Transparent
	if currentPreferences().HighContrast {
		trackBorder = t.Color.BorderStrong
	}
	stripHost := horizontalFadeStrip(stripKey, fadeStripOptions{MaxWidthPercent: 100, ShowArrows: true}, func() {
		stateHost = ui.Box().Style(style.NoShrink(true))
		if key != "" {
			stateHost.Key(key)
		}
		stateHost.Children(func() {
			ui.RadioGroup(func() {
				for _, option := range options {
					item := ui.RadioBase(selSig, option.Value)
					active := curVal == option.Value
					styleSegmentedItem(item, option.Label, active, option.Disabled, segHeight, itemRadius)
					if active {
						activeEl = item
					}
				}
			}).Style(style.Direction(style.Horizontal), style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic), style.MinHeight(t.Control.MD), style.Padding(trackPad), style.Radius(trackRadius), style.Background(t.Color.Sunken), style.BorderWidth(1), style.BorderColor(trackBorder)).Label(name)
		})
	})
	ensureSelectedVisible(stripHost, stateHost, activeEl, "segnc-last", curVal)
	return stripHost
}

func contextSpeedTierField(selected *int, maxContext *int64) {
	limit := int64(0)
	if maxContext != nil && *maxContext > 0 {
		limit = *maxContext
	}
	opts := []design.NativeSelectOption[int]{
		{Value: inferyard.ContextSpeed64K, Label: "64K", Disabled: limit > 0 && int64(inferyard.ContextSpeed64K) > limit},
		{Value: inferyard.ContextSpeed128K, Label: "128K", Disabled: limit > 0 && int64(inferyard.ContextSpeed128K) > limit},
		{Value: inferyard.ContextSpeed256K, Label: "256K", Disabled: limit > 0 && int64(inferyard.ContextSpeed256K) > limit},
	}
	desc := ""
	if limit > 0 && int64(inferyard.ContextSpeed256K) > limit {
		desc = trf("models.serve.drawer.context_limit", "limit", formatContextTokens(limit))
	}
	segmentedFieldStableHint(tr("speed.select.context_tier"), desc, selected, opts)
}

func multiSelectFilterToolbar(key, label string, query *string, total int, allSelected, noneSelected bool, onSelectAll, onClear func()) {
	if total <= 1 {
		return
	}
	t := design.TokensOf()
	ui.Row().Key(key).Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic), style.PaddingTop(t.Space.Inset.ControlY), style.PaddingX(t.Space.Inset.NestedY)).Children(func() {
		if total >= selectSearchThreshold && query != nil {
			ph := tr("common.select.search_placeholder")
			studioTextBox(query, design.TextBoxOptions{LeadingIcon: remixicon.Search(), Placeholder: ph}).
				Style(style.Grow(1), style.MinWidth(140)).Label(label + " · " + ph)
		} else {
			ui.Box().Style(style.Grow(1))
		}
		if onSelectAll != nil {
			inlineButton(design.ButtonGhost, tr("common.select_all")).Disabled(allSelected).OnClick(onSelectAll)
		}
		if onClear != nil {
			inlineButton(design.ButtonGhost, tr("common.clear_selection")).Disabled(noneSelected).OnClick(onClear)
		}
	})
}
