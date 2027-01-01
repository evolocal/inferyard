"""Regression tests for Windows Inno Setup Start Menu isolation and normal shortcut behavior."""

from __future__ import annotations

import tempfile
import unittest
from pathlib import Path

import windows_installer

REPO_ROOT = Path(__file__).resolve().parents[2]
VERIFY_WINDOWS_INSTALLER_PS1 = REPO_ROOT / "tools" / "verify_windows_installer.ps1"


def parse_inno_sections(script: str) -> dict[str, list[str]]:
    sections: dict[str, list[str]] = {}
    current: str | None = None
    for raw_line in script.splitlines():
        line = raw_line.strip()
        if not line:
            continue
        if line.startswith("[") and line.endswith("]"):
            current = line[1:-1]
            sections.setdefault(current, [])
            continue
        if current is not None:
            sections[current].append(line)
    return sections


def parse_key_values(lines: list[str]) -> dict[str, str]:
    values: dict[str, str] = {}
    for line in lines:
        if "=" in line:
            key, value = line.split("=", 1)
            values[key.strip()] = value.strip()
    return values


class WindowsInstallerIsolationTests(unittest.TestCase):
    def render_sample_script(self) -> str:
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            archive = root / "out" / "inferyard-studio-v0.0.81-windows-amd64.exe"
            archive.parent.mkdir(parents=True)
            distribution = root / "dist"
            distribution.mkdir(parents=True)
            return windows_installer.render_windows_installer_script(
                archive, distribution, "0.0.81"
            )

    def test_setup_honors_noicons_while_preserving_default_shortcut_and_wizard_flow(self) -> None:
        sections = parse_inno_sections(self.render_sample_script())
        setup = parse_key_values(sections["Setup"])
        self.assertEqual(setup.get("AllowNoIcons"), "yes")
        self.assertEqual(setup.get("DisableProgramGroupPage"), "yes")
        self.assertEqual(setup.get("DefaultGroupName"), "InferYard Studio")
        self.assertEqual(setup.get("PrivilegesRequired"), "lowest")

        icons = sections["Icons"]
        self.assertEqual(len(icons), 1)
        icon_entry = icons[0]
        self.assertIn('Name: "{group}\\InferYard Studio"', icon_entry)
        self.assertIn('Filename: "{app}\\inferyard-studio.exe"', icon_entry)
        self.assertIn('IconFilename: "{app}\\icon.ico"', icon_entry)
        self.assertNotIn("Tasks:", icon_entry)
        self.assertIn("Check: not WizardNoIcons", icon_entry)

    def test_tasks_and_code_guard_user_path_mutation(self) -> None:
        sections = parse_inno_sections(self.render_sample_script())
        tasks = sections["Tasks"]
        self.assertTrue(any('Name: "addtopath"' in line for line in tasks))
        code = "\n".join(sections["Code"])
        self.assertIn("WizardIsTaskSelected('addtopath')", code)
        self.assertIn("AddDirToUserPath(ExpandConstant('{app}\\bin'))", code)
        self.assertIn("RemoveDirFromUserPath(ExpandConstant('{app}\\bin'))", code)

    def test_verify_windows_installer_checks_default_and_isolated_noicons_modes(self) -> None:
        script = VERIFY_WINDOWS_INSTALLER_PS1.read_text(encoding="utf-8")
        self.assertIn("GetFolderPath('Programs')", script)
        self.assertIn("InferYard Studio.lnk", script)
        self.assertIn("'/NOICONS'", script)
        self.assertIn("'/TASKS=\"!addtopath\"'", script)
        self.assertIn("GetFolderPath('CommonPrograms')", script)


if __name__ == "__main__":
    unittest.main()
