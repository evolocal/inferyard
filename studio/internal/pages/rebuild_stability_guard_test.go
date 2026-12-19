package pages

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

type pagesGuardFile struct {
	rel string
	src []byte
}
type afterTimerAllowKey struct{ file, funcName, callee string }
type bareOverlayAllowKey struct{ file, funcName string }

// Strict allowlist for 1-shot terminal transitions in After(...) timer callbacks.
// ZERO entries are allowed for notify, notifyActiveView, updateView, or updateViewIfActive.
var afterTimerNotifyAllowlist = map[afterTimerAllowKey]string{
	{file: "nodes_dialog.go", funcName: "pairingStatusStrip", callee: "notifyAsync"}: "1-shot pairing expiry transitions dialog to expired state; never ticks periodically",
}

// Strict allowlist for bare ui.Overlay(...) calls in studio/internal/pages/.
var bareOverlayAllowlist = map[bareOverlayAllowKey]string{
	{file: "notifications_stack.go", funcName: "studioNotifications"}: "single guarded notification stack overlay backed by notifOverlayState.tick and enteredKeys",
}

var (
	forbiddenAfterNotifyCalls = map[string]bool{
		"notify": true, "notifyActiveView": true, "notifyAsync": true,
		"updateView": true, "updateViewIfActive": true, "runOnUI": true,
	}
	staggerKeyedFuncs         = map[string]bool{"staggerColumn": true, "beginStaggerList": true, "BeginStaggerListKeyed": true}
	forbiddenDraftTargetFuncs = map[string]bool{
		"drawer": true, "studioSelect": true, "studioSelectField": true,
		"selectFieldStableHint": true, "renderStudioSelect": true, "studioPopover": true,
	}
)

func unwrapPagesCallName(fun ast.Expr) (name, pkg string) {
	for {
		switch e := fun.(type) {
		case *ast.IndexExpr:
			fun = e.X
		case *ast.IndexListExpr:
			fun = e.X
		case *ast.ParenExpr:
			fun = e.X
		case *ast.Ident:
			return e.Name, ""
		case *ast.SelectorExpr:
			if xid, ok := e.X.(*ast.Ident); ok {
				return e.Sel.Name, xid.Name
			}
			return e.Sel.Name, ""
		default:
			return "", ""
		}
	}
}

func unquoteStringLit(expr ast.Expr) (string, bool) {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	return s, err == nil
}

func isEmptyStringLiteralExpr(expr ast.Expr, emptyVars map[string]bool) bool {
	if s, ok := unquoteStringLit(expr); ok {
		return strings.TrimSpace(s) == ""
	}
	id, ok := expr.(*ast.Ident)
	return ok && emptyVars[id.Name]
}

