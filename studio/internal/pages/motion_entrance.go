package pages

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
)

type (
	entrance = design.Entrance
	openSide = design.OpenSide
)

func exitTransition(k motionKind, exit ...style.Attr) style.Attr {
	return design.ExitTransition(k, exit...)
}
func attachedSide(el ui.Element) openSide { return design.AttachedSide(el) }
func bounceForWidth(y1 float64, width float32) float64 {
	return design.BounceForWidth(y1, width)
}
func attachedEntrance(el ui.Element, kind motionKind, width float32) ui.Element {
	return design.AttachedEntrance(el, kind, width)
}
func contentEntrance(el ui.Element, kind motionKind, x, y float32) ui.Element {
	return design.ContentEntrance(el, kind, x, y)
}
func requestRecede()              { design.RequestRecede() }
func applyRecede(root ui.Element) { design.ApplyRecede(root) }

func tooltipTransition(reduced bool) style.Attr {
	return design.TooltipTransition(reduced)
}
func tooltipEntrance(tip ui.Element) ui.Element { return design.TooltipEntrance(tip) }

func scrimTransition(k motionKind) style.Attr {
	return design.ScrimTransition(k)
}
func previewEntrance(panel ui.Element) ui.Element {
	return design.PreviewEntrance(panel)
}
func previewControlsEntrance(el ui.Element) ui.Element {
	return design.PreviewControlsEntrance(el)
}
func sheetEntrance(panel ui.Element, width float32) ui.Element {
	return design.SheetEntrance(panel, width)
}
func edgeEntrance(el ui.Element, dir float32) ui.Element {
	return design.EdgeEntrance(el, dir)
}
func toastSpring() ui.Animation { return design.ToastSpring() }
