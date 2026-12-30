package pages

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func firstHFOnlyCatalogURL(t *testing.T) string {
	t.Helper()
	for _, e := range core.Catalog() {
		if e.Kind == core.CatalogModel && e.Format != "strata_pack" && isHuggingFaceURL(e.URL) && strings.TrimSpace(e.MirrorURL) == "" {
			return e.URL
		}
	}
	t.Fatal("missing Hugging Face only model in catalog")
	return ""
}

func requireTextNode(t *testing.T, tt *ui.Tester, text string) ui.AccessInfo {
	t.Helper()
	all := tt.AccessAll()
	idx := slices.IndexFunc(all, func(n ui.AccessInfo) bool {
		return n.Role == ui.RoleText && n.Name == text && n.Bounds.W > 0
	})
	t2Assert(t, idx >= 0, "missing visible text %q", text)
	return all[idx]
}

func assertSameLine(t *testing.T, label string, a, b ui.Rect) {
	t.Helper()
	aMid, bMid := a.Y+a.H/2, b.Y+b.H/2
	t2Assert(t, float32(math.Abs(float64(aMid-bMid))) <= 6, "%s expected same row: a=%+v b=%+v", label, a, b)
}

func assertRightAligned(t *testing.T, label string, a, b ui.Rect) {
	t.Helper()
	t2CloseFloat(t, label+" rightX", a.X+a.W, b.X+b.W, 1.5)
}

