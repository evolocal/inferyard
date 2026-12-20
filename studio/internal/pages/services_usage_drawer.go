package pages

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"inferyard/studio/internal/design"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

const serviceUsageDefaultAPIKey = "not-needed"

type serviceUsageDrawerState struct {
	open        bool
	external    bool
	baseURL     string
	model       string
	engine      string
	tab         string
	testing     bool
	testResult  *core.ServiceTestResult
	testSeq     uint64
	testProbeFn func(ctx context.Context, baseURL, model string) core.ServiceTestResult
}

func normalizeOpenAIBaseURL(endpoint string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(endpoint), "/")
	if trimmed == "" || strings.HasSuffix(trimmed, "/v1") {
		return trimmed
	}
	return trimmed + "/v1"
}

func (s *viewState) openServiceUsageDrawer(endpoint, model, engine string) {
	s.serviceUsage.open = true
	s.serviceUsage.external = false
	s.serviceUsage.baseURL = normalizeOpenAIBaseURL(endpoint)
	s.serviceUsage.model = strings.TrimSpace(model)
	s.serviceUsage.engine = strings.TrimSpace(engine)
	s.serviceUsage.tab = cmp.Or(s.serviceUsage.tab, "curl")
	s.serviceUsage.testing, s.serviceUsage.testResult = false, nil
	s.serviceUsage.testSeq++
}

func (s *viewState) openExternalServiceUsageDrawer(endpoint, model, engine string) {
	s.openServiceUsageDrawer(endpoint, model, engine)
	s.serviceUsage.external = true
}

func (s *viewState) serviceUsageDrawer() {
	drawer(&s.serviceUsage.open, drawerOptions{
		Title:    tr("common.usage_examples"),
		Subtitle: s.serviceUsage.engine,
		Width:    currentTheme().Space(140),
	}, func(_ ui.Element) {
		t, st := design.TokensOf(), &s.serviceUsage
		st.tab = cmp.Or(st.tab, "curl")
		drawerScrollScaffold("service-usage-scroll", func() {
			vStack(t.Space.Rel.Section, func() {
				sunkenColumn(t.Space.Inset.NestedY, t.Space.Inset.NestedX, t.Space.Rel.Tight, func() {
					s.usageCopyRow("base-url", tr("services.usage.base_url"), st.baseURL, "")
					cardDivider()
					s.usageCopyRow("model", tr("services.usage.model"), st.model, "")
					cardDivider()
					s.usageCopyRow("api-key", tr("services.usage.api_key"), serviceUsageDefaultAPIKey, tr("services.usage.api_key_hint"))
				}).Key("service-usage-credentials")
				vStack(t.Space.Rel.Tight, func() {
					hWrap(t.Space.Rel.Tight, func() {
						segmentedControl(tr("services.usage.snippet_label"), &st.tab, []design.NativeSelectOption[string]{
							{Value: "curl", Label: tr("services.usage.tab.curl")},
							{Value: "python", Label: tr("services.usage.tab.python")},
							{Value: "env", Label: tr("services.usage.tab.env")},
						})
						ui.Box().Style(style.Grow(1))
						cardGhostIconButton(remixicon.Copy, tr("services.usage.copy_code")).
							OnClick(func() { s.copyUsageText(buildUsageSnippet(st.tab, st.baseURL, st.model)) })
					})
					snippet := buildUsageSnippet(st.tab, st.baseURL, st.model)
					tabIdx := pick(st.tab == "python", 1, pick(st.tab == "env", 2, 0))
					design.TabPanel("usage-snippet", tabIdx, 0, func() {
						sunkenColumn(t.Space.Inset.NestedX, t.Space.Inset.NestedX, 0, func() {
							studioHorizontalOverlayScroll("usage-snippet-"+st.tab, horizontalOverlayOptions{
								SurfaceColor:     t.Color.Sunken,
								StickyHorizontal: true,
								ReserveBottomPad: true,
							}, func() {
								ui.Text(snippet).Style(style.Font("monospace"), style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary), style.NoWrap(true)).Selectable()
							})
						}).Style(style.MinHeight(260), sizeHeightTransition())
					})
				})
				cardDivider()
				s.usageConnectivitySection()
				if !st.external {
					cardDivider()
					s.usageMagpieSection()
				}
			})
		}, nil)
	})
}

func (s *viewState) usageCopyRow(key, label, value, hint string) {
	t := design.TokensOf()
	vStack(t.Space.Rel.Atomic, func() {
		hRow(t.Space.Rel.Tight, func() {
			vGrow(t.Space.Rel.Atomic, func() {
				ui.Text(label).Style(style.FontSize(t.Type.ShellLabel), style.TextColor(t.Color.FgTertiary), style.MinWidth(0), style.SingleLine(true))
				ui.Text(nonEmptyOrMissing(value)).Style(style.Font("monospace"), style.FontSize(t.Type.Body), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.MinWidth(0)).Selectable()
			})
			cardGhostIconButton(remixicon.Copy, tr("common.copy")).
				Label(tr("common.copy") + " " + label).Disabled(strings.TrimSpace(value) == "").
				OnClick(func() { s.copyUsageText(value) })
		})
		if hint != "" {
			prettyText(hint).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
		}
	}).Key("service-usage-row-" + key)
}

