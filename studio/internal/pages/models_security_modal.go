package pages

import (
	"cmp"
	"fmt"
	"strings"

	sy "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/modelguard"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) renderModelSecurityModal() {
	st := &s.securityModal
	rep := st.report
	isBlock := rep.Blocked()
	title := tr(pick(isBlock, "models.security.modal.title.block", "models.security.modal.title.warn"))
	openSig := bindSignal(&st.open, true)
	markClosed := func() {
		st.open = false
		openSig.Set(false)
	}
	closeModal := s.withNotify(markClosed)

	studioDialogSig(openSig, design.DialogOptions{Key: "model-security-modal", Label: title}, 660, func(panel ui.Element) {
		if !st.open {
			return
		}
		primary, hasPrimary := rep.PrimaryFinding()
		t := design.TokensOf()
		c, g, ty := t.Color, t.Space.Rel, t.Type
		stateKind := pick(isBlock, design.StateDanger, design.StateWarning)
		sc := design.StateScale(stateKind)
		accentCol := semanticAccentColor(sc)
		badgeBg := sc.SubtleBg
		subtitle := joinNonEmptyParts(st.nodeLabel, cmp.Or(st.modelName, rep.ModelName, rep.Target))
		panel.Role(ui.RoleAlertDialog)
		design.DialogScrollScaffold("dlg-scroll-model-security",
			func() {
				fillRow(g.Group, func() {
					ui.Row().Style(growMin0, sy.Align(sy.Start), sy.Gap(g.Tight)).Children(func() {
						ui.Box().Style(
							sy.Width(32), sy.Height(32), noShrink,
							sy.Radius(t.Radius.MD), sy.Background(badgeBg),
							sy.Align(sy.Center), sy.Justify(sy.Center),
						).Children(func() {
							ic := pick(isBlock, remixicon.CircleAlert, remixicon.TriangleAlert)
							mdlIcon(ic, 17, accentCol).Role(ui.RoleNone)
						})
						vGrow(g.Atomic, func() {
							heading(title, 2).Style(sy.MinWidth(0))
							hWrap(g.Tight, func() {
								emitIf(subtitle != "", func() {
									truncTextMiddle(subtitle, ty.Caption, 500, c.FgSecondary, false).Style(sy.MinWidth(0))
								})
								emitIf(hasPrimary && primary.AdvisoryID != "", func() {
									smBadge(trf("models.security.modal.advisory_ref", "id", primary.AdvisoryID), stateKind, badgeSoft)
								})
							}).Style(sy.MinWidth(0), sy.Align(sy.Center))
						})
					})
					closeBtn := design.Button("", design.ButtonGhost).
						Style(sy.Width(28), sy.Height(28), noShrink, sy.Padding(0), sy.Radius(t.Radius.Control)).
						Label(tr("common.close")).
						OnClick(closeModal)
					closeBtn.Children(func() { svgGlyph(remixicon.X, 16, c.FgSecondary) })
					design.Tooltip(closeBtn, tr("common.close"))
				}).Style(sy.Align(sy.Start))
			},
			func() {
				vStack(g.Group, func() {
					vStack(g.Tight, func() {
						mdlTxt(tr(pick(isBlock, "models.security.modal.why_block", "models.security.modal.why_warn")), ty.Caption, 600, c.FgPrimary)
						summaryLine := tr("models.security.reason.generic_block")
						detailLine := ""
						if hasPrimary {
							summaryLine = securityFindingSummaryText(primary)
							detailLine = securityFindingDetailText(primary)
						}
						noticeBanner(noticeBannerOptions{
							Kind:    stateKind,
							Title:   summaryLine,
							Message: detailLine,
						})
					}).Style(wFill)

					if hasPrimary {
						s.renderSecurityModalEvidence(rep, primary)
					}

					if isBlock {
						s.renderSecurityModalOverride(st, rep, markClosed)
					}
				}).Style(wFill)
			},
			func() {
				s.renderSecurityModalFooter(st, rep, primary, markClosed, closeModal)
			},
		)
	})
}

