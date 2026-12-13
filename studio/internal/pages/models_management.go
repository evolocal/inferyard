package pages

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

type pendingAssetDelete struct {
	open, inspecting                                          bool
	seq                                                       int
	nodeID, kind, name, path, displayPath, fingerprint, scope string
	reclaimableBytes                                          *int64
	preservedShared, preservedExternal, keepsModelData        bool
}

func (s *viewState) openRemoteDeleteConfirm(pending *pendingAssetDelete, nodeID, kind, name, path, deletePath string, sizeBytes *int64) {
	*pending = pendingAssetDelete{
		open: true, seq: pending.seq + 1, nodeID: nodeID, kind: kind, name: name, path: path,
		displayPath: cmp.Or(strings.TrimSpace(deletePath), path), scope: "standard",
		reclaimableBytes: cloneBytesPtr(sizeBytes),
	}
}

func (s *viewState) deleteManagedAssetVerified(kind, name, expectedPath, expectedFP string) {
	clearSelected := func() {
		if kind == "model" && s.model == name {
			s.model = ""
		} else if kind == "engine" && s.engine == name {
			s.engine, s.model = "", ""
		}
	}
	if s.service == nil {
		return
	}
	execDelete := func() *core.ApiError {
		if expectedPath != "" {
			return s.service.DeleteManagedAssetVerified(kind, name, expectedPath, expectedFP)
		}
		return s.service.DeleteManagedAsset(kind, name)
	}
	if s.win != nil {
		s.workAs("delete-asset-"+kind+"-"+name, func() (string, *core.ApiError) {
			if err := execDelete(); err != nil {
				return "", err
			}
			return l10n.TRf("models.asset.toast.deleted", "name", name), nil
		})
		return
	}
	if err := execDelete(); err != nil {
		s.submissionFailed(err)
		return
	}
	s.settings, s.registry, s.checks = s.service.Settings(), s.service.Registry(), s.service.EngineChecks()
	clearSelected()
	s.enqueueStatusToast(l10n.TRf("models.asset.toast.deleted", "name", name))
}

func cloneBytesPtr(v *int64) *int64 {
	if v == nil {
		return nil
	}
	cp := *v
	return &cp
}

type assetDeleteTarget struct {
	kind, name, path, format, family string
	sizeBytes                        *int64
}

func (s *viewState) openDeleteConfirm(pending *pendingAssetDelete, target assetDeleteTarget) {
	if pending.inspecting {
		return
	}
	seq, scope, keepsModelData := pending.seq+1, "standard", false
	var initialSize *int64
	switch {
	case target.kind == "engine" && target.family == "polystrata":
		scope = "polystrata_engine"
	case target.kind == "model" && target.format == "strata_pack":
		scope, initialSize = "polystrata_model", cloneBytesPtr(target.sizeBytes)
	case target.kind == "engine" && strings.HasSuffix(target.path, "installation.json"):
		scope = "managed_venv_engine"
	default:
		initialSize = cloneBytesPtr(target.sizeBytes)
	}

	next := pendingAssetDelete{
		open: true, seq: seq, kind: target.kind, name: target.name, path: target.path,
		scope: scope, reclaimableBytes: initialSize, keepsModelData: keepsModelData,
	}
	if s.service == nil {
		*pending = next
		return
	}
	if s.win == nil && s.updateWindow == nil {
		info, err := s.service.InspectDeleteAsset(target.kind, target.name)
		if err != nil {
			s.submissionFailed(err)
			*pending = pendingAssetDelete{seq: seq}
			return
		}
		applyDeleteInfo(&next, info)
		*pending = next
		return
	}
	*pending = pendingAssetDelete{seq: seq, inspecting: true, kind: target.kind, name: target.name}
	originPage, svc := s.selected, s.service
	go func() {
		info, err := svc.InspectDeleteAsset(target.kind, target.name)
		s.runOnUI(func() {
			if pending.seq != seq || !pending.inspecting {
				return
			}
			pending.inspecting = false
			if err != nil {
				*pending = pendingAssetDelete{seq: seq}
				s.submissionFailedOnPage(originPage, err)
				return
			}
			applyDeleteInfo(&next, info)
			*pending = next
		})
	}()
}

func applyDeleteInfo(p *pendingAssetDelete, info core.AssetDeleteInfo) {
	p.path = cmp.Or(info.TargetPath, p.path)
	p.fingerprint, p.scope, p.reclaimableBytes = info.Fingerprint, info.Scope, cloneBytesPtr(info.ReclaimableBytes)
	p.preservedShared, p.preservedExternal, p.keepsModelData = info.PreservedShared, info.PreservedExternal, info.KeepsModelData
}

