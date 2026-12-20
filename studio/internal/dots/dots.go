package dots

type Point [2]float64

type DotShape string

const (
	DotRound DotShape = "round"
)

type DotFormKind int

const (
	DotFormBox DotFormKind = iota
)

type DotForm struct {
	Kind   DotFormKind
	Corner float64
}

type DotSpec struct {
	Form DotForm
	Fill float64
}

var roundDotSpec = DotSpec{Form: DotForm{Kind: DotFormBox, Corner: 0.5}, Fill: 0.70}

func LookupDot(DotShape) (DotShape, DotSpec) {
	return DotRound, roundDotSpec
}

const (
	CoreColorLight = 0.70
	CoreColorDark  = 0.25
	HaloTightReach = 0.35
	HaloTightLight = 0.30
	HaloTightDark  = 0.90
	HaloWideReach  = 1.10
	HaloWideLight  = 0.15
	HaloWideDark   = 0.55
)

func FloorOf(pitch float64, dark bool) float64 {
	if dark {
		if pitch < 5.0 {
			return 0.10
		}
		return 0.14
	}
	if pitch < 5.0 {
		return 0.08
	}
	return 0.12
}

func CoreOf(light float64) float64 {
	if light <= 0.62 {
		return 0
	}
	return (light - 0.62) / 0.38
}