func TestDownloadTaskHeaderLayoutChineseWideAndNarrow(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	const (
		strataTitle = "Strata · v0.2.26"
		longTitle   = "Qwen4-35B-A3B-Uncensored-AD-Q4_K_M (AtomicChat GGUF)"
	)
	hfOnlyURL := firstHFOnlyCatalogURL(t)
	total := int64(35930 * 1024 * 1024)
	newState := func() *viewState {
		s := readyState("engines")
		s.registry.Engines = []core.EngineAsset{
			{Name: "strata", Family: "strata", Backend: "strata", Path: "/engines/strata"},
			{Name: "llama-cpp", Family: "llama-cpp", Backend: "llama-cpp", Path: "/engines/llama-cpp"},
		}
		s.registry.Models = []core.ModelAsset{
			{Name: "strata-demo", Format: "strata_pack", Available: true, Path: "/models/strata-demo"},
			{Name: "Qwen4-35B-A3B-Uncensored-AD-Q4_K_M.gguf", Format: "gguf", Available: true, Path: "/models/Qwen4-35B-A3B-Uncensored-AD-Q4_K_M.gguf", SourceURL: hfOnlyURL},
		}
		s.downloads = []core.DownloadTask{
			{
				TaskId: "strata-cancelled", Kind: core.ManagedStrataInstallMode,
				DisplayName: strataTitle, OutName: "strata-v0.2.26", State: "cancelled",
			},
			{
				TaskId: "qwen4-cancelled", Kind: "model",
				DisplayName: longTitle, OutName: "Qwen4-35B-A3B-Uncensored-AD-Q4_K_M.gguf",
				SourceUrl: hfOnlyURL, ModelSource: core.DownloadSourceHuggingFace,
				State: "cancelled", DownloadedBytes: total / 2, TotalBytes: &total,
			},
		}
		return s
	}

	for _, width := range []int{880, 920, 960} {
		t.Run(fmt.Sprintf("wide_%d", width), func(t *testing.T) {
			s := newState()
			tt := renderThemed(func() { s.renderActiveDownloadsCard(downloadsScopeAll) }, width, 320)
			settleFrames(tt)
			if width == 920 {
				dumpVisualPNG(t, tt, "loca32_zh_wide_920.png")
			}

			requireTexts(t, tt, strataTitle, longTitle, tr("downloads.strata.task_kind"), tr("common.model"), tr("common.state.cancelled"))
			t2Assert(t, !tt.HasText("仅 Hugging Face"), "download task row should not render Hugging Face only alarm badge")
			strataTxt := requireTextNode(t, tt, strataTitle).Bounds
			longTxt := requireTextNode(t, tt, longTitle).Bounds
			strataAct := requireRole(t, tt, ui.RoleButton, tr("downloads.polystrata.resume_install")).Bounds
			strataDis := requireRole(t, tt, ui.RoleButton, tr("downloads.action.dismiss")+" · "+strataTitle).Bounds
			qwenAct := requireRole(t, tt, ui.RoleButton, tr("downloads.action.resume")).Bounds
			qwenDis := requireRole(t, tt, ui.RoleButton, tr("downloads.action.dismiss")+" · "+longTitle).Bounds

			assertSameLine(t, "strata row", strataTxt, strataAct)
			assertSameLine(t, "strata dismiss", strataAct, strataDis)
			assertSameLine(t, "qwen4 row", longTxt, qwenAct)
			assertSameLine(t, "qwen4 dismiss", qwenAct, qwenDis)
			assertRightAligned(t, "strata vs qwen4 right edge", strataDis, qwenDis)
			t2Assert(t, longTxt.W >= 120, "long title crushed to %.1fpx at width %d", longTxt.W, width)
			t2Assert(t, longTxt.X+longTxt.W < qwenAct.X, "long title overlaps action: title=%+v act=%+v", longTxt, qwenAct)
			t2Assert(t, qwenDis.X+qwenDis.W <= float32(width), "qwen4 dismiss overflows viewport: %+v", qwenDis)
		})
	}

	t.Run("tight_single_line_566_with_tooltip", func(t *testing.T) {
		s := newState()
		tt := renderThemed(func() {
			withContainerWidthHint(566, func() { s.downloadsView(downloadsScopeAll) })
		}, 566, 260)
		settleFrames(tt)

		strataTxt := requireTextNode(t, tt, strataTitle).Bounds
		longTxt := requireTextNode(t, tt, longTitle).Bounds
		strataAct := requireRole(t, tt, ui.RoleButton, tr("downloads.polystrata.resume_install")).Bounds
		strataDis := requireRole(t, tt, ui.RoleButton, tr("downloads.action.dismiss")+" · "+strataTitle).Bounds
		qwenAct := requireRole(t, tt, ui.RoleButton, tr("downloads.action.resume")).Bounds
		qwenDis := requireRole(t, tt, ui.RoleButton, tr("downloads.action.dismiss")+" · "+longTitle).Bounds

		assertSameLine(t, "566px strata row", strataTxt, strataAct)
		assertSameLine(t, "566px qwen4 row", longTxt, qwenAct)
		assertRightAligned(t, "566px right edge", strataDis, qwenDis)
		t2Assert(t, longTxt.W >= 120 && longTxt.W < 340, "expected truncated yet readable title at 566px, got W=%.1f", longTxt.W)
		t2Assert(t, longTxt.X+longTxt.W < qwenAct.X && qwenDis.X+qwenDis.W <= 566, "566px row overflow: title=%+v dis=%+v", longTxt, qwenDis)
		dumpVisualPNG(t, tt, "loca32_zh_tight_566.png")
		t2Assert(t, tt.Hover(longTitle) == nil, "hover truncated title failed")
		settleFrames(tt)
		requireTexts(t, tt, longTitle)
	})

	t.Run("narrow_640", func(t *testing.T) {
		s := newState()
		tt := renderThemed(func() { s.renderActiveDownloadsCard(downloadsScopeAll) }, 640, 360)
		settleFrames(tt)
		dumpVisualPNG(t, tt, "loca32_zh_narrow_640.png")

		strataTxt := requireTextNode(t, tt, strataTitle).Bounds
		longTxt := requireTextNode(t, tt, longTitle).Bounds
		strataAct := requireRole(t, tt, ui.RoleButton, tr("downloads.polystrata.resume_install")).Bounds
		strataDis := requireRole(t, tt, ui.RoleButton, tr("downloads.action.dismiss")+" · "+strataTitle).Bounds
		qwenAct := requireRole(t, tt, ui.RoleButton, tr("downloads.action.resume")).Bounds
		qwenDis := requireRole(t, tt, ui.RoleButton, tr("downloads.action.dismiss")+" · "+longTitle).Bounds

		t2Assert(t, strataAct.Y >= strataTxt.Y+strataTxt.H-1, "narrow strata actions should wrap below title: title=%+v act=%+v", strataTxt, strataAct)
		t2Assert(t, qwenAct.Y >= longTxt.Y+longTxt.H-1, "narrow qwen4 actions should wrap below title: title=%+v act=%+v", longTxt, qwenAct)
		assertSameLine(t, "narrow strata action pair", strataAct, strataDis)
		assertSameLine(t, "narrow qwen4 action pair", qwenAct, qwenDis)
		assertRightAligned(t, "narrow right edge alignment", strataDis, qwenDis)
		t2Assert(t, qwenDis.X+qwenDis.W >= 640-40, "narrow actions should align to right edge, not indent left: %+v", qwenDis)
		t2Assert(t, longTxt.W >= 180, "narrow title width too small: %.1f", longTxt.W)
	})
}