func exprUsesSettingDraft(expr ast.Expr, draftVars map[string]bool) bool {
	found := false
	ast.Inspect(expr, func(n ast.Node) bool {
		if found || n == nil {
			return false
		}
		switch v := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			if name, _ := unwrapPagesCallName(v.Fun); name == "bindSettingDraft" {
				found = true
				return false
			}
		case *ast.Ident:
			if draftVars[v.Name] {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

type pagesScanResult struct {
	violations      []string
	afterAllowHits  map[afterTimerAllowKey]int
	overlayAllowHit map[bareOverlayAllowKey]int
}

func scanPagesRebuildGuardrails(files []pagesGuardFile) (pagesScanResult, error) {
	res := pagesScanResult{
		afterAllowHits:  map[afterTimerAllowKey]int{},
		overlayAllowHit: map[bareOverlayAllowKey]int{},
	}
	for _, in := range files {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, in.rel, in.src, 0)
		if err != nil {
			return res, fmt.Errorf("parse %s: %w", in.rel, err)
		}
		base := filepath.Base(in.rel)
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
				scanPagesFunc(fset, in.rel, base, fn, &res)
			}
		}
	}
	return res, nil
}

func scanPagesFunc(fset *token.FileSet, rel, base string, fn *ast.FuncDecl, res *pagesScanResult) {
	fnName := fn.Name.Name
	localClosures := map[*ast.Object][]*ast.FuncLit{}
	emptyVars, draftVars := map[string]bool{}, map[string]bool{}
	recordLocal := func(id *ast.Ident, rhs ast.Expr) {
		switch v := rhs.(type) {
		case *ast.FuncLit:
			if id.Obj != nil {
				localClosures[id.Obj] = append(localClosures[id.Obj], v)
			}
		case *ast.BasicLit:
			if s, ok := unquoteStringLit(v); ok && strings.TrimSpace(s) == "" {
				emptyVars[id.Name] = true
			}
		case *ast.CallExpr:
			if cname, _ := unwrapPagesCallName(v.Fun); cname == "bindSettingDraft" {
				draftVars[id.Name] = true
			}
		}
	}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.ValueSpec:
			for i, name := range node.Names {
				if i < len(node.Values) {
					recordLocal(name, node.Values[i])
				}
			}
		case *ast.AssignStmt:
			for i, lhs := range node.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && i < len(node.Rhs) {
					recordLocal(id, node.Rhs[i])
				}
			}
		}
		return true
	})

	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.CompositeLit:
			if sel, ok := node.Type.(*ast.SelectorExpr); ok {
				if xid, ok := sel.X.(*ast.Ident); ok && xid.Name == "design" && sel.Sel.Name == "Entrance" {
					res.violations = append(res.violations, fmt.Sprintf(
						"%s:%d: forbidden direct design.Entrance{...} in %s; use guarded design helpers (beginViewSwapKeyed, beginStaggerList, componentFoldKeyed, OverlayHost)",
						rel, fset.Position(node.Pos()).Line, fnName,
					))
				}
			}
		case *ast.CallExpr:
			name, pkg := unwrapPagesCallName(node.Fun)
			line := fset.Position(node.Pos()).Line
			if sel, ok := node.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "After" && len(node.Args) >= 2 {
				inspectAfterCallback(fset, rel, base, fnName, node.Args[1], localClosures, map[*ast.Object]bool{}, res)
			}
			if pkg == "ui" && name == "Loop" {
				res.violations = append(res.violations, fmt.Sprintf(
					"%s:%d: forbidden ui.Loop(...) in %s; derive phase from wall-clock p.Now().UnixMilli() %% period in Draw + p.RepaintNext()",
					rel, line, fnName,
				))
			}
			if pkg == "ui" && name == "Overlay" {
				key := bareOverlayAllowKey{file: base, funcName: fnName}
				if _, ok := bareOverlayAllowlist[key]; ok {
					res.overlayAllowHit[key]++
				} else {
					res.violations = append(res.violations, fmt.Sprintf(
						"%s:%d: forbidden bare ui.Overlay(...) in %s; use design.OverlayHost (studioDialog, drawer, studioPopover)",
						rel, line, fnName,
					))
				}
			}
			if staggerKeyedFuncs[name] && len(node.Args) >= 1 && isEmptyStringLiteralExpr(node.Args[0], emptyVars) {
				res.violations = append(res.violations, fmt.Sprintf(
					"%s:%d: %s called with empty key in %s; pass a non-empty stable key", rel, line, name, fnName,
				))
			}
			if forbiddenDraftTargetFuncs[name] {
				for _, arg := range node.Args {
					if exprUsesSettingDraft(arg, draftVars) {
						res.violations = append(res.violations, fmt.Sprintf(
							"%s:%d: bindSettingDraft(...) passed to %s() in %s; use a stable state pointer or window-scoped *ui.Signal[T]",
							rel, line, name, fnName,
						))
						break
					}
				}
			}
		}
		return true
	})
}

