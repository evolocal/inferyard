"""Unit and shift-left contract tests for tools/release_readiness_audit.py."""

from __future__ import annotations

import json
import sys
import tempfile
import unittest
from pathlib import Path

TOOLS_DIR = Path(__file__).resolve().parent
REPO_ROOT = TOOLS_DIR.parent
if str(TOOLS_DIR) not in sys.path:
    sys.path.insert(0, str(TOOLS_DIR))

import release_readiness_audit as audit


class AuditReleaseReadinessTests(unittest.TestCase):
    def test_repo_passes_release_readiness_audit(self) -> None:
        findings = audit.audit_repo(REPO_ROOT)
        self.assertEqual(
            findings,
            [],
            msg="\n".join(f"[{f.check}] {f.message}" for f in findings),
        )

    def test_upgrade_timeout_check_rejects_tight_timeout_vs_verified_elapsed(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            (root / "engines").mkdir(parents=True)
            (root / "studio/tests/ui").mkdir(parents=True)
            (root / "engines/verified.json").write_text(
                json.dumps(
                    {
                        "engines": {
                            "mlx-lm": {
                                "releases": [
                                    {
                                        "verification": {
                                            "attestations": [
                                                {"target": "darwin/arm64", "elapsed_s": 305.025}
                                            ]
                                        }
                                    }
                                ]
                            }
                        }
                    }
                ),
                encoding="utf-8",
            )
            (root / "studio/tests/ui/EnginesRealUITests.swift").write_text(
                '("mlx-lm", "mlx-lm · 0.31.1", "mlx-lm · ", "tiny", 300, 180, 720),\n',
                encoding="utf-8",
            )
            bad = audit.check_engines_upgrade_timeout_budget(root)
            self.assertEqual(len(bad), 1)
            self.assertIn("mlx-lm", bad[0].message)
            self.assertIn("305.025", bad[0].message)

            (root / "studio/tests/ui/EnginesRealUITests.swift").write_text(
                '("mlx-lm", "mlx-lm · 0.31.1", "mlx-lm · ", "tiny", 600, 180, 720),\n',
                encoding="utf-8",
            )
            self.assertEqual(audit.check_engines_upgrade_timeout_budget(root), [])

    def test_release_workflow_ban_rejects_self_hosted_device_acceptance(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            (root / ".github/workflows").mkdir(parents=True)
            (root / ".github/workflows/release.yml").write_text(
                "on:\n  workflow_dispatch:\n    inputs:\n      version:\n        type: string\n"
                "      run_device_acceptance:\n        type: boolean\n"
                "jobs:\n  device-acceptance:\n    runs-on: [self-hosted, macOS, ARM64, macos-gui]\n"
                "  publish:\n    runs-on: ubuntu-24.04\n",
                encoding="utf-8",
            )
            bad = audit.check_release_decoupled_from_self_hosted_acceptance(root)
            msgs = "\n".join(f.message for f in bad)
            self.assertGreaterEqual(len(bad), 3)
            self.assertIn("device-acceptance", msgs)
            self.assertIn("run_device_acceptance", msgs)
            self.assertIn("macos-gui", msgs)


if __name__ == "__main__":
    unittest.main()