func TestDownloadTaskHeaderLayoutEnglishLongActionsAndStates(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	hfOnlyURL := firstHFOnlyCatalogURL(t)
	total := int64(36 << 30)
	step2, stepTotal := 2, 4
	const (
		activeTitle = "Qwen4-35B-A3B-Uncensored-AD-Q4_K_M-ExtraLongVariantName (AtomicChat GGUF)"
		engineTitle = "llama.cpp · b5412 (Metal arm64 Release)"
		failedTitle = "DeepSeek-R1-Distill-Qwen-32B-IQ4_XS-Unsloth-Dynamic.gguf"
		cancelTitle = "Gemma-4-27B-IT-Q6_K_L-Official-Quantized.gguf"
		strataTitle = "Strata · v0.2.26 Managed Runtime"
	)

	newState := func() *viewState {
		s := readyState("engines")
		s.downloads = []core.DownloadTask{
			{
				TaskId: "dl-active", Kind: "model", DisplayName: activeTitle, OutName: "qwen4.gguf",
				SourceUrl: hfOnlyURL, ModelSource: core.DownloadSourceHuggingFace,
				State: "downloading", DownloadedBytes: 12 << 30, TotalBytes: &total,
			},
			{
				TaskId: "dl-eng-done", Kind: "engine", DisplayName: engineTitle, OutName: "llama-cpp",
				State: "done", DownloadedBytes: 48 << 20, TotalBytes: ptr(int64(48 << 20)),
			},
			{
				TaskId: "dl-failed", Kind: "model", DisplayName: failedTitle, OutName: "ds.gguf",
				SourceUrl: hfOnlyURL, ModelSource: core.DownloadSourceHuggingFace,
				State: "failed", Error: &core.ApiError{Code: "network_timeout", Message: "timed out"},
			},
			{
				TaskId: "dl-cancelled", Kind: "model", DisplayName: cancelTitle, OutName: "gemma.gguf",
				State: "cancelled", DownloadedBytes: 8 << 30, TotalBytes: &total,
			},
			{
				TaskId: "dl-strata-fail", Kind: core.ManagedStrataInstallMode, DisplayName: strataTitle, OutName: "strata",
				State: "failed", Stage: "downloading_runtime", Step: &step2, StepTotal: &stepTotal,
				Error: &core.ApiError{Code: "connection_error", Message: "connection reset"},
			},
		}
		return s
	}

	t.Run("wide_880_all_states", func(t *testing.T) {
		s := newState()
		tt := renderThemed(func() { s.renderActiveDownloadsCard(downloadsScopeAll) }, 880, 900)
		settleFrames(tt)
		dumpVisualPNG(t, tt, "loca32_en_wide_880_states.png")

		activeTxt := requireTextNode(t, tt, activeTitle).Bounds
		failedTxt := requireTextNode(t, tt, failedTitle).Bounds
		cancelTxt := requireTextNode(t, tt, cancelTitle).Bounds
		strataTxt := requireTextNode(t, tt, strataTitle).Bounds
		requireNoTexts(t, tt, engineTitle)

		cancelBtn := requireRole(t, tt, ui.RoleButton, tr("common.action.cancel_download")).Bounds
		retryBtn := requireRole(t, tt, ui.RoleButton, tr("downloads.action.recreate")).Bounds
		failedDis := requireRole(t, tt, ui.RoleButton, tr("downloads.action.dismiss")+" · "+failedTitle).Bounds
		resumeBtn := requireRole(t, tt, ui.RoleButton, tr("downloads.action.resume")).Bounds
		cancelDis := requireRole(t, tt, ui.RoleButton, tr("downloads.action.dismiss")+" · "+cancelTitle).Bounds
		strataRetry := requireRole(t, tt, ui.RoleButton, tr("downloads.polystrata.retry_install")).Bounds
		strataDis := requireRole(t, tt, ui.RoleButton, tr("downloads.action.dismiss")+" · "+strataTitle).Bounds

		assertSameLine(t, "active downloading", activeTxt, cancelBtn)
		assertSameLine(t, "failed model", failedTxt, retryBtn)
		assertSameLine(t, "cancelled model", cancelTxt, resumeBtn)
		assertSameLine(t, "failed strata", strataTxt, strataRetry)

		for _, r := range []struct {
			name string
			b    ui.Rect
		}{
			{"failed dismiss", failedDis},
			{"cancelled dismiss", cancelDis},
			{"strata dismiss", strataDis},
		} {
			assertRightAligned(t, r.name+" vs cancel", cancelBtn, r.b)
			t2Assert(t, r.b.X+r.b.W <= 880, "%s overflows 880px: %+v", r.name, r.b)
		}
		t2Assert(t, activeTxt.W >= 80 && activeTxt.X+activeTxt.W < cancelBtn.X, "active title layout invalid: title=%+v btn=%+v", activeTxt, cancelBtn)
		t2Assert(t, cancelTxt.W >= 80 && cancelTxt.X+cancelTxt.W < resumeBtn.X, "cancelled title layout invalid: title=%+v btn=%+v", cancelTxt, resumeBtn)

		requireNoTexts(t, tt, "log")
		errHeadline := requireTextNode(t, tt, tr("err.network_timeout")).Bounds
		proxyBtn := requireRole(t, tt, ui.RoleButton, trf("downloads.polystrata.proxy_hint.action_label", "taskId", "dl-failed")).Bounds
		assertSameLine(t, "error headline vs Configure Proxy", errHeadline, proxyBtn)

		t2Assert(t, tt.Click(tr("downloads.action.dismiss")+" · "+cancelTitle) == nil, "click dismiss failed")
		settleFrames(tt)
		t2Assert(t, s.isDownloadDismissed(s.downloads[3]), "expected cancelled task to be dismissed")
	})

	t.Run("narrow_640_english", func(t *testing.T) {
		s := newState()
		tt := renderThemed(func() { s.renderActiveDownloadsCard(downloadsScopeAll) }, 640, 1000)
		settleFrames(tt)

		requireNoTexts(t, tt, engineTitle)
		cancelTxt := requireTextNode(t, tt, cancelTitle).Bounds
		resumeBtn := requireRole(t, tt, ui.RoleButton, tr("downloads.action.resume")).Bounds
		cancelDis := requireRole(t, tt, ui.RoleButton, tr("downloads.action.dismiss")+" · "+cancelTitle).Bounds
		cancelBtn := requireRole(t, tt, ui.RoleButton, tr("common.action.cancel_download")).Bounds

		t2Assert(t, resumeBtn.Y >= cancelTxt.Y+cancelTxt.H-1, "narrow English button should stack below title: title=%+v btn=%+v", cancelTxt, resumeBtn)
		assertSameLine(t, "narrow English cancelled action pair", resumeBtn, cancelDis)
		assertRightAligned(t, "narrow English right edge", cancelBtn, cancelDis)
		t2Assert(t, cancelDis.X+cancelDis.W <= 640 && cancelDis.X+cancelDis.W >= 600, "narrow English actions should sit flush right: %+v", cancelDis)
	})
}