func inspectAfterCallback(
	fset *token.FileSet, rel, base, fnName string, cb ast.Expr,
	localClosures map[*ast.Object][]*ast.FuncLit, visited map[*ast.Object]bool, res *pagesScanResult,
) {
	var bodies []ast.Node
	switch v := cb.(type) {
	case *ast.FuncLit:
		bodies = append(bodies, v.Body)
	case *ast.Ident:
		if v.Obj != nil {
			if fls, ok := localClosures[v.Obj]; ok {
				if visited[v.Obj] {
					return
				}
				visited[v.Obj] = true
				for _, fl := range fls {
					bodies = append(bodies, fl.Body)
				}
			}
		}
	}
	if len(bodies) == 0 {
		if name, _ := unwrapPagesCallName(cb); forbiddenAfterNotifyCalls[name] {
			key := afterTimerAllowKey{file: base, funcName: fnName, callee: name}
			if _, ok := afterTimerNotifyAllowlist[key]; ok {
				res.afterAllowHits[key]++
			} else {
				res.violations = append(res.violations, fmt.Sprintf(
					"%s:%d: After(...) callback in %s calls global %s(); use liveElapsedSignal or a local *ui.Signal[T] instead",
					rel, fset.Position(cb.Pos()).Line, fnName, name,
				))
			}
		}
		return
	}
	for _, body := range bodies {
		ast.Inspect(body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if id, ok := call.Fun.(*ast.Ident); ok && id.Obj != nil && len(localClosures[id.Obj]) > 0 {
				if !visited[id.Obj] {
					inspectAfterCallback(fset, rel, base, fnName, id, localClosures, visited, res)
				}
				return true
			}
			if name, _ := unwrapPagesCallName(call.Fun); forbiddenAfterNotifyCalls[name] {
				key := afterTimerAllowKey{file: base, funcName: fnName, callee: name}
				if _, ok := afterTimerNotifyAllowlist[key]; ok {
					res.afterAllowHits[key]++
				} else {
					res.violations = append(res.violations, fmt.Sprintf(
						"%s:%d: After(...) callback in %s calls global %s(); use liveElapsedSignal or a local *ui.Signal[T] instead",
						rel, fset.Position(call.Pos()).Line, fnName, name,
					))
				}
				return true
			}
			return true
		})
	}
}

func extractClassifiedCoreEvents(feedbackSrc []byte) (map[string]bool, error) {
	file, err := parser.ParseFile(token.NewFileSet(), "dashboard_feedback.go", feedbackSrc, 0)
	if err != nil {
		return nil, err
	}
	classified := map[string]bool{}
	addStr := func(expr ast.Expr) {
		if s, ok := unquoteStringLit(expr); ok {
			classified[s] = true
		}
	}
	for _, decl := range file.Decls {
		if gd, ok := decl.(*ast.GenDecl); ok {
			ast.Inspect(gd, func(n ast.Node) bool {
				vs, ok := n.(*ast.ValueSpec)
				if !ok || len(vs.Names) == 0 || vs.Names[0].Name != "staticEventRefreshMasks" || len(vs.Values) == 0 {
					return true
				}
				ast.Inspect(vs.Values[0], func(inner ast.Node) bool {
					if kv, ok := inner.(*ast.KeyValueExpr); ok {
						addStr(kv.Key)
					}
					return true
				})
				return false
			})
		} else if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "refreshMaskForEvent" && fn.Body != nil {
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if be, ok := n.(*ast.BinaryExpr); ok && be.Op == token.EQL {
					addStr(be.Y)
				} else if cc, ok := n.(*ast.CaseClause); ok {
					for _, expr := range cc.List {
						addStr(expr)
					}
				}
				return true
			})
		}
	}
	return classified, nil
}

