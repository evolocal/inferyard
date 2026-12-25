package kubai

import (
	"embed"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/egoist/mygo/ui"
)

//go:embed spec/*.json
var specFS embed.FS

// MotionSpec describes one Kubai Line icon's vector layers and hover motion recipes.
type MotionSpec struct {
	Name   string      `json:"name"`
	FX     []FXSpec    `json:"fx"`
	Layers []LayerSpec `json:"layers"`

	compiledFX []compiledFX
	durationMs float64
	loops      bool
}

// FXSpec is one Kubai Line motion effect entry.
type FXSpec struct {
	Type    string      `json:"t"`
	On      targetSpec  `json:"on"`
	Origin  []float64   `json:"o"`
	OBadge  bool        `json:"oBadge"`
	By      bool        `json:"by"`
	Ghost   bool        `json:"ghost"`
	Dir     string      `json:"dir"`
	Axis    string      `json:"axis"`
	Mode    string      `json:"mode"`
	Amp     *float64    `json:"amp"`
	Deg     *float64    `json:"deg"`
	HZ      *float64    `json:"hz"`
	Z       *float64    `json:"z"`
	Delay   *float64    `json:"delay"`
	Stagger *float64    `json:"stagger"`
	MS      *float64    `json:"ms"`
	Hold    *float64    `json:"hold"`
	Turns   *float64    `json:"turns"`
	Dip     *float64    `json:"dip"`
	Step    *float64    `json:"step"`
	Radius  *float64    `json:"R"`
	X0      *float64    `json:"x0"`
	X1      *float64    `json:"x1"`
	Y0      *float64    `json:"y0"`
	Y1      *float64    `json:"y1"`
	At      []float64   `json:"at"`
	Edge    []float64   `json:"edge"`
	X       floatSeries `json:"x"`
	Y       floatSeries `json:"y"`
	R       floatSeries `json:"r"`
	S       floatSeries `json:"s"`
	SX      floatSeries `json:"sx"`
	SY      floatSeries `json:"sy"`
	GX      floatSeries `json:"gx"`
	GY      floatSeries `json:"gy"`
	A       floatSeries `json:"a"`
}

// LayerSpec is one outline-variant vector layer of a Kubai Line icon.
type LayerSpec struct {
	D     string  `json:"d"`
	Kind  string  `json:"k"`
	Key   string  `json:"key"`
	Part  string  `json:"part"`
	Ghost bool    `json:"ghost"`
	Occ   bool    `json:"occ"`
	SC    float64 `json:"sc"`
	TF    string  `json:"tf"`
	Butt  bool    `json:"butt"`

	path      *ui.Path
	baseTF    ui.Matrix
	hasBaseTF bool
	isCircle  bool
	bounds    ui.Rect
	occluders []int
}

type targetSpec struct {
	all    bool
	groups [][]string
}

func (t *targetSpec) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		if s == "all" || s == "" {
			t.all = true
			return nil
		}
		t.groups = [][]string{{s}}
		return nil
	}
	var raw []json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	t.groups = make([][]string, 0, len(raw))
	for _, item := range raw {
		var single string
		if err := json.Unmarshal(item, &single); err == nil {
			t.groups = append(t.groups, []string{single})
			continue
		}
		var nested []string
		if err := json.Unmarshal(item, &nested); err != nil {
			return err
		}
		t.groups = append(t.groups, nested)
	}
	return nil
}

type floatSeries struct {
	set    bool
	values []float64
}

func (f *floatSeries) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return nil
	}
	var single float64
	if err := json.Unmarshal(data, &single); err == nil {
		f.set = true
		f.values = []float64{single}
		return nil
	}
	var arr []float64
	if err := json.Unmarshal(data, &arr); err != nil {
		return err
	}
	f.set = len(arr) > 0
	f.values = arr
	return nil
}

var (
	specMu    sync.Mutex
	specCache = map[string]*MotionSpec{}
)

// SpecByName returns the compiled motion specification for the named Kubai icon.
func SpecByName(name string) *MotionSpec {
	if name == "" {
		return nil
	}
	specMu.Lock()
	defer specMu.Unlock()
	if sp, ok := specCache[name]; ok {
		return sp
	}
	data, err := specFS.ReadFile("spec/" + name + ".json")
	if err != nil {
		return nil
	}
	sp, err := parseMotionSpec(data)
	if err != nil {
		panic("kubai: invalid motion spec " + name + ": " + err.Error())
	}
	specCache[name] = sp
	return sp
}