func assetDeleteConfirmMessage(p pendingAssetDelete) string {
	var sizeClause, pathClause string
	if p.reclaimableBytes != nil {
		sizeClause = l10n.TRf("models.delete.clause.size", "size", compactAssetBytes(*p.reclaimableBytes))
	}
	if shownPath := cmp.Or(p.displayPath, p.path); shownPath != "" {
		pathClause = l10n.TRf("models.delete.clause.path", "path", shownPath)
	}
	switch p.scope {
	case "managed_venv_engine":
		return l10n.TRf("models.delete.confirm.managed_venv_engine", "name", p.name, "pathClause", pathClause, "sizeClause", sizeClause)
	case "polystrata_engine":
		parts := []string{l10n.TRf("models.delete.confirm.polystrata_engine", "name", p.name, "pathClause", pathClause, "sizeClause", sizeClause)}
		if p.keepsModelData {
			parts = append(parts, l10n.TR("models.delete.note.keeps_model_data"))
		}
		return strings.Join(parts, " ")
	case "polystrata_model", "polystrata_model_config_only":
		extKey := pick(p.scope == "polystrata_model_config_only", "models.delete.note.preserved_external", "models.delete.note.preserved_external_managed")
		parts := []string{l10n.TRf("models.delete.confirm."+p.scope, "name", p.name, "sizeClause", sizeClause)}
		if p.preservedShared {
			parts = append(parts, l10n.TR("models.delete.note.preserved_shared"))
		}
		if p.preservedExternal {
			parts = append(parts, l10n.TR(extKey))
		}
		return strings.Join(parts, " ")
	default:
		if p.reclaimableBytes != nil {
			return l10n.TRf("models.delete.confirm.standard_sized", "name", p.name, "pathClause", pathClause, "sizeClause", sizeClause)
		}
		return l10n.TRf("models.delete.confirm.standard", "name", p.name, "pathClause", pathClause)
	}
}

func (s *viewState) assetDeleteDialog(c *ui.Context, pending *pendingAssetDelete) {
	c.Key("asset-delete-dialog")
	title := tr(c, "models.delete.dialog_title")
	switch confirmAlertDialog(c, &pending.open, title, title, assetDeleteConfirmMessage(*pending), tr(c, "models.delete.confirm_button"), "", true) {
	case components.DialogConfirmed:
		nodeID, kind, name, seq, expectedPath, expectedFP := pending.nodeID, pending.kind, pending.name, pending.seq, pending.path, pending.fingerprint
		*pending = pendingAssetDelete{seq: seq}
		if nodeID != "" && nodeID != core.LocalNodeID {
			if node, ok := s.findNode(nodeID); ok {
				s.deleteRemoteAsset(node, expectedPath, kind, name)
			}
			return
		}
		s.deleteManagedAssetVerified(kind, name, expectedPath, expectedFP)
	case components.DialogCancelled:
		*pending = pendingAssetDelete{seq: pending.seq}
	default:
		if !pending.open && !pending.inspecting {
			*pending = pendingAssetDelete{seq: pending.seq}
		}
	}
}

func compactAssetBytes(bytes int64) string {
	switch {
	case bytes >= 1<<40:
		return fmt.Sprintf("%.2f TiB", float64(bytes)/(1<<40))
	case bytes >= 1<<30:
		return fmt.Sprintf("%.2f GiB", float64(bytes)/(1<<30))
	case bytes >= 1<<20:
		return fmt.Sprintf("%.2f MiB", float64(bytes)/(1<<20))
	case bytes >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(bytes)/(1<<10))
	default:
		return fmt.Sprintf("%d B", bytes)
	}
}

var revealAssetFunc = func(s *core.Service, kind, name string) *core.ApiError {
	return s.RevealAsset(kind, name)
}

func (s *viewState) revealAsset(kind, name string) {
	if s.service != nil {
		if err := revealAssetFunc(s.service, kind, name); err != nil {
			s.submissionFailed(err)
		}
	}
}

func engineEligibilityBadgeMinWidth(c *ui.Context) float32 {
	return dotBadgeMinWidth(c, c.Theme().Rem(.86), dotBadgeChrome(c, sizeSM),
		tr(c, "engine.badge.eligible"), tr(c, "engine.badge.checking"), tr(c, "common.unavailable"), tr(c, "engine.badge.unknown"))
}

func (s *viewState) assetRowActions(c *ui.Context, target assetDeleteTarget, deletable bool, pending *pendingAssetDelete) {
	if target.path != "" {
		outlineIconButton(c, remixicon.FolderOpen, trf(c, "models.action.open_dir_label", "name", target.name)).
			Disabled(s.busy).OnClick(func() { s.revealAsset(target.kind, target.name) })
	}
	if deletable {
		dangerIconButton(c, remixicon.Trash, trf(c, "models.action.delete_label", "name", target.name)).
			Disabled(s.busy || pending.inspecting).OnClick(func() {
			s.openDeleteConfirm(pending, target)
		})
	}
}