func (s *viewState) renderSecurityModalEvidence(rep modelguard.Report, primary modelguard.Finding) {
	t := design.TokensOf()
	c, g, ty, ins := t.Color, t.Space.Rel, t.Type, t.Space.Inset
	vStack(g.Tight, func() {
		mdlTxt(tr("models.security.modal.evidence_heading"), ty.Caption, 600, c.FgPrimary)
		hWrap(g.Tight, func() {
			emitIf(primary.Subject != "", func() {
				loc := trf("models.security.modal.evidence_source", "subject", primary.Subject)
				if primary.Line > 0 {
					loc += " · " + trf("models.security.modal.evidence_line", "line", fmt.Sprintf("%d", primary.Line))
				}
				smBadge(loc, design.StateNeutral, badgeOutline)
			})
			emitIf(rep.TemplateSHA256 != "", func() {
				short := rep.TemplateSHA256
				if len(short) > 12 {
					short = short[:12] + "…"
				}
				smBadge(trf("models.security.modal.template_hash", "hash", short), design.StateNeutral, badgeOutline)
			})
		}).Style(wFill, sy.Align(sy.Center))

		if strings.TrimSpace(primary.Snippet) != "" {
			lang, langLbl := securitySnippetLang(primary)
			s.studioCodeBlock(studioCodeBlockOptions{
				Key:       "security-evidence-snippet",
				Title:     cmp.Or(primary.Subject, "evidence"),
				Lang:      lang,
				LangLabel: langLbl,
				Code:      primary.Snippet,
				CopyText:  primary.Snippet,
				CopyLabel: tr("common.copy"),
				OnCopy:    func(txt string) { s.copyToClipboardKeys(txt, "common.copied", "common.copy_failed") },
				Compact:   true,
				Wrap:      true,
				MaxHeight: 164,
			})
		}

		if len(rep.Findings) > 1 {
			vStack(g.Atomic, func() {
				for i, extra := range rep.Findings[1:] {
					if i >= 3 {
						break
					}
					ui.Row().Style(wFill, sy.Align(sy.Center), sy.Gap(g.Atomic)).Children(func() {
						mdlIcon(remixicon.Info, 12, c.FgTertiary).Role(ui.RoleNone)
						mdlTxt(securityFindingSummaryText(extra), ty.Caption, 400, c.FgSecondary, mdlFill0)
					})
				}
			}).Style(wFill)
		}

		for idx, u := range primary.EvidenceURLs {
			u := strings.TrimSpace(u)
			if u == "" || idx >= 2 {
				continue
			}
			btn := design.Button("", design.ButtonGhost).
				Style(sy.AlignSelf(sy.Start), sy.Padding(ins.MicroY, ins.MicroX), sy.Radius(t.Radius.Control)).
				OnClick(s.withNotify(func() { s.openDownloadURL(cmp.Or(primary.AdvisoryID, "Advisory"), u) }))
			btn.Children(func() {
				hCenter(g.Atomic, func() {
					mdlIcon(remixicon.ExternalLink, 13, c.AccentFg).Role(ui.RoleNone)
					mdlTxt(tr("models.security.modal.open_advisory")+" · "+u, ty.Caption, 500, c.AccentFg, mdlOneLn).TruncateMiddle()
				})
			})
		}
	}).Style(wFill)
}

