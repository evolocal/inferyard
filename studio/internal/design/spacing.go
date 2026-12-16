package design

import "github.com/egoist/mygo/ui"

// SpaceScale provides raw 4px-multiple spacing steps for layout geometry that
// does not fit a proximity or containment role (such as icon clearance indents).
type SpaceScale struct {
	Zero float32 // 0px
	S1   float32 // 4px
	S2   float32 // 8px
	S3   float32 // 12px
	S4   float32 // 16px
	S5   float32 // 20px
	S6   float32 // 24px
	S7   float32 // 28px
	S8   float32 // 32px
	S9   float32 // 36px
	S10  float32 // 40px
	S12  float32 // 48px
}

// RelationshipTokens encodes Gestalt Proximity
// (strictly monotonic: Atomic < Tight < Group < Section < Chapter).
type RelationshipTokens struct {
	Atomic  float32 // 4px  — inseparable unit internals (icon+label, title+subtitle, label+hint, metric+unit)
	Tight   float32 // 8px  — sibling items within one logical group (action buttons, chips, meta items, section heading→card)
	Group   float32 // 12px — distinct sub-blocks inside a container / peer cards in a grid / form stacks
	Section float32 // 16px — independent functional sections on a page / wide row splits
	Chapter float32 // 24px — major structural page breaks
}

// InsetTokens encodes Gestalt Common Region & nested containment
// (strictly tightening with depth: Page > Surface > NestedX > NestedY > ControlY, and Surface >= Rel.Group).
type InsetTokens struct {
	Page           float32 // 24px — L0 page viewport outer padding
	Surface        float32 // 16px — L1 primary surface padding (cards, groupedSection, dangerSection, dialogs, drawers, popovers)
	NestedX        float32 // 12px — L2 nested sub-surface / sunken well / table cell / list row horizontal padding
	NestedY        float32 // 8px  — L2 nested sub-surface / list row / compact header vertical padding
	ControlLargeX  float32 // 16px — L3 large control horizontal padding (LG button)
	ControlX       float32 // 12px — L3 standard control horizontal padding (MD button, inputs, tabs, select)
	ControlCompact float32 // 8px  — L3 compact control horizontal padding (SM button, icon-side button pad, compact chip)
	ControlY       float32 // 4px  — L3 compact control / micro-row vertical padding
	MicroX         float32 // 8px  — L4 badge / pill horizontal padding
	MicroY         float32 // 4px  — L4 badge / pill vertical padding
	Empty          float32 // 32px — L1 empty-state vertical breathing room
}

// SpaceTokens is the single source of truth for all Studio spacing tokens.
type SpaceTokens struct {
	Scale SpaceScale
	Rel   RelationshipTokens
	Inset InsetTokens
}

// SpaceTokensFor constructs strict 4px-multiple Gestalt spacing tokens from the theme base unit.
func SpaceTokensFor(t *ui.Theme) SpaceTokens {
	scale := SpaceScale{
		Zero: 0,
		S1:   t.Space(1),
		S2:   t.Space(2),
		S3:   t.Space(3),
		S4:   t.Space(4),
		S5:   t.Space(5),
		S6:   t.Space(6),
		S7:   t.Space(7),
		S8:   t.Space(8),
		S9:   t.Space(9),
		S10:  t.Space(10),
		S12:  t.Space(12),
	}
	return SpaceTokens{
		Scale: scale,
		Rel: RelationshipTokens{
			Atomic:  scale.S1,
			Tight:   scale.S2,
			Group:   scale.S3,
			Section: scale.S4,
			Chapter: scale.S6,
		},
		Inset: InsetTokens{
			Page:           scale.S6,
			Surface:        scale.S4,
			NestedX:        scale.S3,
			NestedY:        scale.S2,
			ControlLargeX:  scale.S4,
			ControlX:       scale.S3,
			ControlCompact: scale.S2,
			ControlY:       scale.S1,
			MicroX:         scale.S2,
			MicroY:         scale.S1,
			Empty:          scale.S8,
		},
	}
}