func TestRemoteDownloadRowResponsiveLayout(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	const (
		activeTitle = "Qwen4-35B-A3B-Uncensored-AD-Q4_K_M (AtomicChat GGUF)"
		failedTitle = "DeepSeek-V3-0324-UD-IQ2_XXS-00001-of-00005.gguf"
	)
	node := core.NodeSnapshot{
		Record: core.NodeRecord{NodeID: "node-remote-1", DisplayName: "Remote GPU"},
		Online: true,
	}
	dls := []core.RemoteDownloadTask{
		{
			TaskID: "rem-1", Kind: "model", Title: activeTitle,
			Source: core.DownloadSourceHuggingFace, State: "downloading",
			DownloadedBytes: 18 << 30, TotalBytes: 36 << 30, BytesPerSecond: 84 * 1024 * 1024,
		},
		{
			TaskID: "rem-2", Kind: "model", Title: failedTitle,
			Source: core.DownloadSourceHuggingFace, State: "failed",
			DownloadedBytes: 2 << 30, TotalBytes: 41 << 30,
			Error: &core.ApiError{Code: "network_timeout", Message: "timeout"},
		},
	}

	t.Run("wide_960", func(t *testing.T) {
		s := readyState("models")
		tt := renderThemed(func() { s.renderRemoteDownloadsCard(node, dls) }, 960, 340)
		settleFrames(tt)
		dumpVisualPNG(t, tt, "loca32_remote_wide_960.png")

		activeTxt := requireTextNode(t, tt, activeTitle).Bounds
		failedTxt := requireTextNode(t, tt, failedTitle).Bounds
		cancelBtn := requireRole(t, tt, ui.RoleButton, tr("common.action.cancel_download")).Bounds
		retryBtn := requireRole(t, tt, ui.RoleButton, tr("nodes.lib.dl_retry")).Bounds

		assertSameLine(t, "remote active row", activeTxt, cancelBtn)
		assertSameLine(t, "remote failed row", failedTxt, retryBtn)
		assertRightAligned(t, "remote right edge", cancelBtn, retryBtn)
		t2Assert(t, activeTxt.W >= 100 && activeTxt.X+activeTxt.W < cancelBtn.X, "remote active title crushed/overlapped: title=%+v btn=%+v", activeTxt, cancelBtn)
	})

	t.Run("full_window_880_with_sidebar", func(t *testing.T) {
		s := seedHeadlessNodesState("models", false)
		s.nodes.snapshots[1].Downloads = dls
		tt := renderThemed(s.view, 880, 960)
		settleFrames(tt)

		activeTxt := requireTextNode(t, tt, activeTitle).Bounds
		cancelBtn := requireRole(t, tt, ui.RoleButton, tr("common.action.cancel_download")).Bounds
		retryBtn := requireRole(t, tt, ui.RoleButton, tr("nodes.lib.dl_retry")).Bounds

		assertSameLine(t, "880px full-window remote active row", activeTxt, cancelBtn)
		assertRightAligned(t, "880px full-window remote right edge", cancelBtn, retryBtn)
		t2Assert(t, activeTxt.W >= 80 && activeTxt.X+activeTxt.W < cancelBtn.X, "880px full-window remote title invalid: title=%+v btn=%+v", activeTxt, cancelBtn)
	})

	t.Run("narrow_640", func(t *testing.T) {
		s := readyState("models")
		tt := renderThemed(func() { s.renderRemoteDownloadsCard(node, dls) }, 640, 720)
		settleFrames(tt)

		activeTxt := requireTextNode(t, tt, activeTitle).Bounds
		cancelBtn := requireRole(t, tt, ui.RoleButton, tr("common.action.cancel_download")).Bounds
		retryBtn := requireRole(t, tt, ui.RoleButton, tr("nodes.lib.dl_retry")).Bounds

		t2Assert(t, cancelBtn.Y >= activeTxt.Y+activeTxt.H-1, "narrow remote cancel should stack below title: title=%+v btn=%+v", activeTxt, cancelBtn)
		assertRightAligned(t, "narrow remote right edge", cancelBtn, retryBtn)
		t2Assert(t, cancelBtn.X+cancelBtn.W <= 640 && cancelBtn.X+cancelBtn.W >= 600, "narrow remote actions should sit flush right: %+v", cancelBtn)
	})
}

