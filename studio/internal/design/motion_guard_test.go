package design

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

type designGuardFile struct {
	rel string
	src []byte
}

type parsedDesignFile struct {
	rel  string
	fset *token.FileSet
	file *ast.File
}

func unwrapCallFuncName(fun ast.Expr) (name, pkg string) {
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

func typeExprHasUIElement(expr ast.Expr, elementTypes map[string]bool) bool {
	if expr == nil {
		return false
	}
	found := false
	ast.Inspect(expr, func(n ast.Node) bool {
		if found || n == nil {
			return false
		}
		switch t := n.(type) {
		case *ast.FuncType:
			return false
		case *ast.SelectorExpr:
			if id, ok := t.X.(*ast.Ident); ok && id.Name == "ui" && t.Sel.Name == "Element" {
				found = true
				return false
			}
		case *ast.Ident:
			if elementTypes[t.Name] {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

// walkSyncCalls visits synchronously executed CallExprs inside root,
// skipping stored FuncLits unless immediately invoked.
func walkSyncCalls(root ast.Node, visit func(*ast.CallExpr) bool) {
	var walk func(ast.Node) bool
	walk = func(n ast.Node) bool {
		if n == nil {
			return true
		}
		keepGoing := true
		ast.Inspect(n, func(cur ast.Node) bool {
			if cur == nil || !keepGoing {
				return false
			}
			switch v := cur.(type) {
			case *ast.FuncLit:
				if cur != n {
					return false
				}
			case *ast.CallExpr:
				if fl, ok := v.Fun.(*ast.FuncLit); ok {
					for _, arg := range v.Args {
						if !walk(arg) {
							keepGoing = false
							return false
						}
					}
					if !walk(fl.Body) {
						keepGoing = false
					}
					return false
				}
				if !visit(v) {
					keepGoing = false
					return false
				}
			}
			return true
		})
		return keepGoing
	}
	walk(root)
}

func scanDesignRebuildGuardrails(inputs []designGuardFile) ([]string, error) {
	parsed := make([]parsedDesignFile, 0, len(inputs))
	structDecls := map[string]*ast.StructType{}
	funcCalls := map[string][]string{}

	for _, in := range inputs {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, in.rel, in.src, 0)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", in.rel, err)
		}
		parsed = append(parsed, parsedDesignFile{rel: in.rel, fset: fset, file: file})
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.GenDecl:
				if d.Tok != token.TYPE {
					continue
				}
				for _, spec := range d.Specs {
					if ts, ok := spec.(*ast.TypeSpec); ok {
						if st, ok := ts.Type.(*ast.StructType); ok {
							structDecls[ts.Name.Name] = st
						}
					}
				}
			case *ast.FuncDecl:
				if d.Recv == nil && d.Body != nil {
					var callees []string
					walkSyncCalls(d.Body, func(c *ast.CallExpr) bool {
						if name, _ := unwrapCallFuncName(c.Fun); name != "" {
							callees = append(callees, name)
						}
						return true
					})
					funcCalls[d.Name.Name] = callees
				}
			}
		}
	}

	elementTypes := map[string]bool{}
	for changed := true; changed; {
		changed = false
		for name, st := range structDecls {
			if !elementTypes[name] && typeExprHasUIElement(st, elementTypes) {
				elementTypes[name], changed = true, true
			}
		}
	}

	reentrantFuncs := map[string]bool{"windowState": true, "AccentFor": true}
	for changed := true; changed; {
		changed = false
		for fn, callees := range funcCalls {
			if reentrantFuncs[fn] {
				continue
			}
			for _, callee := range callees {
				if reentrantFuncs[callee] {
					reentrantFuncs[fn], changed = true, true
					break
				}
			}
		}
	}

	var violations []string
	for _, pf := range parsed {
		violations = append(violations, checkDesignFile(pf, elementTypes, reentrantFuncs)...)
	}
	return violations, nil
}

func checkDesignFile(pf parsedDesignFile, elementTypes, reentrantFuncs map[string]bool) []string {
	var violations []string
	ast.Inspect(pf.file, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && (id.Name == "deleteCurrentWindowStateOnCleanup" || id.Name == "deleteWindowState") {
			violations = append(violations, fmt.Sprintf(
				"%s:%d: forbidden %s; use stable semantic keys in windowState instead of transient cleanup-deleted keys",
				pf.rel, pf.fset.Position(id.Pos()).Line, id.Name,
			))
		}
		return true
	})

	for _, decl := range pf.file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		localTypes := map[string]ast.Expr{}
		localClosures := map[string]*ast.FuncLit{}
		localEmptyStr := map[string]bool{}
		if fn.Type.Params != nil {
			for _, field := range fn.Type.Params.List {
				for _, name := range field.Names {
					localTypes[name.Name] = field.Type
				}
			}
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.ValueSpec:
				for i, name := range node.Names {
					if node.Type != nil {
						localTypes[name.Name] = node.Type
					}
					if i < len(node.Values) {
						recordLocalBinding(name.Name, node.Values[i], localTypes, localClosures, localEmptyStr)
					}
				}
			case *ast.AssignStmt:
				for i, lhs := range node.Lhs {
					if id, ok := lhs.(*ast.Ident); ok && i < len(node.Rhs) {
						recordLocalBinding(id.Name, node.Rhs[i], localTypes, localClosures, localEmptyStr)
					}
				}
			case *ast.CallExpr:
				name, pkg := unwrapCallFuncName(node.Fun)
				line := pf.fset.Position(node.Pos()).Line
				switch {
				case name == "windowState" && pkg == "":
					if len(node.Args) >= 1 && exprIsUIElementKey(node.Args[0], elementTypes, localTypes) {
						violations = append(violations, fmt.Sprintf(
							"%s:%d: windowState key contains transient ui.Element; key windowState by a stable semantic string or struct without ui.Element",
							pf.rel, line,
						))
					}
					if len(node.Args) >= 2 {
						violations = append(violations, checkWindowStateInit(pf, node.Args[1], localClosures, reentrantFuncs)...)
					}
				case name == "BeginStaggerListKeyed":
					if len(node.Args) >= 1 && isEmptyStringKeyExpr(node.Args[0], localEmptyStr) {
						violations = append(violations, fmt.Sprintf(
							"%s:%d: BeginStaggerListKeyed called with empty key; pass a non-empty stable key",
							pf.rel, line,
						))
					}
				}
			}
			return true
		})
	}
	return violations
}