func scanCoreBusPublishClassification(coreFiles []pagesGuardFile, classified map[string]bool) ([]string, int, error) {
	var violations []string
	totalCalls := 0
	for _, in := range coreFiles {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, in.rel, in.src, 0)
		if err != nil {
			return nil, totalCalls, fmt.Errorf("parse %s: %w", in.rel, err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Publish" {
				return true
			}
			isBus := false
			switch x := sel.X.(type) {
			case *ast.SelectorExpr:
				isBus = x.Sel.Name == "Bus"
			case *ast.Ident:
				isBus = x.Name == "bus" || x.Name == "Bus"
			}
			if !isBus {
				return true
			}
			totalCalls++
			ev, ok := unquoteStringLit(call.Args[0])
			if !ok {
				violations = append(violations, fmt.Sprintf("%s:%d: Bus.Publish must pass a string literal event name", in.rel, fset.Position(call.Pos()).Line))
			} else if !classified[ev] {
				violations = append(violations, fmt.Sprintf("%s:%d: Bus.Publish(%q, ...) is missing from staticEventRefreshMasks / refreshMaskForEvent in studio/internal/pages/dashboard_feedback.go", in.rel, fset.Position(call.Pos()).Line, ev))
			}
			return true
		})
	}
	return violations, totalCalls, nil
}

func readNonTestGoFiles(repoRoot, dir string) ([]pagesGuardFile, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []pagesGuardFile
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".go") || strings.HasSuffix(ent.Name(), "_test.go") {
			continue
		}
		full := filepath.Join(dir, ent.Name())
		src, err := os.ReadFile(full)
		if err != nil {
			return nil, err
		}
		rel, err := filepath.Rel(repoRoot, full)
		if err != nil {
			return nil, err
		}
		out = append(out, pagesGuardFile{rel: filepath.ToSlash(rel), src: src})
	}
	return out, nil
}

func TestPagesRebuildGuardrails(t *testing.T) {
	for k, reason := range afterTimerNotifyAllowlist {
		if k.callee != "notifyAsync" || strings.TrimSpace(reason) == "" {
			t.Fatalf("invalid afterTimerNotifyAllowlist entry %+v (only documented 1-shot notifyAsync allowed)", k)
		}
	}
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("failed to resolve caller path")
	}
	pagesDir := filepath.Dir(thisFile)
	repoRoot := filepath.Join(pagesDir, "..", "..", "..")
	pagesFiles, err := readNonTestGoFiles(repoRoot, pagesDir)
	if err != nil || len(pagesFiles) == 0 {
		t.Fatalf("read pages dir: len=%d err=%v", len(pagesFiles), err)
	}
	res, err := scanPagesRebuildGuardrails(pagesFiles)
	if err != nil {
		t.Fatalf("scanPagesRebuildGuardrails failed: %v", err)
	}
	feedbackSrc, err := os.ReadFile(filepath.Join(pagesDir, "dashboard_feedback.go"))
	if err != nil {
		t.Fatalf("read dashboard_feedback.go: %v", err)
	}
	classified, err := extractClassifiedCoreEvents(feedbackSrc)
	if err != nil || len(classified) == 0 {
		t.Fatalf("extractClassifiedCoreEvents: len=%d err=%v", len(classified), err)
	}
	coreFiles, err := readNonTestGoFiles(repoRoot, filepath.Join(repoRoot, "studio", "internal", "core"))
	if err != nil {
		t.Fatalf("read core dir: %v", err)
	}
	busHits, totalPublishes, err := scanCoreBusPublishClassification(coreFiles, classified)
	if err != nil || totalPublishes == 0 {
		t.Fatalf("scanCoreBusPublishClassification: total=%d err=%v", totalPublishes, err)
	}
	res.violations = append(res.violations, busHits...)
	for k := range afterTimerNotifyAllowlist {
		if res.afterAllowHits[k] == 0 {
			res.violations = append(res.violations, fmt.Sprintf("stale afterTimerNotifyAllowlist entry %+v had 0 matches", k))
		}
	}
	for k := range bareOverlayAllowlist {
		if res.overlayAllowHit[k] == 0 {
			res.violations = append(res.violations, fmt.Sprintf("stale bareOverlayAllowlist entry %+v had 0 matches", k))
		}
	}
	if len(res.violations) > 0 {
		t.Fatalf("found %d pages rebuild guardrail violation(s):\n%s", len(res.violations), strings.Join(res.violations, "\n"))
	}
}