func auditDownloadTaskHeaderAST(rel string, fset *token.FileSet, file *ast.File) []string {
	var violations []string
	callName := func(expr ast.Expr) string {
		switch fn := expr.(type) {
		case *ast.Ident:
			return fn.Name
		case *ast.SelectorExpr:
			return fn.Sel.Name
		default:
			return ""
		}
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		fnName := fn.Name.Name
		var usesIconDot, usesLead, usesHeaderRow bool
		var leadInWrapPos, iconDotPos, slotWPos []token.Pos
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			switch callName(call.Fun) {
			case "renderDownloadIconAndDot":
				usesIconDot = true
				iconDotPos = append(iconDotPos, call.Pos())
			case "downloadTaskLead":
				usesLead = true
			case "downloadTaskHeaderRow":
				usesHeaderRow = true
			case "downloadCompletionSlotWidth", "measuredMDButtonWidth":
				slotWPos = append(slotWPos, call.Pos())
			case "hWrap", "hWrapCenter":
				for _, arg := range call.Args {
					ast.Inspect(arg, func(inner ast.Node) bool {
						if ic, ok := inner.(*ast.CallExpr); ok {
							inName := callName(ic.Fun)
							if inName == "downloadTaskLead" || inName == "renderDownloadIconAndDot" {
								leadInWrapPos = append(leadInWrapPos, ic.Pos())
							}
						}
						return true
					})
				}
			}
			return true
		})
		if usesIconDot && fnName != "downloadTaskLead" {
			for _, p := range iconDotPos {
				violations = append(violations, fmt.Sprintf("%s:%d (%s): direct renderDownloadIconAndDot forbidden; use downloadTaskLead inside downloadTaskHeaderRow (studio/internal/pages/downloads.go)", rel, fset.Position(p).Line, fnName))
			}
		}
		if usesLead && !usesHeaderRow {
			violations = append(violations, fmt.Sprintf("%s:%d (%s): downloadTaskLead must be paired with downloadTaskHeaderRow (studio/internal/pages/downloads.go)", rel, fset.Position(fn.Pos()).Line, fnName))
		}
		for _, p := range leadInWrapPos {
			violations = append(violations, fmt.Sprintf("%s:%d (%s): download task header must not be wrapped directly in hWrap/hWrapCenter; use downloadTaskHeaderRow", rel, fset.Position(p).Line, fnName))
		}
		if (usesIconDot || usesLead) && len(slotWPos) > 0 {
			for _, p := range slotWPos {
				violations = append(violations, fmt.Sprintf("%s:%d (%s): fixed action slot width helper forbidden in download task rows; let downloadTaskHeaderRow right-align actions", rel, fset.Position(p).Line, fnName))
			}
		}
	}
	return violations
}