// SpecFor returns the compiled motion specification for a registered Kubai *ui.SVG.
func SpecFor(svg *ui.SVG) *MotionSpec {
	name, ok := NameOf(svg)
	if !ok {
		return nil
	}
	return SpecByName(name)
}

func parseMotionSpec(data []byte) (*MotionSpec, error) {
	var sp MotionSpec
	if err := json.Unmarshal(data, &sp); err != nil {
		return nil, err
	}
	for i := range sp.Layers {
		l := &sp.Layers[i]
		p, err := ui.ParsePath(l.D)
		if err != nil {
			return nil, fmt.Errorf("layer %q path: %w", l.Key, err)
		}
		if l.Butt {
			p.Cap(ui.ButtCap).Join(ui.RoundJoin)
		} else {
			p.Cap(ui.RoundCap).Join(ui.RoundJoin)
		}
		l.path = p
		l.bounds = p.Bounds()
		l.isCircle = isCirclePathData(l.D)
		if l.TF != "" {
			if tf, ok := parseSVGTransform(l.TF); ok {
				l.baseTF = tf
				l.hasBaseTF = true
			}
		}
	}
	for i := range sp.Layers {
		for j := i + 1; j < len(sp.Layers); j++ {
			if sp.Layers[j].Occ && sp.Layers[j].Part != sp.Layers[i].Part {
				sp.Layers[i].occluders = append(sp.Layers[i].occluders, j)
			}
		}
	}
	sp.compileFX()
	return &sp, nil
}

func (s *MotionSpec) layerCenter(key string) [2]float64 {
	for i := range s.Layers {
		if s.Layers[i].Key != key {
			continue
		}
		b := s.Layers[i].bounds
		if b.W > 0 || b.H > 0 {
			return [2]float64{float64(b.X + b.W/2), float64(b.Y + b.H/2)}
		}
	}
	return [2]float64{12, 12}
}

func isCirclePathData(d string) bool {
	hasArc := false
	for i := 0; i < len(d); i++ {
		ch := d[i]
		if (ch >= 'A' && ch <= 'Z') || (ch >= 'a' && ch <= 'z') {
			switch ch {
			case 'M', 'm', 'Z', 'z':
			case 'A', 'a':
				hasArc = true
			default:
				return false
			}
		}
	}
	return hasArc
}

func parseSVGTransform(raw string) (ui.Matrix, bool) {
	var ops []ui.Matrix
	s := strings.TrimSpace(raw)
	for len(s) > 0 {
		open := strings.IndexByte(s, '(')
		closeIdx := strings.IndexByte(s, ')')
		if open <= 0 || closeIdx <= open {
			break
		}
		op, ok := parseTransformOp(strings.TrimSpace(s[:open]), s[open+1:closeIdx])
		if !ok {
			return ui.Identity, false
		}
		ops = append(ops, op)
		s = strings.TrimSpace(s[closeIdx+1:])
	}
	if len(ops) == 0 {
		return ui.Identity, false
	}
	// SVG transform lists apply right-to-left on points; Then applies receiver first.
	combined := ops[len(ops)-1]
	for i := len(ops) - 2; i >= 0; i-- {
		combined = combined.Then(ops[i])
	}
	return combined, true
}

func parseTransformOp(name, argsRaw string) (ui.Matrix, bool) {
	fields := strings.Fields(strings.ReplaceAll(argsRaw, ",", " "))
	vals := make([]float32, 0, len(fields))
	for _, fld := range fields {
		v, err := strconv.ParseFloat(fld, 32)
		if err != nil {
			return ui.Identity, false
		}
		vals = append(vals, float32(v))
	}
	switch name {
	case "translate":
		return buildTranslateOp(vals)
	case "scale":
		return buildScaleOp(vals)
	case "rotate":
		if len(vals) >= 1 {
			return ui.Rotation(vals[0]), true
		}
	}
	return ui.Identity, false
}

func buildTranslateOp(vals []float32) (ui.Matrix, bool) {
	if len(vals) == 1 {
		return ui.Translation(vals[0], 0), true
	}
	if len(vals) >= 2 {
		return ui.Translation(vals[0], vals[1]), true
	}
	return ui.Identity, false
}

func buildScaleOp(vals []float32) (ui.Matrix, bool) {
	if len(vals) == 1 {
		return ui.Scaling(vals[0], vals[0]), true
	}
	if len(vals) >= 2 {
		return ui.Scaling(vals[0], vals[1]), true
	}
	return ui.Identity, false
}
