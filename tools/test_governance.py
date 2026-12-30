"""Governance tests enforcing zero source comments across Python, Shell, and PowerShell files."""

from __future__ import annotations

import io
import re
import sys
import tokenize
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import test_changed

REPO_ROOT = Path(__file__).resolve().parents[1]
PYTHON_ROOTS = (
    "scripts",
    "tools",
    "studio/scripts",
    "studio/tests/ui",
    "internal/embedded/data",
    "internal/extensions/examples",
)
SCRIPT_ROOTS = ("scripts", "tools", "studio/scripts")
SKIP_DIRS = frozenset({".git", "__pycache__", ".venv", "node_modules", ".inferyard-dev", "build", "dist"})
_HEREDOC_DELIM_RE = re.compile(r"^[ \t]*(?:'([^']+)'|\"([^\"]+)\"|([A-Za-z_][A-Za-z0-9_-]*))")
_SHELL_TOKEN_SEPS = frozenset({"", " ", "\t", "\r", "\n", ";", "&", "|", "(", ")", "{", "}"})


def find_python_comments(source: str) -> list[tuple[int, str]]:
    violations: list[tuple[int, str]] = []
    for tok in tokenize.generate_tokens(io.StringIO(source).readline):
        if tok.type != tokenize.COMMENT:
            continue
        if tok.start == (1, 0) and tok.string.startswith("#!"):
            continue
        violations.append((tok.start[0], tok.string))
    return violations


def find_shell_comments(source: str) -> list[tuple[int, str]]:
    violations: list[tuple[int, str]] = []
    lines = source.splitlines(keepends=True)
    pending_heredocs: list[tuple[str, bool]] = []
    in_single = False
    in_double = False
    param_depth = 0

    for line_no, line in enumerate(lines, start=1):
        if pending_heredocs:
            delim, strip_tabs = pending_heredocs[0]
            body = line.rstrip("\r\n")
            if strip_tabs:
                body = body.lstrip("\t")
            if body == delim:
                pending_heredocs.pop(0)
            continue
        if line_no == 1 and line.startswith("#!"):
            continue

        i = 0
        n = len(line)
        prev = ""
        while i < n:
            ch = line[i]
            if in_single:
                if ch == "'":
                    in_single = False
                prev = ch
                i += 1
                continue
            if in_double:
                if ch == "\\" and i + 1 < n:
                    prev = line[i + 1]
                    i += 2
                    continue
                if ch == '"':
                    in_double = False
                prev = ch
                i += 1
                continue

            if ch == "\\" and i + 1 < n:
                prev = line[i + 1]
                i += 2
                continue
            if ch == "'":
                in_single = True
                prev = ch
                i += 1
                continue
            if ch == '"':
                in_double = True
                prev = ch
                i += 1
                continue
            if ch == "$" and i + 1 < n and line[i + 1] == "{":
                param_depth += 1
                prev = "{"
                i += 2
                continue
            if ch == "$" and i + 1 < n and line[i + 1] == "#":
                prev = "#"
                i += 2
                continue
            if param_depth > 0:
                if ch == "{":
                    param_depth += 1
                elif ch == "}":
                    param_depth -= 1
                prev = ch
                i += 1
                continue
            if ch == "<" and i + 1 < n and line[i + 1] == "<" and (i + 2 >= n or line[i + 2] != "<"):
                strip_tabs = i + 2 < n and line[i + 2] == "-"
                rest_idx = i + (3 if strip_tabs else 2)
                m = _HEREDOC_DELIM_RE.match(line[rest_idx:])
                if m is not None:
                    delim = m.group(1) or m.group(2) or m.group(3)
                    if delim:
                        pending_heredocs.append((delim, strip_tabs))
                    i = rest_idx + m.end()
                    prev = " "
                    continue
            if ch == "#" and prev in _SHELL_TOKEN_SEPS:
                violations.append((line_no, line[i:].rstrip("\r\n")))
                break
            prev = ch
            i += 1
    return violations


