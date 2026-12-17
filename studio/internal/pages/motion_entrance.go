package pages

import (
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
)

type (
	entrance = design.Entrance
	openSide = design.OpenSide
)

func exitTransition(c *ui.Context, k motionKind, m ui.Motion) ui.ElementTransition {
	return design.ExitTransition(c, k, m)
}
func attachedSide(el ui.Element) openSide { return design.AttachedSide(el) }
func bounceForWidth(y1 float64, width float32) float64 {
	return design.BounceForWidth(y1, width)
}
func attachedEntrance(c *ui.Context, el ui.Element, kind motionKind, width float32) ui.Element {
	return design.AttachedEntrance(c, el, kind, width)
}
func contentEntrance(c *ui.Context, el ui.Element, kind motionKind, x, y float32) ui.Element {
	return design.ContentEntrance(c, el, kind, x, y)
}
func requestRecede(c *ui.Context)                { design.RequestRecede(c) }
func applyRecede(c *ui.Context, root ui.Element) { design.ApplyRecede(c, root) }
func tooltipTransition(c *ui.Context, reduced bool) ui.ElementTransition {
	return design.TooltipTransition(c, reduced)
}
func tooltipEntrance(c *ui.Context, tip ui.Element) ui.Element { return design.TooltipEntrance(c, tip) }
func scrimTransition(c *ui.Context, k motionKind) ui.ElementTransition {
	return design.ScrimTransition(c, k)
}
func previewEntrance(c *ui.Context, panel ui.Element) ui.Element {
	return design.PreviewEntrance(c, panel)
}
func previewControlsEntrance(c *ui.Context, el ui.Element) ui.Element {
	return design.PreviewControlsEntrance(c, el)
}
func sheetEntrance(c *ui.Context, panel ui.Element, width float32) ui.Element {
	return design.SheetEntrance(c, panel, width)
}
func edgeEntrance(c *ui.Context, el ui.Element, dir float32) ui.Element {
	return design.EdgeEntrance(c, el, dir)
}
func toastSpring(c *ui.Context) ui.Animation { return design.ToastSpring(c) }
