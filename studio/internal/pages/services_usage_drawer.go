package pages

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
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

func (s *viewState) serviceUsageDrawer(c *ui.Context) {
	drawer(c, &s.serviceUsage.open, drawerOptions{Title: tr(c, "common.usage_examples"), Width: c.Theme().Space(140)}, func(_ ui.Element) {
		t, st := tokens(c), &s.serviceUsage
		st.tab = cmp.Or(st.tab, "curl")
		drawerScrollScaffold(c, "service-usage-scroll", func() {
			s.usageCopyRow(c, "base-url", tr(c, "services.usage.base_url"), st.baseURL, "")
			s.usageCopyRow(c, "model", tr(c, "services.usage.model"), st.model, "")
			s.usageCopyRow(c, "api-key", tr(c, "services.usage.api_key"), serviceUsageDefaultAPIKey, tr(c, "services.usage.api_key_hint"))
			vStack(c, t.Space.Rel.Tight, func() {
				hWrap(c, t.Space.Rel.Tight, func() {
					segmentedControl(c, tr(c, "services.usage.snippet_label"), &st.tab, []components.NativeSelectOption[string]{
						{Value: "curl", Label: tr(c, "services.usage.tab.curl")},
						{Value: "python", Label: tr(c, "services.usage.tab.python")},
						{Value: "env", Label: tr(c, "services.usage.tab.env")},
					})
					ui.Box(c).Grow(1)
					outlineIconButton(c, remixicon.Copy, tr(c, "services.usage.copy_code")).
						OnClick(func() { s.copyUsageText(c, buildUsageSnippet(st.tab, st.baseURL, st.model)) })
				})
				snippet := buildUsageSnippet(st.tab, st.baseURL, st.model)
				tabIdx := pick(st.tab == "python", 1, pick(st.tab == "env", 2, 0))
				tabPanel(c, "usage-snippet", tabIdx, 0, func() {
					sunkenColumn(c, t.Space.Inset.NestedX, t.Space.Inset.NestedX, 0, func() {
						studioHorizontalOverlayScroll(c, "usage-snippet-"+st.tab, horizontalOverlayOptions{
							SurfaceColor:     t.Color.Sunken,
							StickyHorizontal: true,
							ReserveBottomPad: true,
						}, func() {
							ui.Text(c, snippet).Font("monospace").FontSize(t.Type.Caption).TextColor(t.Color.FgPrimary).NoWrap().Selectable()
						})
					}).MinHeight(260).Transition(sizeHeightTransition(c))
				})
			})
			s.usageConnectivitySection(c)
			if !st.external {
				s.usageMagpieSection(c)
			}
		}, nil)
	})
}

func (s *viewState) usageCopyRow(c *ui.Context, key, label, value, hint string) {
	t := tokens(c)
	sunkenColumn(c.Key("usage-row-"+key), t.Space.Inset.NestedY, t.Space.Inset.NestedX, t.Space.Rel.Atomic, func() {
		hRow(c, t.Space.Rel.Tight, func() {
			vGrow(c, t.Space.Rel.Atomic, func() {
				ui.Text(c, label).FontSize(t.Type.ShellLabel).TextColor(t.Color.FgSecondary).MinWidth(0).SingleLine()
				ui.Text(c, nonEmptyOrMissing(c, value)).FontSize(t.Type.Body).FontFeatures("tnum").TextColor(t.Color.FgPrimary).MinWidth(0).Selectable()
			})
			outlineIconButton(c, remixicon.Copy, tr(c, "common.copy")).
				Label(tr(c, "common.copy") + " " + label).Disabled(strings.TrimSpace(value) == "").
				OnClick(func() { s.copyUsageText(c, value) })
		})
		if hint != "" {
			prettyText(c, hint).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
		}
	})
}

func (s *viewState) usageConnectivitySection(c *ui.Context) {
	t, st := tokens(c), &s.serviceUsage
	applyMaterial(c, ui.Column(c.Key("service-usage-test")).FillWidth().Gap(t.Space.Rel.Tight).Padding(t.Space.Inset.NestedX), materialInset).Children(func() {
		hRow(c, t.Space.Rel.Tight, func() {
			balancedText(c, tr(c, "services.usage.test.title")).Bold().FontSize(t.Type.Section).Grow(1).MinWidth(0)
			primaryActionButton(c, tr(c, "services.usage.test.action"), st.testing).
				Disabled(st.testing || strings.TrimSpace(st.baseURL) == "").OnClick(s.runServiceConnectivityTest)
		})
		vStack(c.Key("service-usage-test-result"), t.Space.Rel.Atomic, func() {
			if !st.testing && st.testResult == nil {
				return
			}
			scale, pat, headline := t.Color.Active, dots.PatternRadar, tr(c, "services.usage.test.running")
			replyText, selectable, bold := "", false, false
			if !st.testing && st.testResult != nil {
				res := *st.testResult
				if res.OK {
					scale, pat, bold = stateScale(c, stateSuccess), dots.PatternCheck, true
					headline = trf(c, "services.usage.test.ok", "code", fmt.Sprintf("%d", res.StatusCode), "ms", fmt.Sprintf("%d", res.LatencyMs))
					replyText = strings.TrimSpace(res.Reply)
				} else {
					scale, pat, selectable = stateScale(c, stateDanger), dots.PatternCross, true
					headline = trf(c, "services.usage.test.failed", "error", res.Error)
					if res.StatusCode > 0 {
						headline = trf(c, "services.usage.test.failed_status", "code", fmt.Sprintf("%d", res.StatusCode), "ms", fmt.Sprintf("%d", res.LatencyMs), "error", res.Error)
					}
				}
			}
			ui.Column(c.Key(fmt.Sprintf("service-usage-probe-box-%d", st.testSeq))).FillWidth().Gap(t.Space.Rel.Atomic).
				Padding(t.Space.Inset.NestedY).Radius(t.Radius.Control).Background(scale.SubtleBg).Border(1, scale.Border).Children(func() {
				hRow(c, t.Space.Rel.Tight, func() {
					dotStatusMorph(c, fmt.Sprintf("service-usage-probe-dots-%d", st.testSeq), pat, 18, scale.Fg, "")
					txt := ui.Text(c.Key("service-usage-probe-status"), headline).Pretty().Role(ui.RoleStatus).FontSize(t.Type.Caption).TextColor(scale.Fg).Grow(1).MinWidth(0)
					if hasDigit(headline) {
						txt.FontFeatures("tnum")
					}
					if bold {
						txt.Bold()
					}
					if selectable {
						txt.Selectable()
					}
				})
				if replyText != "" {
					ui.Text(c, trf(c, "services.usage.test.reply", "reply", replyText)).FontSize(t.Type.Caption).TextColor(t.Color.FgPrimary).Selectable()
				}
			})
		}).MinHeight(64).Transition(sizeHeightTransition(c))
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

func (s *viewState) copyUsageText(c *ui.Context, text string) {
	s.copyToClipboardKeys(c, text, "services.usage.toast.copied", "services.usage.toast.copy_failed")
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
