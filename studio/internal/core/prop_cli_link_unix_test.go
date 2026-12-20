//go:build !windows

package core

import (
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"pgregory.net/rapid"
)

// unescapeDoubleQuoted parses a double-quoted shell argument using POSIX/fish
// double-quote rules (matching escapeDoubleQuotedShellArg) and fails if an
// unescaped quote, command substitution, or variable expansion can break out.
func unescapeDoubleQuoted(raw string, isFish bool) (string, bool) {
	var b strings.Builder
	for i := 0; i < len(raw); {
		ch := raw[i]
		if ch == '"' || ch == '$' {
			return "", false
		}
		if !isFish && ch == '`' {
			return "", false
		}
		if ch == '\\' {
			if i+1 >= len(raw) {
				return "", false
			}
			next := raw[i+1]
			switch next {
			case '\\', '"', '$':
				b.WriteByte(next)
				i += 2
				continue
			case '`':
				if !isFish {
					b.WriteByte(next)
					i += 2
					continue
				}
				return "", false
			default:
				return "", false
			}
		}
		r, size := utf8.DecodeRuneInString(raw[i:])
		b.WriteRune(r)
		i += size
	}
	return b.String(), true
}

// TestPropCLILinkShellExportSecurity covers INF-696-studio-core-04.
func TestPropCLILinkShellExportSecurity(t *testing.T) {
	shells := []unixShellKind{unixShellBash, unixShellZsh, unixShellSh, unixShellFish}
	safeAtoms := []string{
		"a", "bin", " ", "/", "-", "_", "目录", "é",
		`\`, `"`, `$`, "`", "$(id)", "${HOME}", `\"`, `\\`, "`uname`", "dir with spaces",
	}
	ctrlChars := []string{"\x00", "\x01", "\x07", "\t", "\n", "\r", "\x1b", "\x1f", "\x7f"}

	rapid.Check(t, func(rt *rapid.T) {
		kind := rapid.SampledFrom(shells).Draw(rt, "shell")
		hasCtrl := rapid.Bool().Draw(rt, "hasCtrl")
		parts := rapid.SliceOfN(rapid.SampledFrom(safeAtoms), 1, 10).Draw(rt, "parts")
		// Keep a non-whitespace anchor at both ends so TrimSpace in unixPathExportLine
		// never strips an injected control char at the boundary.
		dir := "/opt/iy/" + strings.Join(parts, "") + "/bin"
		if hasCtrl {
			ctrl := rapid.SampledFrom(ctrlChars).Draw(rt, "ctrl")
			pos := rapid.IntRange(1, len(dir)-1).Draw(rt, "ctrlPos")
			// Ensure pos lands on a UTF-8 rune boundary.
			for pos < len(dir) && !utf8.RuneStart(dir[pos]) {
				pos++
			}
			dir = dir[:pos] + ctrl + dir[pos:]
		}

		home := "/tmp/inferyard-home"
		escaped, escErr := escapeDoubleQuotedShellArg(dir, kind != unixShellFish)
		line, lineErr := unixPathExportLine(kind, "linux", home, dir)

		if hasCtrl {
			if escErr == nil {
				rt.Fatalf("escapeDoubleQuotedShellArg(%q) unexpectedly succeeded with control char", dir)
			}
			if lineErr == nil {
				rt.Fatalf("unixPathExportLine(%s, %q) unexpectedly succeeded with control char", kind, dir)
			}
			return
		}
		if escErr != nil {
			rt.Fatalf("escapeDoubleQuotedShellArg(%q) unexpected error: %v", dir, escErr)
		}
		if lineErr != nil {
			rt.Fatalf("unixPathExportLine(%s, %q) unexpected error: %v", kind, dir, lineErr)
		}

		// Verify escaped string roundtrips without quote breakout or unescaped metachars.
		gotEscaped, ok := unescapeDoubleQuoted(escaped, kind == unixShellFish)
		if !ok || gotEscaped != dir {
			rt.Fatalf("unescapeDoubleQuoted(%q, fish=%v) = (%q, %v), want (%q, true)", escaped, kind == unixShellFish, gotEscaped, ok, dir)
		}

		// Verify the full export line wraps only the escaped directory token cleanly.
		if kind == unixShellFish {
			prefix, suffix := `fish_add_path -p "`, `"`
			if !strings.HasPrefix(line, prefix) || !strings.HasSuffix(line, suffix) {
				rt.Fatalf("unexpected fish export line format: %q", line)
			}
			inner := line[len(prefix) : len(line)-len(suffix)]
			if inner != escaped {
				rt.Fatalf("fish export inner = %q, want %q", inner, escaped)
			}
		} else {
			prefix, suffix := `export PATH="`, `:$PATH"`
			if !strings.HasPrefix(line, prefix) || !strings.HasSuffix(line, suffix) {
				rt.Fatalf("unexpected posix export line format: %q", line)
			}
			inner := line[len(prefix) : len(line)-len(suffix)]
			if inner != escaped {
				rt.Fatalf("posix export inner = %q, want %q", inner, escaped)
			}
		}

		// Canonical $HOME/.local/bin collapses to the unescaped $HOME expression.
		defaultLine, err := unixPathExportLine(kind, "linux", home, filepath.Join(home, ".local", "bin"))
		if err != nil {
			rt.Fatalf("default local bin export line failed: %v", err)
		}
		if !strings.Contains(defaultLine, `"$HOME/.local/bin`) {
			rt.Fatalf("expected $HOME/.local/bin default in %q", defaultLine)
		}
	})
}