def find_powershell_comments(source: str) -> list[tuple[int, str]]:
    violations: list[tuple[int, str]] = []
    n = len(source)
    i = 0
    line_no = 1
    in_single = False
    in_double = False
    here_quote = ""

    while i < n:
        ch = source[i]
        if here_quote:
            if ch == "\n":
                line_no += 1
                i += 1
                end_marker = f"{here_quote}@"
                if source.startswith(end_marker, i):
                    after = i + 2
                    if after >= n or source[after] in ("\r", "\n"):
                        here_quote = ""
                        i = after
                continue
            i += 1
            continue

        if in_single:
            if ch == "'" and i + 1 < n and source[i + 1] == "'":
                i += 2
                continue
            if ch == "'":
                in_single = False
            elif ch == "\n":
                line_no += 1
            i += 1
            continue

        if in_double:
            if ch == "`" and i + 1 < n:
                if source[i + 1] == "\n":
                    line_no += 1
                i += 2
                continue
            if ch == '"':
                in_double = False
            elif ch == "\n":
                line_no += 1
            i += 1
            continue

        if ch == "`" and i + 1 < n:
            if source[i + 1] == "\n":
                line_no += 1
            i += 2
            continue
        if ch == "@" and i + 1 < n and source[i + 1] in ("'", '"'):
            q = source[i + 1]
            j = i + 2
            while j < n and source[j] in (" ", "\t"):
                j += 1
            if j < n and source[j] == "\r" and j + 1 < n and source[j + 1] == "\n":
                here_quote = q
                line_no += 1
                i = j + 2
                continue
            if j < n and source[j] == "\n":
                here_quote = q
                line_no += 1
                i = j + 1
                continue
        if ch == "'":
            in_single = True
            i += 1
            continue
        if ch == '"':
            in_double = True
            i += 1
            continue
        if ch == "<" and i + 1 < n and source[i + 1] == "#":
            start_line = line_no
            end_idx = source.find("#>", i + 2)
            if end_idx == -1:
                block = source[i:]
                line_no += block.count("\n")
                violations.append((start_line, block[:80].replace("\n", "\\n")))
                break
            block = source[i : end_idx + 2]
            line_no += block.count("\n")
            violations.append((start_line, block[:80].replace("\n", "\\n")))
            i = end_idx + 2
            continue
        if ch == "#":
            nl = source.find("\n", i)
            end_idx = n if nl == -1 else nl
            violations.append((line_no, source[i:end_idx].rstrip("\r")))
            i = end_idx
            continue
        if ch == "\n":
            line_no += 1
        i += 1
    return violations


def _iter_files(roots: tuple[str, ...], suffixes: tuple[str, ...]) -> list[Path]:
    found: list[Path] = []
    for rel_root in roots:
        base = REPO_ROOT / rel_root
        if not base.exists():
            continue
        for path in sorted(base.rglob("*")):
            if not path.is_file() or path.suffix not in suffixes:
                continue
            rel_parts = path.relative_to(REPO_ROOT).parts
            if any(part in SKIP_DIRS for part in rel_parts):
                continue
            found.append(path)
    return found