func recordLocalBinding(name string, rhs ast.Expr, localTypes map[string]ast.Expr, localClosures map[string]*ast.FuncLit, localEmptyStr map[string]bool) {
	switch v := rhs.(type) {
	case *ast.FuncLit:
		localClosures[name] = v
	case *ast.CompositeLit:
		if v.Type != nil {
			localTypes[name] = v.Type
		}
	case *ast.UnaryExpr:
		if v.Op == token.AND {
			if cl, ok := v.X.(*ast.CompositeLit); ok && cl.Type != nil {
				localTypes[name] = cl.Type
			}
		}
	case *ast.BasicLit:
		if v.Kind == token.STRING {
			if unq, err := strconv.Unquote(v.Value); err == nil && strings.TrimSpace(unq) == "" {
				localEmptyStr[name] = true
			}
		}
	}
}

func exprIsUIElementKey(expr ast.Expr, elementTypes map[string]bool, localTypes map[string]ast.Expr) bool {
	for {
		switch e := expr.(type) {
		case *ast.ParenExpr:
			expr = e.X
		case *ast.UnaryExpr:
			if e.Op == token.AND {
				expr = e.X
				continue
			}
			return false
		case *ast.CompositeLit:
			return typeExprHasUIElement(e.Type, elementTypes)
		case *ast.CallExpr:
			return typeExprHasUIElement(e.Fun, elementTypes)
		case *ast.Ident:
			return typeExprHasUIElement(localTypes[e.Name], elementTypes)
		default:
			return false
		}
	}
}

func checkWindowStateInit(pf parsedDesignFile, initArg ast.Expr, localClosures map[string]*ast.FuncLit, reentrantFuncs map[string]bool) []string {
	findHit := func(body ast.Node) (string, int, bool) {
		var hit string
		var line int
		walkSyncCalls(body, func(c *ast.CallExpr) bool {
			if name, _ := unwrapCallFuncName(c.Fun); reentrantFuncs[name] {
				hit, line = name, pf.fset.Position(c.Pos()).Line
				return false
			}
			return true
		})
		return hit, line, hit != ""
	}
	switch arg := initArg.(type) {
	case *ast.FuncLit:
		if callee, line, ok := findHit(arg.Body); ok {
			return []string{fmt.Sprintf(
				"%s:%d: windowState init closure calls %s reentrantly while ctxStateBucket.mu is held; hoist the read before calling windowState",
				pf.rel, line, callee,
			)}
		}
	case *ast.Ident:
		if fl, ok := localClosures[arg.Name]; ok {
			if callee, line, ok := findHit(fl.Body); ok {
				return []string{fmt.Sprintf(
					"%s:%d: windowState init closure %s calls %s reentrantly while ctxStateBucket.mu is held; hoist the read before calling windowState",
					pf.rel, line, arg.Name, callee,
				)}
			}
		} else if reentrantFuncs[arg.Name] {
			return []string{fmt.Sprintf(
				"%s:%d: windowState init function %s calls windowState/AccentFor reentrantly while ctxStateBucket.mu is held",
				pf.rel, pf.fset.Position(arg.Pos()).Line, arg.Name,
			)}
		}
	}
	return nil
}