func auditDownloadTaskHeaderDir(rootDir, relPrefix string) ([]string, error) {
	var all []string
	err := filepath.WalkDir(rootDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if shouldSkipPagesAuditDir(rootDir, path, d) {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		relPath, relErr := filepath.Rel(rootDir, path)
		if relErr != nil {
			return relErr
		}
		label := filepath.ToSlash(relPath)
		if relPrefix != "" {
			label = filepath.ToSlash(filepath.Join(relPrefix, relPath))
		}
		fset := token.NewFileSet()
		file, parseErr := parser.ParseFile(fset, path, nil, 0)
		if parseErr != nil {
			return fmt.Errorf("parse %s: %w", label, parseErr)
		}
		all = append(all, auditDownloadTaskHeaderAST(label, fset, file)...)
		return nil
	})
	return all, err
}

func TestDownloadTaskHeaderLayoutContractAST(t *testing.T) {
	t.Run("pages_package_clean", func(t *testing.T) {
		all, err := auditDownloadTaskHeaderDir(".", "studio/internal/pages")
		t2Assert(t, err == nil, "walk pages dir: %v", err)
		if len(all) > 0 {
			t.Fatalf("download task header layout contract violations:\n%s", strings.Join(all, "\n"))
		}
	})

	t.Run("rejects_legacy_hWrap_anti_pattern", func(t *testing.T) {
		const legacySample = `package pages
func legacyCard() {
	slotW := measuredMDButtonWidth("x")
	_ = slotW
	hWrap(8, func() {
		renderDownloadIconAndDot("k", "model", "h", "", "done", false, 1)
	})
}`
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, "legacy_sample.go", legacySample, 0)
		t2Assert(t, err == nil, "parse legacy sample: %v", err)
		got := auditDownloadTaskHeaderAST("legacy_sample.go", fset, file)
		t2Assert(t, len(got) >= 2, "expected AST guard to reject legacy hWrap + direct icon/slotW pattern, got: %v", got)
	})

	t.Run("catches_nested_subdir_violation", func(t *testing.T) {
		const badSample = `package subpkg
func brokenCard() {
	hWrap(8, func() {
		renderDownloadIconAndDot("k", "model", "h", "", "done", false, 1)
	})
}`
		root := t.TempDir()
		for _, rel := range []string{
			filepath.Join("subpkg", "bad.go"),
			filepath.Join("testdata", "ignored.go"),
			filepath.Join("brand_icons", "ignored.go"),
			filepath.Join("fonts", "ignored.go"),
			filepath.Join(".hidden", "ignored.go"),
		} {
			dst := filepath.Join(root, rel)
			t2Assert(t, os.MkdirAll(filepath.Dir(dst), 0o755) == nil, "mkdir %s", rel)
			t2Assert(t, os.WriteFile(dst, []byte(badSample), 0o600) == nil, "write %s", rel)
		}
		got, err := auditDownloadTaskHeaderDir(root, "")
		t2Assert(t, err == nil, "walk temp dir: %v", err)
		t2Assert(t, len(got) >= 2 && strings.Contains(got[0], "subpkg/bad.go"), "expected nested subpkg/bad.go violation, got: %v", got)
		for _, v := range got {
			t2Assert(t, !strings.Contains(v, "ignored.go"), "skipped directory should not be audited: %v", got)
		}
	})
}
