package pages

import (
	"fmt"

	"github.com/egoist/mygo/ui"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func speedTable(c *ui.Context, state *pageTableState, label string, summaryTask *speedTask, rows []speedSample) {
	rem := c.Theme().Rem
	first := pick(summaryTask != nil, ui.TableColumn{Title: tr(c, "common.col.model_engine"), MinWidth: rem(18)}, ui.TableColumn{Title: tr(c, "speed.col.sample"), Width: rem(6.5)})
	columns := []ui.TableColumn{
		first,
		{Title: tr(c, "speed.col.context_tokens"), MinWidth: rem(11)},
		{Title: tr(c, "speed.col.prompt_tokens"), MinWidth: rem(13.5)},
		{Title: tr(c, "speed.col.input_time"), MinWidth: rem(10.5)},
		{Title: tr(c, "speed.col.prefill"), MinWidth: rem(11)},
		{Title: tr(c, "common.col.decode_tps"), MinWidth: rem(11)},
	}
	loc := contextLocale(c)
	state.unboundedVertical = true
	selectableTable(state, func(i int) any { return i }, func(i int) string { return l10n.Tf(loc, "speed.table.row_label", "index", i+1) })
	applyMaterial(c, ui.Box(c).FillWidth().MinWidth(0).Clip(), materialInset).Children(func() {
		pageTable(c, state, label, columns, len(rows), func(row, col int) {
			v := rows[row]
			if col == 0 {
				if summaryTask != nil {
					speedIdentity(c, summaryTask)
				} else {
					ui.Text(c, fmt.Sprintf("#%d", row+1)).FontFeatures("tnum").SingleLine()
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
			cell := ui.Text(c, val).FontFeatures("tnum").SingleLine()
			if val == "—" {
				cell.TextColor(tokens(c).Color.FgTertiary)
			}
		}).Shrink(0)
	})
}

func (s *viewState) speedHistoryView(c *ui.Context) {
	if s.speed == nil || len(s.speed.history) == 0 {
		return
	}
	w := s.speed
	sel := selectedRow(&w.historyTable, len(w.history))
	selectedID := ""
	if sel >= 0 {
		selectedID = w.history[sel].id
	}
	reportSectionCard(c, remixicon.Gauge, tr(c, "speed.history.card_title"), func() {
		primaryIconButton(c, remixicon.Eye, tr(c, "speed.history.open_result")).Disabled(sel < 0).OnClick(func() {
			if selectedID != "" {
				s.openSpeed(selectedID)
			}
		})
	}, func() {
		selectableTable(&w.historyTable, func(i int) any { return w.history[i].id }, func(i int) string { return w.history[i].id })
		t, rem := tokens(c), c.Theme().Rem
		applyMaterial(c, ui.Box(c).FillWidth().MinWidth(0).Clip(), materialInset).Children(func() {
			pageTable(c.Key("speed-history"), &w.historyTable, tr(c, "speed.history.table_label"), []ui.TableColumn{
				{Title: tr(c, "speed.history.col_task"), MinWidth: rem(15)}, {Title: tr(c, "common.col.model_engine"), MinWidth: rem(20)},
				{Title: tr(c, "common.context"), MinWidth: rem(6.5)}, {Title: tr(c, "common.status"), MinWidth: rem(15)},
			}, len(w.history), func(row, col int) {
				r := w.history[row]
				switch col {
				case 0:
					truncTextMiddle(c, r.id, t.Type.Body, 400, t.Color.FgPrimary, true)
				case 1:
					speedIdentity(c, r)
				case 2:
					ui.Text(c, speedContext(r.context)).FontFeatures("tnum").SingleLine()
				case 3:
					smBadge(c, tr(c, speedStageKeys[r.stage]), speedStageKind(r.stage), badgeDot)
				}
			}).MaxHeight(rem(4) * 6)
		})
		if i := selectedRow(&w.historyTable, len(w.history)); i >= 0 && w.historyTable.submitted {
			s.openSpeed(w.history[i].id)
		}
	})
}