func (s *viewState) usageConnectivitySection() {
	t, st := design.TokensOf(), &s.serviceUsage
	ui.Column().Key("service-usage-test").Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Tight)).Children(func() {
		hRow(t.Space.Rel.Tight, func() {
			heading(tr("services.usage.test.title"), 3).Style(style.Grow(1), style.MinWidth(0))
			primaryActionButton(tr("services.usage.test.action"), st.testing).
				Disabled(st.testing || strings.TrimSpace(st.baseURL) == "").OnClick(func() {
				s.runServiceConnectivityTest()
				s.notify()
			})
		})
		vStack(t.Space.Rel.Atomic, func() {
			if !st.testing && st.testResult == nil {
				return
			}
			scale, headline := t.Color.Active, tr("services.usage.test.running")
			replyText, selectable, bold := "", false, false
			if !st.testing && st.testResult != nil {
				res := *st.testResult
				if res.OK {
					scale, bold = design.StateScale(design.StateSuccess), true
					headline = trf("services.usage.test.ok", "code", fmt.Sprintf("%d", res.StatusCode), "ms", fmt.Sprintf("%d", res.LatencyMs))
					replyText = strings.TrimSpace(res.Reply)
				} else {
					scale, selectable = design.StateScale(design.StateDanger), true
					headline = trf("services.usage.test.failed", "error", res.Error)
					if res.StatusCode > 0 {
						headline = trf("services.usage.test.failed_status", "code", fmt.Sprintf("%d", res.StatusCode), "ms", fmt.Sprintf("%d", res.LatencyMs), "error", res.Error)
					}
				}
			}
			ui.Column().Key(fmt.Sprintf("service-usage-probe-box-%d", st.testSeq)).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				hRow(t.Space.Rel.Tight, func() {
					if st.testing {
						design.DotLoader(dots.PatternRadar, 14, scale.Solid, "")
					} else {
						ui.Box().Style(style.Width(8), style.Height(8), style.Radius(t.Radius.Full), style.NoShrink(true), style.Background(scale.Solid)).Role(ui.RoleNone)
					}
					txtAttrs := []style.Attr{style.Pretty(true), style.FontSize(t.Type.Caption), style.TextColor(scale.Fg), style.Grow(1), style.MinWidth(0)}
					if hasDigit(headline) {
						txtAttrs = append(txtAttrs, style.FontFeatures("tnum"))
					}
					if bold {
						txtAttrs = append(txtAttrs, style.FontWeight(style.Bold))
					}
					txt := ui.Text(headline).Key("service-usage-probe-status").Style(txtAttrs...).Role(ui.RoleStatus)
					if selectable {
						txt.Selectable()
					}
				})
				if replyText != "" {
					ui.Text(trf("services.usage.test.reply", "reply", replyText)).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary), style.MinWidth(0)).Selectable()
				}
			})
		}).Key("service-usage-probe-wrap").Style(style.MinHeight(32), sizeHeightTransition())
	})
}

func (s *viewState) runServiceConnectivityTest() {
	st := &s.serviceUsage
	if st.testing || strings.TrimSpace(st.baseURL) == "" {
		return
	}
	st.testing, st.testResult = true, nil
	st.testSeq++
	seq, baseURL, model := st.testSeq, st.baseURL, st.model
	probe := st.testProbeFn
	if probe == nil {
		probe = core.TestServiceEndpoint
		if s.service != nil {
			probe = s.service.TestServiceEndpoint
		}
	}
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		res := probe(ctx, baseURL, model)
		if ctx.Err() != nil {
			return
		}
		s.runOnUI(func() {
			if s.serviceUsage.testSeq == seq {
				s.serviceUsage.testing = false
				cp := res
				s.serviceUsage.testResult = &cp
			}
		})
	}()
}

func (s *viewState) copyUsageText(text string) {
	s.copyToClipboardKeys(text, "services.usage.toast.copied", "services.usage.toast.copy_failed")
}

func shellSingleQuote(raw string) string { return "'" + strings.ReplaceAll(raw, "'", `'\''`) + "'" }

func marshalJSONNoEscape(v any, indent string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if indent != "" {
		enc.SetIndent("", indent)
	}
	if enc.Encode(v) != nil {
		return `""`
	}
	return strings.TrimRight(buf.String(), "\n")
}

func buildUsageSnippet(tab, baseURL, model string) string {
	baseURL = cmp.Or(strings.TrimSpace(baseURL), "http://127.0.0.1:8080/v1")
	model = cmp.Or(strings.TrimSpace(model), "local-model")
	switch tab {
	case "python":
		return fmt.Sprintf("from openai import OpenAI\n\nclient = OpenAI(\n    base_url=%s,\n    api_key=%s,\n)\n\nresp = client.chat.completions.create(\n    model=%s,\n    messages=[{\"role\": \"user\", \"content\": \"Hello!\"}],\n)\nprint(resp.choices[0].message.content)",
			marshalJSONNoEscape(baseURL, ""), marshalJSONNoEscape(serviceUsageDefaultAPIKey, ""), marshalJSONNoEscape(model, ""))
	case "env":
		return fmt.Sprintf("export OPENAI_BASE_URL=%s\nexport OPENAI_API_KEY=%s\nexport OPENAI_MODEL=%s",
			shellSingleQuote(baseURL), shellSingleQuote(serviceUsageDefaultAPIKey), shellSingleQuote(model))
	default:
		body := marshalJSONNoEscape(struct {
			Model    string              `json:"model"`
			Messages []map[string]string `json:"messages"`
		}{Model: model, Messages: []map[string]string{{"role": "user", "content": "Hello!"}}}, "  ")
		return fmt.Sprintf("curl %s \\\n  -H \"Content-Type: application/json\" \\\n  -H %s \\\n  -d %s",
			shellSingleQuote(baseURL+"/chat/completions"), shellSingleQuote("Authorization: Bearer "+serviceUsageDefaultAPIKey), shellSingleQuote(body))
	}
}
