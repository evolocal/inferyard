package pages

import (
	"fmt"
	"inferyard/studio/internal/design"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func speedTable(state *pageTableState, label string, summaryTask *speedTask, rows []speedSample) {
	c := ui.Current()
	rem := c.Theme().Rem
	first := pick(summaryTask != nil,
		ui.TableColumn{Title: tr("common.col.model_engine"), MinWidth: rem(18)},
		numericColumnOf(ui.TableColumn{Title: tr("speed.col.sample"), Width: rem(6.5)}),
	)
	columns := []ui.TableColumn{
		first,
		numericColumnOf(ui.TableColumn{Title: tr("speed.col.context_tokens"), MinWidth: rem(11)}),
		numericColumnOf(ui.TableColumn{Title: tr("speed.col.prompt_tokens"), MinWidth: rem(13.5)}),
		numericColumnOf(ui.TableColumn{Title: tr("speed.col.input_time"), MinWidth: rem(10.5)}),
		numericColumnOf(ui.TableColumn{Title: tr("speed.col.prefill"), MinWidth: rem(11)}),
		numericColumnOf(ui.TableColumn{Title: tr("common.col.decode_tps"), MinWidth: rem(11)}),
	}
	loc := design.ContextLocale()
	state.unboundedVertical = true
	selectableTable(state, func(i int) any { return i }, func(i int) string { return l10n.Tf(loc, "speed.table.row_label", "index", i+1) })
	design.ApplyMaterial(ui.Box().Style(style.Width(style.Fill), style.MinWidth(0), style.Overflow(style.Clip)), design.MaterialInset).Children(func() {
		pageTable(state, label, columns, len(rows), func(row, col int) {
			v := rows[row]
			if col == 0 {
				if summaryTask != nil {
					speedIdentity(summaryTask)
				} else {
					ui.Textf("#%d", row+1).Style(style.FontFeatures("tnum"), style.SingleLine(true))
				}
				return
			}
			prompt, ctxStr := "—", "—"
			if v.prompt != nil {
				prompt = fmt.Sprint(*v.prompt)
			}
			if v.context != nil {
				ctxStr = speedContext(*v.context)
			}
			val := []string{"", ctxStr, prompt, speedNumber(v.seconds), speedNumber(v.prefill), speedNumber(v.decode)}[col]
			attrs := []style.Attr{style.FontFeatures("tnum"), style.SingleLine(true)}
			if val == "—" {
				attrs = append(attrs, style.TextColor(design.TokensOf().Color.FgTertiary))
			}
			ui.Text(val).Style(attrs...)
		}).Style(style.NoShrink(true))
	})
}

func (s *viewState) speedHistoryView() {
	c := ui.Current()
	if s.speed == nil || len(s.speed.history) == 0 {
		return
	}
	w := s.speed
	sel := selectedRow(&w.historyTable, len(w.history))
	selectedID := ""
	if sel >= 0 {
		selectedID = w.history[sel].id
	}
	reportSectionCard(remixicon.Gauge, tr("speed.history.card_title"), func() {
		primaryIconButton(remixicon.Eye, tr("speed.history.open_result")).Disabled(sel < 0).OnClick(func() {
			if selectedID != "" {
				s.openSpeed(selectedID)
				s.notify()
			}
		})
	}, func() {
		selectableTable(&w.historyTable, func(i int) any { return w.history[i].id }, func(i int) string { return w.history[i].id })
		t, rem := design.TokensOf(), c.Theme().Rem
		design.ApplyMaterial(ui.Box().Style(style.Width(style.Fill), style.MinWidth(0), style.Overflow(style.Clip)), design.MaterialInset).Children(func() {
			pageTable(&w.historyTable, tr("speed.history.table_label"), []ui.TableColumn{
				{Title: tr("speed.history.col_task"), MinWidth: rem(15)}, {Title: tr("common.col.model_engine"), MinWidth: rem(20)},
				numericColumnOf(ui.TableColumn{Title: tr("common.context"), MinWidth: rem(6.5)}), {Title: tr("common.status"), MinWidth: rem(15)},
			}, len(w.history), func(row, col int) {
				r := w.history[row]
				switch col {
				case 0:
					truncTextMiddle(r.id, t.Type.Body, 400, t.Color.FgPrimary, true)
				case 1:
					speedIdentity(r)
				case 2:
					ui.Text(speedContext(r.context)).Style(style.FontFeatures("tnum"), style.SingleLine(true))
				case 3:
					smBadge(tr(speedStageKeys[r.stage]), speedStageKind(r.stage), badgeDot)
				}
			}).Style(style.MaxHeight(rem(4) * 6))
		})
		if i := selectedRow(&w.historyTable, len(w.history)); i >= 0 && w.historyTable.submitted {
			s.openSpeed(w.history[i].id)
		}
	})
}