func (s *viewState) renderSecurityModalOverride(st *modelSecurityModalState, rep modelguard.Report, markClosed func()) {
	t := design.TokensOf()
	c, g, ty, ins := t.Color, t.Space.Rel, t.Type, t.Space.Inset
	if rep.HasAdvisoryBlock() || !rep.CanOverride {
		ui.Box().Style(wFill, sy.Padding(ins.NestedY, ins.NestedX), sy.Radius(t.Radius.MD), sy.Background(c.Sunken)).Children(func() {
			prettyText(tr("models.security.modal.override_locked")).Style(sy.FontSize(ty.Caption), sy.TextColor(c.FgSecondary), sy.MinWidth(0))
		})
		return
	}
	if st.onOverrideLaunch == nil {
		return
	}
	design.FoldKeyed("model-security-override-fold", tr("models.security.modal.override_heading"), func() {
		ui.Box().Style(wFill, sy.Padding(ins.NestedY, ins.NestedX), sy.Radius(t.Radius.MD), sy.Background(c.Sunken)).Children(func() {
			vStack(g.Tight, func() {
				cbSig := bindSignal(&st.overrideChecked, true)
				design.Checkbox(cbSig, tr("models.security.modal.override_checkbox"))
				confirmBtn := design.Button(tr("models.security.modal.override_confirm"), design.ButtonOutline).
					Disabled(!st.overrideChecked).
					Style(sy.AlignSelf(sy.Start)).
					OnClick(s.withNotify(func() {
						fn := st.onOverrideLaunch
						markClosed()
						if fn != nil {
							fn()
						}
					}))
				if st.overrideChecked {
					confirmBtn.Style(sy.TextColor(design.StateScale(mdlSD).Fg))
				}
			}).Style(wFill)
		})
	})
}

func (s *viewState) renderSecurityModalFooter(st *modelSecurityModalState, rep modelguard.Report, primary modelguard.Finding, markClosed, closeModal func()) {
	t := design.TokensOf()
	g := t.Space.Rel
	dangerFg := design.StateScale(mdlSD).Fg
	fillRow(g.Tight, func() {
		leadingIconButton(design.ButtonGhost, remixicon.MessageSquare, tr("models.security.modal.action.report_fp")).
			OnClick(s.withNotify(func() {
				errPayload := &core.ApiError{
					Code:    modelguard.ErrorCodeBlocked,
					Message: cmp.Or(primary.Title, tr("models.security.reason.generic_block")),
					Details: map[string]any{"security_report": rep.ToMap(), "model": st.modelName},
				}
				markClosed()
				s.openFeedbackDialogFromErrorForNode(s.requestedNodeID(), errPayload, tr("models.security.modal.action.report_fp")+" · "+st.modelName)
			}))

		ui.Box().Style(growMin0)

		ui.Row().Style(sy.Align(sy.Center), sy.Gap(g.Tight), noShrink).Children(func() {
			if st.sourceKind == core.ModelSourceOllama && st.modelName != "" {
				cmd := "ollama rm " + st.modelName
				leadingIconButton(design.ButtonOutline, remixicon.Copy, tr("models.security.modal.action.copy_ollama_rm")).
					OnClick(s.withNotify(func() { s.copyToClipboardKeys(cmd, "common.copied", "common.copy_failed") }))
			} else if st.onDelete != nil && st.deletable {
				leadingIconButton(design.ButtonOutline, remixicon.Trash, tr("models.security.modal.action.delete")).
					Style(sy.TextColor(dangerFg)).
					OnClick(s.withNotify(st.onDelete))
			} else if st.onOpenDir != nil {
				leadingIconButton(design.ButtonOutline, remixicon.FolderOpen, tr("models.security.modal.action.open_dir")).
					OnClick(s.withNotify(st.onOpenDir))
			}

			if st.familyQuery != "" {
				design.Button(tr("models.security.modal.action.safe_alt"), design.ButtonPrimary).
					OnClick(s.withNotify(func() {
						q := st.familyQuery
						markClosed()
						s.modelsTab = modelsTabDownloadable
						s.modelLibrary.catalogQuery = q
						s.navigateTo("models", "")
					}))
			}

			design.Button(tr("common.close"), pick(st.familyQuery == "", design.ButtonPrimary, design.ButtonOutline)).
				OnClick(closeModal)
		})
	})
}
