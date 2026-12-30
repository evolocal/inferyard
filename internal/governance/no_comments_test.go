package governance

import (
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func isAllowedGoDirective(text string) bool {
	for _, prefix := range []string{
		"//go:build",
		"//go:embed",
		"//go:generate",
		"//go:noinline",
		"//go:linkname",
		"//line ",
		"// +build",
	} {
		if strings.HasPrefix(text, prefix) {
			return true
		}
	}
	return false
}

func findGoCommentViolations(filename string, src []byte) ([]string, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	var violations []string
	for _, cg := range file.Comments {
		for _, c := range cg.List {
			if isAllowedGoDirective(c.Text) {
				continue
			}
			pos := fset.Position(c.Pos())
			snippet := strings.ReplaceAll(c.Text, "\n", "\\n")
			if len(snippet) > 80 {
				snippet = snippet[:80] + "..."
			}
			violations = append(violations, fmt.Sprintf("%s:%d: %s", filename, pos.Line, snippet))
		}
	}
	return violations, nil
}

func collectRepoGoFiles(t *testing.T, root string) []string {
	t.Helper()
	var files []string
	embedFile := filepath.Join(root, "assets_embed.go")
	if _, err := os.Stat(embedFile); err == nil {
		files = append(files, "assets_embed.go")
	}
	for _, dir := range []string{"cmd", "internal", "studio"} {
		base := filepath.Join(root, dir)
		err := filepath.WalkDir(base, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			rel, relErr := filepath.Rel(root, p)
			if relErr != nil {
				return relErr
			}
			relSlash := filepath.ToSlash(rel)
			if d.IsDir() {
				if relSlash == "studio/build" || relSlash == "studio/dist" || strings.HasPrefix(d.Name(), ".") {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.HasSuffix(d.Name(), ".go") {
				files = append(files, relSlash)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
	slices.Sort(files)
	return files
}

func TestGoCommentScannerSelfTest(t *testing.T) {
	badSrc := []byte("package sample\n\n// hello\nfunc f() int {\n\t/* block */\n\treturn 1\n}\n")
	bad, err := findGoCommentViolations("bad.go", badSrc)
	if err != nil {
		t.Fatalf("parse badSrc: %v", err)
	}
	if len(bad) != 2 {
		t.Fatalf("expected 2 comment violations, got %d: %v", len(bad), bad)
	}

	goodSrc := []byte("//go:build linux\n// +build linux\n\npackage sample\n\nimport _ \"embed\"\n\n//go:embed data.txt\nvar data string\n\n//line virtual.go:42\nconst url = \"https://example.com\"\nconst raw = `/* not a comment */ // also not`\n")
	good, err := findGoCommentViolations("good.go", goodSrc)
	if err != nil {
		t.Fatalf("parse goodSrc: %v", err)
	}
	if len(good) != 0 {
		t.Fatalf("expected 0 comment violations for directives and strings, got %v", good)
	}
}

func findSwiftCommentViolations(filename string, src []byte) []string {
	var violations []string
	n := len(src)
	i, line := 0, 1
	addViolation := func(startLine int, raw []byte) {
		snippet := strings.ReplaceAll(string(raw), "\n", "\\n")
		if len(snippet) > 80 {
			snippet = snippet[:80] + "..."
		}
		violations = append(violations, fmt.Sprintf("%s:%d: %s", filename, startLine, snippet))
	}
	for i < n {
		ch := src[i]
		if ch == '\n' {
			line++
			i++
			continue
		}
		if ch == '#' || ch == '"' {
			j, hashes := i, 0
			for j < n && src[j] == '#' {
				hashes++
				j++
			}
			if j < n && src[j] == '"' {
				esc := "\\" + strings.Repeat("#", hashes)
				if j+2 < n && src[j+1] == '"' && src[j+2] == '"' {
					i = j + 3
					endTok := `"""` + strings.Repeat("#", hashes)
					for i < n {
						if strings.HasPrefix(string(src[i:min(n, i+len(endTok))]), endTok) {
							i += len(endTok)
							break
						}
						if strings.HasPrefix(string(src[i:min(n, i+len(esc))]), esc) && i+len(esc) < n {
							if src[i+len(esc)] == '\n' {
								line++
							}
							i += len(esc) + 1
							continue
						}
						if src[i] == '\n' {
							line++
						}
						i++
					}
					continue
				}
				i = j + 1
				endTok := `"` + strings.Repeat("#", hashes)
				for i < n {
					if strings.HasPrefix(string(src[i:min(n, i+len(endTok))]), endTok) {
						i += len(endTok)
						break
					}
					if strings.HasPrefix(string(src[i:min(n, i+len(esc))]), esc) && i+len(esc) < n {
						if src[i+len(esc)] == '\n' {
							line++
						}
						i += len(esc) + 1
						continue
					}
					if src[i] == '\n' {
						line++
						i++
						break
					}
					i++
				}
				continue
			}
			if ch == '#' {
				i++
				continue
			}
		}
		if ch == '/' && i+1 < n && src[i+1] == '/' {
			start, startLine := i, line
			for i < n && src[i] != '\n' {
				i++
			}
			addViolation(startLine, src[start:i])
			continue
		}
		if ch == '/' && i+1 < n && src[i+1] == '*' {
			start, startLine, depth := i, line, 1
			i += 2
			for i < n && depth > 0 {
				if src[i] == '/' && i+1 < n && src[i+1] == '*' {
					depth++
					i += 2
				} else if src[i] == '*' && i+1 < n && src[i+1] == '/' {
					depth--
					i += 2
				} else {
					if src[i] == '\n' {
						line++
					}
					i++
				}
			}
			addViolation(startLine, src[start:i])
			continue
		}
		i++
	}
	return violations
}

func collectRepoSwiftFiles(t *testing.T, root string) []string {
	t.Helper()
	var files []string
	base := filepath.Join(root, "studio")
	err := filepath.WalkDir(base, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, relErr := filepath.Rel(root, p)
		if relErr != nil {
			return relErr
		}
		relSlash := filepath.ToSlash(rel)
		if d.IsDir() {
			if relSlash == "studio/build" || relSlash == "studio/dist" || strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(d.Name(), ".swift") {
			files = append(files, relSlash)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk studio for swift files: %v", err)
	}
	slices.Sort(files)
	return files
}

func TestSwiftCommentScannerSelfTest(t *testing.T) {
	badSrc := []byte("import XCTest\n// line\n/// doc\nlet x = /* outer /* inner */ */ 1\n")
	if got := findSwiftCommentViolations("bad.swift", badSrc); len(got) != 3 {
		t.Fatalf("expected 3 swift comment violations, got %d: %v", len(got), got)
	}
	goodSrc := []byte("let u = \"https://example.com\"\nlet r = #\"http://[^/\\s]+:(\\d+)/\"#\nlet m = \"\"\"\n// inside multiline string\n/* also string */\n\"\"\"\n")
	if got := findSwiftCommentViolations("good.swift", goodSrc); len(got) != 0 {
		t.Fatalf("expected 0 swift comment violations for strings, got %v", got)
	}
}

func TestNoSwiftCommentsInRepository(t *testing.T) {
	root := repoRoot(t)
	files := collectRepoSwiftFiles(t, root)
	if len(files) == 0 {
		t.Fatal("no Swift files found")
	}
	var allViolations []string
	for _, rel := range files {
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		allViolations = append(allViolations, findSwiftCommentViolations(rel, raw)...)
	}
	if len(allViolations) > 0 {
		limit := min(len(allViolations), 40)
		t.Fatalf("found %d prohibited Swift comments (showing %d):\n%s", len(allViolations), limit, strings.Join(allViolations[:limit], "\n"))
	}
}

func TestNoGoCommentsInRepository(t *testing.T) {
	root := repoRoot(t)
	files := collectRepoGoFiles(t, root)
	if len(files) == 0 {
		t.Fatal("no Go files found")
	}
	var allViolations []string
	for _, rel := range files {
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		vs, err := findGoCommentViolations(rel, raw)
		if err != nil {
			t.Fatalf("parse %s: %v", rel, err)
		}
		allViolations = append(allViolations, vs...)
	}
	if len(allViolations) > 0 {
		limit := min(len(allViolations), 40)
		t.Fatalf("found %d prohibited Go comments (showing %d):\n%s", len(allViolations), limit, strings.Join(allViolations[:limit], "\n"))
	}
}