class TestGovernanceZeroComments(unittest.TestCase):
    def test_python_comment_scanner_self_test(self) -> None:
        clean = '#!/usr/bin/env python3\n"""Docstring."""\nURL = "https://a#b"\n'
        self.assertEqual(find_python_comments(clean), [])
        dirty = '#!/usr/bin/env python3\n# top comment\nx = 1  # inline\n'
        found = find_python_comments(dirty)
        self.assertEqual([line for line, _ in found], [2, 3])

    def test_shell_comment_scanner_self_test(self) -> None:
        clean = (
            "#!/usr/bin/env bash\n"
            'url="https://a#b"\n'
            "msg='# not a comment'\n"
            'echo "${#arr[@]}" "$#" "${x%%[/?#]*}" foo#bar\n'
            "cat <<'EOF'\n"
            "# inside heredoc is data\n"
            "EOF\n"
        )
        self.assertEqual(find_shell_comments(clean), [])
        dirty = "#!/usr/bin/env bash\n# full line\necho ok # trailing\n"
        found = find_shell_comments(dirty)
        self.assertEqual([line for line, _ in found], [2, 3])

    def test_powershell_comment_scanner_self_test(self) -> None:
        clean = (
            '$u = "https://a#b"\n'
            "$s = '# not a comment'\n"
            "$h = @'\n"
            "# inside here-string\n"
            "<# also data #>\n"
            "'@\n"
        )
        self.assertEqual(find_powershell_comments(clean), [])
        dirty = "<#\nblock\n#>\n$x = 1 # trailing\n"
        found = find_powershell_comments(dirty)
        self.assertEqual([line for line, _ in found], [1, 4])

    def test_no_python_comments_in_repository(self) -> None:
        py_files = _iter_files(PYTHON_ROOTS, (".py",))
        self.assertGreater(len(py_files), 0)
        violations: list[str] = []
        for path in py_files:
            rel = path.relative_to(REPO_ROOT).as_posix()
            text = path.read_text(encoding="utf-8")
            for line_no, comment in find_python_comments(text):
                violations.append(f"{rel}:{line_no}: {comment}")
        self.assertEqual(violations, [], msg="Prohibited Python comments found:\n" + "\n".join(violations[:40]))

    def test_no_shell_or_powershell_comments_in_repository(self) -> None:
        script_files = _iter_files(SCRIPT_ROOTS, (".sh", ".ps1"))
        self.assertGreater(len(script_files), 0)
        violations: list[str] = []
        for path in script_files:
            rel = path.relative_to(REPO_ROOT).as_posix()
            text = path.read_text(encoding="utf-8")
            found = find_shell_comments(text) if path.suffix == ".sh" else find_powershell_comments(text)
            for line_no, comment in found:
                violations.append(f"{rel}:{line_no}: {comment}")
        self.assertEqual(violations, [], msg="Prohibited shell/PowerShell comments found:\n" + "\n".join(violations[:40]))

    def test_governance_and_topology_changes_trigger_checks(self) -> None:
        for rel in ("MAINTENANCE.md", "AGENTS.md", "DESIGN.md", "CONTRIBUTING.md", "topology/topology.json"):
            with self.subTest(changed=rel):
                cmds, _ = test_changed.collect_plan(REPO_ROOT, [rel], full=False)
                go_cmds = [cmd for label, cmd, _ in cmds if label == "go-core"]
                self.assertEqual(len(go_cmds), 1, msg=f"expected go-core plan for {rel}: {cmds}")
                self.assertIn("./internal/governance", go_cmds[0])
                plan = test_changed.compute_scope_plan(REPO_ROOT, [rel], scope_only=True)
                self.assertTrue(plan.run_core)
                self.assertTrue(plan.run_governance)
                self.assertIn("./internal/governance", plan.core_pkgs)

        e2e_plan = test_changed.compute_scope_plan(
            REPO_ROOT, ["studio/tests/e2e/local_lifecycle_test.go"], scope_only=True
        )
        self.assertTrue(e2e_plan.run_studio_e2e)
        self.assertTrue(e2e_plan.run_governance)

        studio_check = (REPO_ROOT / ".github/workflows/studio-check.yml").read_text(encoding="utf-8")
        trigger_section = studio_check.split("\npermissions:\n", 1)[0]
        self.assertNotIn("paths:", trigger_section)
        self.assertNotIn("\n  push:", trigger_section)
        self.assertIn("\n  merge_group:", trigger_section)
        self.assertIn("\n  pull_request:", trigger_section)
        self.assertIn("python3 tools/test_changed.py", studio_check)
        self.assertIn("fast_path == 'docs_only'", studio_check)
        self.assertIn("promote.py --verify-manifest engines/verified.json", studio_check)
        backend_race = studio_check.split("\n  mq-backend-race:\n", 1)[1].split("\n  mq-cross-compile:\n", 1)[0]
        self.assertIn("go-build-${{ runner.os }}-race-v1-", backend_race)
        self.assertNotIn("go-build-${{ runner.os }}-nocgo-v1-", backend_race)
        warm_wf = (REPO_ROOT / ".github/workflows/main-cache-warm.yml").read_text(encoding="utf-8")
        self.assertIn("\n  warm-windows:\n", warm_wf)
        self.assertIn("~/AppData/Local/go-build", warm_wf)
        self.assertIn("~/.local/share/uv/python", warm_wf)

    def test_ci_merge_queue_cancel_and_windows_defender_contracts(self) -> None:
        studio_check = (REPO_ROOT / ".github/workflows/studio-check.yml").read_text(encoding="utf-8")
        trigger_section = studio_check.split("\npermissions:\n", 1)[0]
        merge_group_block = trigger_section.split("\n  merge_group:\n", 1)[1].split("\n  pull_request:\n", 1)[0]
        self.assertIn("checks_requested", merge_group_block)
        self.assertIn("destroyed", merge_group_block)

        concurrency_block = studio_check.split("\nconcurrency:\n", 1)[1].split("\nenv:\n", 1)[0]
        self.assertIn(
            "cancel-in-progress: ${{ github.event_name == 'pull_request' || github.event_name == 'merge_group' }}",
            concurrency_block,
        )

        scope_block = studio_check.split("\n  scope:\n", 1)[1].split("\n  fast-path:\n", 1)[0]
        self.assertIn("github.event.action != 'destroyed'", scope_block)
        ci_gate_block = studio_check.split("\n  ci-gate:\n", 1)[1]
        self.assertIn("github.event.action != 'destroyed'", ci_gate_block)
        self.assertIn("!cancelled()", ci_gate_block)
        self.assertNotIn("always()", ci_gate_block)

        pages_race_block = studio_check.split("\n  mq-pages-race:\n", 1)[1].split("\n  mq-windows-full:\n", 1)[0]
        self.assertIn("fail-fast: true", pages_race_block)
        self.assertNotIn("fail-fast: false", pages_race_block)

        win_pr_block = studio_check.split("\n  windows-pr-gate:\n", 1)[1].split("\n  race-pr-gate:\n", 1)[0]
        mq_win_block = studio_check.split("\n  mq-windows-full:\n", 1)[1].split("\n  ci-gate:\n", 1)[0]
        warm_wf = (REPO_ROOT / ".github/workflows/main-cache-warm.yml").read_text(encoding="utf-8")
        warm_win_block = warm_wf.split("\n  warm-windows:\n", 1)[1]
        for label, block in (
            ("studio-check windows-pr-gate", win_pr_block),
            ("studio-check mq-windows-full", mq_win_block),
            ("main-cache-warm warm-windows", warm_win_block),
        ):
            self.assertIn("Add-MpPreference -ExclusionPath", block, msg=label)
            self.assertIn('"$env:TEMP"', block, msg=label)


if __name__ == "__main__":
    unittest.main()
