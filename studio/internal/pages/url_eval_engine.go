package pages

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/inferyard"
)

const urlEvalEngineAuto = "__auto__"

func urlEvalSyntheticModel(ins inferyard.ModelInspectResult, variant inferyard.ModelInspectVariant) core.ModelAsset {
	name := cmp.Or(trim(variant.Filename), trim(variant.Label), trim(ins.Filename), trim(ins.Repository))
	format := strings.ToLower(trim(variant.Kind))
	if format == "" {
		format, _ = inferCustomModelFormatAndTitle(cmp.Or(variant.PinnedURL, ins.SourceURL), name, nil)
	}
	fam := cmp.Or(trim(variant.EngineFamily), trim(ins.Engine.Family))
	return core.ModelAsset{
		Name:        name,
		Path:        trim(variant.Path),
		Format:      format,
		QuantFormat: inferDirectoryQuantFormat(format, trim(variant.Quantization), fam, name+" "+ins.Repository),
		PackFamily:  pick(format == "strata_pack", fam, ""),
		SourceURL:   cmp.Or(trim(variant.PinnedURL), trim(ins.SourceURL)),
		Available:   true,
	}
}

func (v *viewState) urlEvalCompatibleEngines(nodeID string, ins inferyard.ModelInspectResult, variant inferyard.ModelInspectVariant) []core.EngineAsset {
	model := urlEvalSyntheticModel(ins, variant)
	canonNode := core.CanonicalNodeID(nodeID)
	var pool []core.EngineAsset
	var snap json.RawMessage
	if canonNode == core.LocalNodeID {
		pool, _ = v.checkedStandaloneEngines(v.registry.Engines)
		snap = v.device.Snapshot
	} else if node, ok := v.findNode(canonNode); ok {
		pool = core.ProjectNodeRegistry(node).Engines
		snap = node.DeviceSnapshot.Snapshot
	}
	if len(snap) > 0 {
		pool = retainSlice(pool, func(e core.EngineAsset) bool {
			return core.CompatibleStandaloneEngineForSnapshot(model, e, snap)
		})
	}
	return core.RankedModelEngines(model, pool, core.ModelEvidenceSummary{})
}

func (v *viewState) syncURLEvalEngineChoice(panel *urlEvalPanelState, nodeID string, ins inferyard.ModelInspectResult, variant inferyard.ModelInspectVariant) ([]design.NativeSelectOption[string], string) {
	compat := v.urlEvalCompatibleEngines(nodeID, ins, variant)
	if len(compat) == 0 {
		panel.engineName = ""
		return nil, ""
	}
	recFam := cmp.Or(trim(variant.EngineFamily), trim(ins.Engine.Family))
	opts := make([]design.NativeSelectOption[string], 0, len(compat)+1)
	preferredMatch := ""
	for _, e := range compat {
		opts = append(opts, design.NativeSelectOption[string]{
			Value: e.Name,
			Label: computeBackendChoiceLabel(e.Name, v.engineComputeBackend(e)),
		})
		if preferredMatch == "" && recFam != "" && strings.EqualFold(e.Family, recFam) {
			preferredMatch = e.Name
		}
	}
	if core.CanonicalNodeID(nodeID) == core.LocalNodeID && preferredMatch == "" && recFam != "" {
		recLabel := trim(recFam + " " + ins.Engine.Version)
		opts = append(opts, design.NativeSelectOption[string]{
			Value: urlEvalEngineAuto,
			Label: trf("downloads.url_eval.engine_auto", "engine", recLabel),
		})
	}
	defChoice := cmp.Or(preferredMatch, compat[0].Name)
	if panel.engineName == "" || !slices.ContainsFunc(opts, func(o design.NativeSelectOption[string]) bool { return o.Value == panel.engineName }) {
		panel.engineName = defChoice
	}
	return opts, pick(panel.engineName == urlEvalEngineAuto, "", panel.engineName)
}

func (v *viewState) renderURLEvalEnginePicker(panel *urlEvalPanelState, nodeID string, ins inferyard.ModelInspectResult, variant inferyard.ModelInspectVariant) string {
	opts, sel := v.syncURLEvalEngineChoice(panel, nodeID, ins, variant)
	emitIf(len(opts) > 0, func() {
		selectField(tr("common.engine"), "", &panel.engineName, opts)
	})
	return sel
}
