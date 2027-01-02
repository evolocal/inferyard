"""Governance tests enforcing zero source comments across Python, Shell, and PowerShell files."""

from __future__ import annotations

import io
import re
import shutil
import struct
import subprocess
import sys
import tempfile
import tokenize
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import check_repo_hygiene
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
        linux_pr_static = studio_check.split("\n  linux-pr-static:\n", 1)[1].split("\n  linux-pr-go:\n", 1)[0]
        linux_pr_go = studio_check.split("\n  linux-pr-go:\n", 1)[1].split("\n  windows-pr-core:\n", 1)[0]
        for tok in (
            "needs.scope.outputs.run_governance == 'true'",
            "RUN_GOVERNANCE: ${{ needs.scope.outputs.run_governance }}",
            "mise exec -- python3 -m unittest tools/test_governance.py",
        ):
            self.assertIn(tok, linux_pr_static, msg=f"linux-pr-static missing {tok}")
        for tok in (
            "needs.scope.outputs.run_governance == 'true'",
            "RUN_GOVERNANCE: ${{ needs.scope.outputs.run_governance }}",
            "mise exec -- go test ./internal/governance",
            "mise exec -- go -C studio test ./internal/design ./internal/l10n",
        ):
            self.assertIn(tok, linux_pr_go, msg=f"linux-pr-go missing {tok}")
        backend_race = studio_check.split("\n  mq-backend-race:\n", 1)[1].split("\n  mq-cross-compile:\n", 1)[0]
        self.assertIn("go-build-${{ runner.os }}-race-v1-", backend_race)
        self.assertNotIn("go-build-${{ runner.os }}-nocgo-v1-", backend_race)
        warm_wf = (REPO_ROOT / ".github/workflows/main-cache-warm.yml").read_text(encoding="utf-8")
        self.assertIn("\n  warm-windows:\n", warm_wf)
        self.assertIn("\n  prune-stale-caches:\n", warm_wf)
        self.assertIn("~/AppData/Local/go-build", warm_wf)
        self.assertIn("~/.local/share/uv/python", warm_wf)
        self.assertIn("mise-tools-${{ runner.os }}-v1-", warm_wf)
        self.assertNotIn("/ 4)", warm_wf)
        for wf_path in sorted((REPO_ROOT / ".github/workflows").glob("*.yml")):
            wf_text = wf_path.read_text(encoding="utf-8")
            self.assertNotIn("cache: true", wf_text, msg=wf_path.name)
            for blk in wf_text.split("jdx/mise-action@")[1:]:
                step_blk = blk.split("\n      - ", 1)[0]
                self.assertIn("cache: false", step_blk, msg=f"{wf_path.name} missing cache: false on mise-action")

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

        pages_race_block = studio_check.split("\n  mq-pages-race:\n", 1)[1].split("\n  mq-windows-core:\n", 1)[0]
        self.assertIn("fail-fast: true", pages_race_block)
        self.assertNotIn("fail-fast: false", pages_race_block)

        win_pr_core = studio_check.split("\n  windows-pr-core:\n", 1)[1].split("\n  windows-pr-studio:\n", 1)[0]
        win_pr_studio = studio_check.split("\n  windows-pr-studio:\n", 1)[1].split("\n  windows-pr-ui:\n", 1)[0]
        win_pr_ui = studio_check.split("\n  windows-pr-ui:\n", 1)[1].split("\n  race-pr-backend:\n", 1)[0]
        mq_win_core = studio_check.split("\n  mq-windows-core:\n", 1)[1].split("\n  mq-windows-runtime:\n", 1)[0]
        mq_win_runtime = studio_check.split("\n  mq-windows-runtime:\n", 1)[1].split("\n  mq-windows-studio:\n", 1)[0]
        mq_win_studio = studio_check.split("\n  mq-windows-studio:\n", 1)[1].split("\n  mq-windows-ui:\n", 1)[0]
        mq_win_ui = studio_check.split("\n  mq-windows-ui:\n", 1)[1].split("\n  ci-gate:\n", 1)[0]
        warm_wf = (REPO_ROOT / ".github/workflows/main-cache-warm.yml").read_text(encoding="utf-8")
        warm_win_block = warm_wf.split("\n  warm-windows:\n", 1)[1].split("\n  prune-stale-caches:\n", 1)[0]
        train_wf = (REPO_ROOT / ".github/workflows/hardware-train.yml").read_text(encoding="utf-8")
        release_wf = (REPO_ROOT / ".github/workflows/release.yml").read_text(encoding="utf-8")
        for label, block in (
            ("studio-check windows-pr-core", win_pr_core),
            ("studio-check windows-pr-studio", win_pr_studio),
            ("studio-check windows-pr-ui", win_pr_ui),
            ("studio-check mq-windows-core", mq_win_core),
            ("studio-check mq-windows-runtime", mq_win_runtime),
            ("studio-check mq-windows-studio", mq_win_studio),
            ("studio-check mq-windows-ui", mq_win_ui),
            ("main-cache-warm warm-windows", warm_win_block),
            ("hardware-train windows-full-a", train_wf.split("\n  windows-full-a:\n", 1)[1].split("\n  windows-full-b:\n", 1)[0]),
            ("hardware-train windows-full-b", train_wf.split("\n  windows-full-b:\n", 1)[1].split("\n  linux-hardware:\n", 1)[0]),
            ("hardware-train windows-hardware", train_wf.split("\n  windows-hardware:\n", 1)[1].split("\n  macos-hardware:\n", 1)[0]),
            ("release studio", release_wf.split("\n  studio:\n", 1)[1].split("\n  publish:\n", 1)[0]),
        ):
            self.assertIn("Add-MpPreference -ExclusionPath", block, msg=label)
            self.assertIn('"$env:TEMP"', block, msg=label)
        for wf_name in ("publish-catalog.yml", "publish-install-scripts.yml"):
            text = (REPO_ROOT / ".github/workflows" / wf_name).read_text(encoding="utf-8")
            self.assertIn("group: r2-updates-publish", text, msg=wf_name)
            self.assertIn("AWS_REQUEST_CHECKSUM_CALCULATION: when_required", text, msg=wf_name)
            self.assertIn("AWS_RESPONSE_CHECKSUM_VALIDATION: when_required", text, msg=wf_name)
        for wf_name in ("release.yml", "engine-radar.yml", "hardware-train.yml"):
            text = (REPO_ROOT / ".github/workflows" / wf_name).read_text(encoding="utf-8")
            self.assertIn("actions/download-artifact@9000827ccba6bdab643e8b6fd33ac0654aef8333", text, msg=wf_name)
            self.assertNotIn("actions/download-artifact@3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c", text, msg=wf_name)

    def test_repository_hygiene_and_pre_commit_binary_guard(self) -> None:
        self.assertEqual(check_repo_hygiene.detect_compiled_binary(b"\x7fELF\x02\x01\x01\x00"), "ELF executable")
        self.assertEqual(check_repo_hygiene.detect_compiled_binary(b"\xcf\xfa\xed\xfe\x0c\x00\x00\x01"), "Mach-O binary")
        pe_header = b"MZ" + b"\x00" * 58 + struct.pack("<I", 64) + b"PE\x00\x00" + b"\x00" * 16
        self.assertEqual(check_repo_hygiene.detect_compiled_binary(pe_header), "Windows PE binary")
        self.assertIsNone(check_repo_hygiene.detect_compiled_binary(b"MZ plain text prefix"))

        self.assertEqual(check_repo_hygiene.check_tracked(REPO_ROOT), [])
        self.assertEqual(check_repo_hygiene.check_gitignore_coverage(REPO_ROOT), [])

        with tempfile.TemporaryDirectory(prefix="inferyard-hygiene-") as td:
            root = Path(td)
            subprocess.run(["git", "init", "-q"], cwd=root, check=True)
            subprocess.run(["git", "config", "user.email", "test@example.com"], cwd=root, check=True)
            subprocess.run(["git", "config", "user.name", "test"], cwd=root, check=True)
            shutil.copy2(REPO_ROOT / ".gitignore", root / ".gitignore")
            (root / "studio").mkdir()
            shutil.copy2(REPO_ROOT / "studio/.gitignore", root / "studio/.gitignore")
            (root / "tools").mkdir()
            shutil.copy2(REPO_ROOT / "tools/check_repo_hygiene.py", root / "tools/check_repo_hygiene.py")
            (root / ".githooks").mkdir()
            shutil.copy2(REPO_ROOT / ".githooks/pre-commit", root / ".githooks/pre-commit")
            subprocess.run(["git", "config", "core.hooksPath", ".githooks"], cwd=root, check=True)
            subprocess.run(["git", "add", "."], cwd=root, check=True)
            subprocess.run(["git", "commit", "-q", "-m", "base"], cwd=root, check=True)

            (root / "studio/studio").write_bytes(b"\xcf\xfa\xed\xfe" + b"\x00" * 128)
            (root / "studio/studio.exe").write_bytes(pe_header)
            subprocess.run(["git", "add", "-A"], cwd=root, check=True)
            status = subprocess.check_output(["git", "status", "-s"], cwd=root, text=True).strip()
            self.assertEqual(status, "")

            subprocess.run(["git", "add", "-f", "studio/studio", "studio/studio.exe"], cwd=root, check=True)
            blocked = subprocess.run(["git", "commit", "-m", "forced-leak"], cwd=root, capture_output=True, text=True, check=False)
            self.assertNotEqual(blocked.returncode, 0)
            self.assertIn("studio/studio", blocked.stderr)
            self.assertIn("studio/studio.exe", blocked.stderr)

            subprocess.run(["git", "reset", "-q", "HEAD", "studio/studio", "studio/studio.exe"], cwd=root, check=True)
            (root / "notes.txt").write_bytes(b"1234567\n" * 524288)
            subprocess.run(["git", "add", "notes.txt"], cwd=root, check=True)
            ok = subprocess.run(["git", "commit", "-q", "-m", "clean"], cwd=root, capture_output=True, text=True, check=False)
            self.assertEqual(ok.returncode, 0, msg=ok.stderr)

            subprocess.run(["git", "mv", "notes.txt", "expanded.txt"], cwd=root, check=True)
            with (root / "expanded.txt").open("ab") as fh:
                fh.write(b"4567890\n" * 262144)
            subprocess.run(["git", "add", "expanded.txt"], cwd=root, check=True)
            renamed_blocked = subprocess.run(["git", "commit", "-m", "rename-expand"], cwd=root, capture_output=True, text=True, check=False)
            self.assertNotEqual(renamed_blocked.returncode, 0)
            self.assertIn("BLOCKED expanded.txt: oversized", renamed_blocked.stderr)

    def test_all_windows_go_packages_covered_by_pr_and_merge_queue_ci(self) -> None:
        import test_changed
        import test_test_changed_edges

        studio_check = (REPO_ROOT / ".github/workflows/studio-check.yml").read_text(encoding="utf-8")
        errs = test_test_changed_edges._validate_windows_ci_coverage(REPO_ROOT, test_changed.WIN_CORE_PREFIXES, studio_check)
        self.assertEqual(errs, [], msg="\n".join(errs))


if __name__ == "__main__":
    unittest.main()
