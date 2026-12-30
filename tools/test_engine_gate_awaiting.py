"""Tests ensuring engine-gate busy skips and AWAIT_RUNNER tracks surface warnings and outputs."""

from __future__ import annotations

import io
import json
import sys
import tempfile
import unittest
from contextlib import redirect_stdout
from dataclasses import replace
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
from engine_gate import pipeline
from engine_gate._util import DEFAULT_MANIFEST_PATH
from engine_gate.manifest import load_catalog
from engine_gate.models import EXIT_PASS, EXIT_SKIPPED_BUSY


class EngineGateAwaitingWarningTests(unittest.TestCase):
    def test_run_host_emits_warning_annotation_on_skipped_busy(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            buf = io.StringIO()
            with mock.patch.object(pipeline, "runner_main", return_value=EXIT_SKIPPED_BUSY), redirect_stdout(buf):
                rc = pipeline.main([
                    "run-host",
                    "--base", str(DEFAULT_MANIFEST_PATH),
                    "--candidate", str(DEFAULT_MANIFEST_PATH),
                    "--out-dir", str(root / "out"),
                    "--allow-partial-exit",
                ])
            self.assertEqual(rc, EXIT_PASS)
            out = buf.getvalue()
            self.assertIn("::warning::", out)
            self.assertIn("AWAIT_RUNNER", out)

    def test_finalize_exports_awaiting_runner_outputs_and_warning(self) -> None:
        base_cat = load_catalog(DEFAULT_MANIFEST_PATH)
        cand_engines = dict(base_cat.engines)
        strata_fam = cand_engines["strata"]
        next_ver = f"{strata_fam.releases[0].version}-next"
        upgraded_rel = replace(
            strata_fam.releases[0],
            id=f"strata-{next_ver}",
            version=next_ver,
            revision=next_ver,
        )
        cand_engines["strata"] = replace(strata_fam, releases=(upgraded_rel,))
        cand_cat = replace(base_cat, engines=cand_engines)

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            cand_path = root / "candidate.json"
            gh_out = root / "github_output.txt"
            cand_path.write_text(json.dumps(cand_cat.to_dict(), indent=2) + "\n", encoding="utf-8")
            buf = io.StringIO()
            with redirect_stdout(buf):
                rc = pipeline.main([
                    "finalize",
                    "--base", str(DEFAULT_MANIFEST_PATH),
                    "--candidate", str(cand_path),
                    "--out-dir", str(root / "finalize"),
                    "--github-output", str(gh_out),
                    "--dry-run",
                ])
            self.assertEqual(rc, EXIT_PASS)
            outputs = gh_out.read_text(encoding="utf-8")
            self.assertIn("awaiting_runner_count=1", outputs)
            self.assertIn(f"awaiting_runner_tracks=strata@{next_ver}", outputs)
            self.assertIn("::warning::", buf.getvalue())
            self.assertIn(f"strata@{next_ver}", buf.getvalue())


if __name__ == "__main__":
    unittest.main()