func isEmptyStringKeyExpr(expr ast.Expr, localEmptyStr map[string]bool) bool {
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			unq, err := strconv.Unquote(e.Value)
			return err == nil && strings.TrimSpace(unq) == ""
		}
	case *ast.Ident:
		return localEmptyStr[e.Name]
	}
	return false
}

func TestDesignRebuildGuardrails(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("failed to resolve caller path")
	}
	designDir := filepath.Dir(thisFile)
	repoRoot := filepath.Join(designDir, "..", "..", "..")
	entries, err := os.ReadDir(designDir)
	if err != nil {
		t.Fatalf("read dir %s: %v", designDir, err)
	}
	var inputs []designGuardFile
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".go") || strings.HasSuffix(ent.Name(), "_test.go") {
			continue
		}
		full := filepath.Join(designDir, ent.Name())
		src, err := os.ReadFile(full)
		if err != nil {
			t.Fatalf("read %s: %v", ent.Name(), err)
		}
		rel, err := filepath.Rel(repoRoot, full)
		if err != nil {
			t.Fatalf("rel %s: %v", ent.Name(), err)
		}
		inputs = append(inputs, designGuardFile{rel: filepath.ToSlash(rel), src: src})
	}
	if len(inputs) == 0 {
		t.Fatal("expected to scan design Go source files, scanned 0")
	}
	violations, err := scanDesignRebuildGuardrails(inputs)
	if err != nil {
		t.Fatalf("scanDesignRebuildGuardrails failed: %v", err)
	}
	if len(violations) > 0 {
		t.Fatalf("found %d design rebuild guardrail violation(s):\n%s", len(violations), strings.Join(violations, "\n"))
	}
}

func TestDesignRebuildGuardrailsRejectViolations(t *testing.T) {
	cases := []struct {
		name string
		rel  string
		src  string
		want int
	}{
		{
			name: "rejects_deleteCurrentWindowStateOnCleanup",
			rel:  "bad_cleanup.go",
			src:  `package design; func bad(k any) { deleteCurrentWindowStateOnCleanup(k) }`,
			want: 1,
		},
		{
			name: "rejects_windowState_element_struct_key",
			rel:  "bad_key.go",
			src: `package design
import "github.com/egoist/mygo/ui"
type badSlotKey struct { host ui.Element }
type nestedBadKey struct { inner badSlotKey }
func bad(el ui.Element) {
	_ = windowState(badSlotKey{host: el}, func() int { return 0 })
	k := nestedBadKey{inner: badSlotKey{host: el}}
	_ = windowState(k, func() int { return 0 })
	_ = windowState(struct{ target ui.Element }{target: el}, func() int { return 0 })
	_ = windowState(el, func() int { return 0 })
}`,
			want: 4,
		},
		{
			name: "rejects_reentrant_windowState_init",
			rel:  "bad_reentrant.go",
			src: `package design
func helperReadsAccent() string { return AccentFor() }
func namedInit() string { return AccentFor() }
func bad() {
	_ = windowState("k1", func() int { _ = windowState("nested", func() int { return 1 }); return 0 })
	_ = windowState("k2", func() string { return AccentFor() })
	initLocal := func() string { return helperReadsAccent() }
	_ = windowState("k3", initLocal)
	_ = windowState("k4", namedInit)
}`,
			want: 4,
		},
		{
			name: "rejects_empty_BeginStaggerListKeyed_key",
			rel:  "bad_stagger.go",
			src: `package design
func bad() {
	_ = BeginStaggerListKeyed("", 8)
	_ = BeginStaggerListKeyed("   ", 8)
	empty := ""
	_ = BeginStaggerListKeyed(empty, 8)
}`,
			want: 3,
		},
		{
			name: "accepts_hoisted_accent_and_semantic_keys",
			rel:  "good.go",
			src: `package design
type goodKey struct { id string }
func good() {
	accent := AccentFor()
	initLocal := func() string { return accent }
	_ = windowState(goodKey{id: "stable"}, initLocal)
	_ = BeginStaggerListKeyed("stable-list", 8)
}`,
			want: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hits, err := scanDesignRebuildGuardrails([]designGuardFile{{rel: tc.rel, src: []byte(tc.src)}})
			if err != nil {
				t.Fatalf("unexpected parse error: %v", err)
			}
			if len(hits) != tc.want {
				t.Fatalf("got %d violations, want %d: %v", len(hits), tc.want, hits)
			}
		})
	}
}
