"""Negative and workflow-graph contract tests for tools/release_verify_gate.py."""

from __future__ import annotations

import os
import re
import subprocess
import sys
import textwrap
import unittest
from pathlib import Path
from unittest.mock import patch

TOOLS_DIR = Path(__file__).resolve().parent
REPO_ROOT = TOOLS_DIR.parent
sys.path.insert(0, str(TOOLS_DIR))

import release_verify_gate

_STATUS_FN_RE = re.compile(r"\b(?:always|success|failure|cancelled)\s*\(\s*\)")


def _extract_job_block(workflow_text: str, job_name: str) -> str:
    marker = f"\n  {job_name}:\n"
    after = workflow_text.split(marker, 1)[1]
    nxt = re.search(r"\n  [A-Za-z0-9_-]+:\n", after)
    return after if nxt is None else after[: nxt.start()]


def _extract_job_if(job_block: str) -> str:
    lines = job_block.splitlines()
    for idx, line in enumerate(lines):
        if not line.startswith("    if:"):
            continue
        inline = line.split("if:", 1)[1].strip()
        if inline in (">-", ">", "|", "|-"):
            parts: list[str] = []
            for sub in lines[idx + 1 :]:
                if sub and not sub.startswith("      "):
                    break
                if sub.strip():
                    parts.append(sub.strip())
            return " ".join(parts)
        return inline.removeprefix("${{").removesuffix("}}").strip()
    return ""


def _eval_gha_job_runs(
    expr: str,
    *,
    ancestor_results: dict[str, str],
    direct_results: dict[str, str],
    inputs: dict[str, bool],
    outputs: dict[str, str],
    event_name: str,
    ref: str,
) -> bool:
    has_status_fn = bool(_STATUS_FN_RE.search(expr))
    implicit_success = all(res == "success" for res in ancestor_results.values())
    if not expr:
        return implicit_success

    has_failure = any(res == "failure" for res in ancestor_results.values())
    has_cancelled = any(res == "cancelled" for res in ancestor_results.values())

    py_expr = expr
    py_expr = py_expr.replace("!failure()", str(not has_failure))
    py_expr = py_expr.replace("!cancelled()", str(not has_cancelled))
    py_expr = py_expr.replace("success()", str(implicit_success))
    py_expr = py_expr.replace("github.event_name", repr(event_name))
    py_expr = py_expr.replace("github.ref_protected", str(ref == "refs/heads/main"))
    py_expr = py_expr.replace("github.ref", repr(ref))
    for key, val in inputs.items():
        py_expr = py_expr.replace(f"inputs.{key}", str(val))
    for job, res in direct_results.items():
        py_expr = py_expr.replace(f"needs.{job}.result", repr(res))
    for key, val in outputs.items():
        py_expr = py_expr.replace(f"needs.{key}", repr(val))
    py_expr = re.sub(r"\btrue\b", "True", py_expr)
    py_expr = re.sub(r"\bfalse\b", "False", py_expr)
    py_expr = py_expr.replace("&&", " and ").replace("||", " or ")
    py_expr = re.sub(r"!(?!=)", " not ", py_expr)

    result = bool(eval(py_expr, {"__builtins__": {}}, {}))
    return result if has_status_fn else (implicit_success and result)


class ReleaseVerifyGateTests(unittest.TestCase):
    def _run_gate(self, mode: str, env: dict[str, str]) -> int:
        with patch.dict(os.environ, env, clear=True):
            return release_verify_gate.main(["--mode", mode])

    def test_release_gate_rejects_missing_skipped_or_failed_verification_on_publish(self) -> None:
        base = {
            "IS_DRAFT": "false",
            "CANDIDATE_ONLY": "false",
            "ALLOW_RELEASE": "true",
            "METADATA_RESULT": "success",
            "STUDIO_RESULT": "success",
            "CANDIDATE_RESULT": "skipped",
            "RELEASE_RESULT": "success",
            "VERIFY_RESULT": "success",
        }
        self.assertEqual(self._run_gate("release", base), 0)
        self.assertEqual(self._run_gate("release", {**base, "STUDIO_RESULT": "skipped"}), 0)

        for bad_verify in ("skipped", "failure", "cancelled", ""):
            with self.subTest(verify=bad_verify):
                self.assertEqual(self._run_gate("release", {**base, "VERIFY_RESULT": bad_verify}), 1)
                self.assertEqual(
                    self._run_gate("release", {**base, "STUDIO_RESULT": "skipped", "VERIFY_RESULT": bad_verify}),
                    1,
                )

        with self.subTest(case="release_failed"):
            self.assertEqual(
                self._run_gate("release", {**base, "RELEASE_RESULT": "failure", "VERIFY_RESULT": "skipped"}),
                1,
            )
        with self.subTest(case="metadata_failed"):
            self.assertEqual(
                self._run_gate("release", {**base, "METADATA_RESULT": "failure", "RELEASE_RESULT": "skipped", "VERIFY_RESULT": "skipped"}),
                1,
            )

    def test_release_gate_distinguishes_candidate_only_and_draft_from_formal_publish(self) -> None:
        candidate_ok = {
            "IS_DRAFT": "false",
            "CANDIDATE_ONLY": "true",
            "ALLOW_RELEASE": "false",
            "METADATA_RESULT": "success",
            "STUDIO_RESULT": "success",
            "CANDIDATE_RESULT": "success",
            "RELEASE_RESULT": "skipped",
            "VERIFY_RESULT": "skipped",
        }
        self.assertEqual(self._run_gate("release", candidate_ok), 0)
        self.assertEqual(self._run_gate("release", {**candidate_ok, "RELEASE_RESULT": "success"}), 1)
        self.assertEqual(self._run_gate("release", {**candidate_ok, "CANDIDATE_RESULT": "skipped"}), 1)
        self.assertEqual(self._run_gate("release", {**candidate_ok, "STUDIO_RESULT": "failure"}), 1)

        draft_ok = {
            "IS_DRAFT": "true",
            "CANDIDATE_ONLY": "false",
            "ALLOW_RELEASE": "true",
            "METADATA_RESULT": "success",
            "STUDIO_RESULT": "success",
            "CANDIDATE_RESULT": "success",
            "RELEASE_RESULT": "success",
            "VERIFY_RESULT": "skipped",
        }
        self.assertEqual(self._run_gate("release", draft_ok), 0)
        self.assertEqual(self._run_gate("release", {**draft_ok, "RELEASE_RESULT": "failure"}), 1)
        self.assertEqual(self._run_gate("release", {**draft_ok, "VERIFY_RESULT": "failure"}), 1)
        self.assertEqual(self._run_gate("release", {**draft_ok, "VERIFY_RESULT": "success"}), 1)

    def test_recovery_gate_covers_apply_zero_write_reverify_and_preview_only(self) -> None:
        apply_ok = {
            "APPLY": "true",
            "ALREADY_COMPLETE": "false",
            "VALIDATE_RESULT": "success",
            "RECOVER_RESULT": "success",
            "VERIFY_RESULT": "success",
        }
        self.assertEqual(self._run_gate("recover", apply_ok), 0)
        for bad_verify in ("skipped", "failure", "cancelled", ""):
            with self.subTest(mode="apply", verify=bad_verify):
                self.assertEqual(self._run_gate("recover", {**apply_ok, "VERIFY_RESULT": bad_verify}), 1)

        for apply_val in ("true", "false"):
            zero_write_ok = {**apply_ok, "APPLY": apply_val, "ALREADY_COMPLETE": "true"}
            self.assertEqual(self._run_gate("recover", zero_write_ok), 0)
            for bad_verify in ("skipped", "failure", ""):
                with self.subTest(mode=f"zero_write_apply_{apply_val}", verify=bad_verify):
                    self.assertEqual(self._run_gate("recover", {**zero_write_ok, "VERIFY_RESULT": bad_verify}), 1)

        preview_ok = {
            "APPLY": "false",
            "ALREADY_COMPLETE": "false",
            "VALIDATE_RESULT": "success",
            "RECOVER_RESULT": "success",
            "VERIFY_RESULT": "skipped",
        }
        self.assertEqual(self._run_gate("recover", preview_ok), 0)
        self.assertEqual(self._run_gate("recover", {**preview_ok, "VERIFY_RESULT": "failure"}), 1)
        self.assertEqual(self._run_gate("recover", {**preview_ok, "ALREADY_COMPLETE": ""}), 1)
        self.assertEqual(
            self._run_gate(
                "recover",
                {**preview_ok, "VALIDATE_RESULT": "failure", "RECOVER_RESULT": "skipped", "VERIFY_RESULT": "skipped"},
            ),
            1,
        )
        self.assertEqual(
            self._run_gate("recover", {**preview_ok, "RECOVER_RESULT": "failure", "VERIFY_RESULT": "skipped"}),
            1,
        )

    def test_actual_workflow_yaml_conditions_and_gate_prevent_false_green(self) -> None:
        release_yml = (REPO_ROOT / ".github/workflows/promote-release.yml").read_text(encoding="utf-8")
        recover_yml = (REPO_ROOT / ".github/workflows/recover-release-r2.yml").read_text(encoding="utf-8")

        rel_verify_if = _extract_job_if(_extract_job_block(release_yml, "post-release-verify"))
        rel_gate_if = _extract_job_if(_extract_job_block(release_yml, "verify-gate"))
        self.assertTrue(_STATUS_FN_RE.search(rel_verify_if))
        self.assertTrue(_STATUS_FN_RE.search(rel_gate_if))

        runs_with_skipped_studio = _eval_gha_job_runs(
            rel_verify_if,
            ancestor_results={"metadata": "success", "studio": "skipped", "github-release": "success"},
            direct_results={"metadata": "success", "github-release": "success"},
            inputs={"draft": False, "candidate_only": False},
            outputs={},
            event_name="push",
            ref="refs/tags/v0.0.82",
        )
        self.assertTrue(runs_with_skipped_studio)

        legacy_if_without_status_fn = (
            "needs.github-release.result == 'success' && !(github.event_name == 'workflow_dispatch' && inputs.draft == true)"
        )
        legacy_runs = _eval_gha_job_runs(
            legacy_if_without_status_fn,
            ancestor_results={"metadata": "success", "studio": "skipped", "github-release": "success"},
            direct_results={"metadata": "success", "github-release": "success"},
            inputs={"draft": False, "candidate_only": False},
            outputs={},
            event_name="workflow_dispatch",
            ref="refs/heads/main",
        )
        self.assertFalse(legacy_runs)
        self.assertEqual(
            self._run_gate(
                "release",
                {
                    "IS_DRAFT": "false",
                    "CANDIDATE_ONLY": "false",
                    "ALLOW_RELEASE": "true",
                    "METADATA_RESULT": "success",
                    "STUDIO_RESULT": "skipped",
                    "CANDIDATE_RESULT": "skipped",
                    "RELEASE_RESULT": "success",
                    "VERIFY_RESULT": "skipped",
                },
            ),
            1,
        )

        verify_despite_legacy_draft_input = _eval_gha_job_runs(
            rel_verify_if,
            ancestor_results={"metadata": "success", "studio": "success", "github-release": "success"},
            direct_results={"metadata": "success", "github-release": "success"},
            inputs={"draft": True, "candidate_only": False},
            outputs={},
            event_name="workflow_dispatch",
            ref="refs/heads/main",
        )
        self.assertTrue(verify_despite_legacy_draft_input)
        self.assertNotIn("inputs.draft", release_yml)
        self.assertNotIn("inputs.candidate_only", release_yml)

        rec_verify_if = _extract_job_if(_extract_job_block(recover_yml, "post-release-verify"))
        rec_gate_if = _extract_job_if(_extract_job_block(recover_yml, "verify-gate"))
        self.assertTrue(_STATUS_FN_RE.search(rec_verify_if))
        self.assertTrue(_STATUS_FN_RE.search(rec_gate_if))

        for apply_flag, already_complete, expected_runs in (
            (True, "false", True),
            (True, "true", True),
            (False, "true", True),
            (False, "false", False),
        ):
            with self.subTest(apply=apply_flag, already_complete=already_complete):
                actual_runs = _eval_gha_job_runs(
                    rec_verify_if,
                    ancestor_results={"validate": "success", "recover": "success"},
                    direct_results={"validate": "success", "recover": "success"},
                    inputs={"apply": apply_flag},
                    outputs={"recover.outputs.already_complete": already_complete},
                    event_name="workflow_dispatch",
                    ref="refs/heads/main",
                )
                self.assertEqual(actual_runs, expected_runs)
                gate_rc = self._run_gate(
                    "recover",
                    {
                        "APPLY": str(apply_flag).lower(),
                        "ALREADY_COMPLETE": already_complete,
                        "VALIDATE_RESULT": "success",
                        "RECOVER_RESULT": "success",
                        "VERIFY_RESULT": "success" if actual_runs else "skipped",
                    },
                )
                self.assertEqual(gate_rc, 0)

    def test_credential_free_acceptance_gate_runs_even_if_all_dependencies_skip(self) -> None:
        workflow = (REPO_ROOT / ".github/workflows/release-acceptance.yml").read_text(encoding="utf-8")
        gate = _extract_job_block(workflow, "outcome")
        self.assertEqual(_extract_job_if(gate), "always()")
        self.assertIn("permissions: {}", gate)
        for forbidden in ("uses:", "secrets.", "environment:", "self-hosted"):
            self.assertNotIn(forbidden, gate)
        dependencies = ("darwin-arm64", "linux-amd64", "windows-amd64", "seal")
        self.assertIn(f"needs: [{', '.join(dependencies)}]", gate)
        self.assertIn(f"needs: [{', '.join(dependencies[:-1])}]", _extract_job_block(workflow, "seal"))
        variables = dict(re.findall(r"(\w+): \$\{\{ needs\.([\w-]+)\.result \}\}", gate))
        self.assertCountEqual(variables.values(), dependencies)
        script = textwrap.dedent(gate.split("run: |\n", 1)[1])
        env = {"GITHUB_EVENT_NAME": "workflow_dispatch", "GITHUB_REPOSITORY_ID": "1409506294",
               "GITHUB_REF": "refs/heads/main", "GITHUB_REF_PROTECTED": "true", "GITHUB_SHA": "a" * 40,
               "GITHUB_WORKFLOW_SHA": "a" * 40, **dict.fromkeys(variables, "success")}

        def run(values: dict[str, str]) -> int:
            return subprocess.run(["bash", "--noprofile", "--norc", "-c", script], capture_output=True,
                                  env={"PATH": os.environ["PATH"], **values}, check=False).returncode

        self.assertEqual(run(env), 0)
        for var in variables:
            for status in ("", "skipped", "failure", "cancelled"):
                with self.subTest(job=var, status=status):
                    self.assertNotEqual(run({**env, var: status}), 0)
        for var, value in (("GITHUB_REF", "refs/heads/topic"), ("GITHUB_REF_PROTECTED", "false"),
                           ("GITHUB_REPOSITORY_ID", "1"), ("GITHUB_EVENT_NAME", "push"), ("GITHUB_WORKFLOW_SHA", "b" * 40)):
            with self.subTest(field=var):
                self.assertNotEqual(run({**env, var: value}), 0)
        self.assertNotEqual(run({**env, "GITHUB_REF": "refs/heads/topic", **dict.fromkeys(variables, "skipped")}), 0)

    def test_failed_public_download_verification_blocks_both_workflows_and_cleanup(self) -> None:
        promotion = (REPO_ROOT / ".github/workflows/promote-release.yml").read_text(encoding="utf-8")
        recovery = (REPO_ROOT / ".github/workflows/recover-release-r2.yml").read_text(encoding="utf-8")
        for workflow in (promotion, recovery):
            self.assertIn("tools/release_post_verify.py", _extract_job_block(workflow, "post-release-verify"))
            self.assertIn("needs.post-release-verify.result", _extract_job_block(workflow, "verify-gate"))
        self.assertNotIn("post-release-cleanup:", recovery)
        for status in ("failure", "skipped", "cancelled"):
            with self.subTest(status=status):
                self.assertEqual(self._run_gate("promotion", {"METADATA_RESULT": "success", "RELEASE_RESULT": "success",
                                                               "VERIFY_RESULT": status}), 1)
                self.assertEqual(self._run_gate("recover", {"APPLY": "true", "ALREADY_COMPLETE": "false",
                                                             "VALIDATE_RESULT": "success", "RECOVER_RESULT": "success",
                                                             "VERIFY_RESULT": status}), 1)
                results = {"metadata": "success", "github-release": "success", "post-release-verify": status,
                           "cache-safety-window": "success"}
                for job in ("cache-safety-window", "post-release-cleanup"):
                    condition = _extract_job_if(_extract_job_block(promotion, job))
                    self.assertFalse(_eval_gha_job_runs(condition, ancestor_results=results, direct_results=results,
                                                        inputs={}, outputs={}, event_name="workflow_dispatch", ref="refs/heads/main"))

    def test_preflight_failure_blocks_release_writes_and_fails_verify_gate(self) -> None:
        release_yml = (REPO_ROOT / ".github/workflows/release.yml").read_text(encoding="utf-8")
        promotion = (REPO_ROOT / ".github/workflows/promote-release.yml").read_text(encoding="utf-8")
        gh_release_block = _extract_job_block(promotion, "github-release")
        gh_release_if = _extract_job_if(gh_release_block)
        cleanup_if = _extract_job_if(_extract_job_block(promotion, "post-release-cleanup"))
        self.assertIn("needs: [metadata, r2-preflight-estimate]", gh_release_block)

        self.assertIn("needs.r2-preflight-estimate.result == 'success'", gh_release_if)
        self.assertEqual(_extract_job_if(_extract_job_block(release_yml, "github-release")), "github.event_name != 'workflow_dispatch'")
        self.assertIn("github.ref_protected", gh_release_if)
        for est_res, expected_runs in (("failure", False), ("skipped", False), ("success", False)):
            with self.subTest(formal_estimate=est_res):
                runs = _eval_gha_job_runs(
                    gh_release_if,
                    ancestor_results={"metadata": "success", "r2-preflight-estimate": est_res, "studio": "success"},
                    direct_results={"metadata": "success", "r2-preflight-estimate": est_res, "studio": "success"},
                    inputs={"draft": False, "candidate_only": False},
                    outputs={"metadata.outputs.allow_release": "true"},
                    event_name="push",
                    ref="refs/tags/v0.0.82",
                )
                self.assertEqual(runs, expected_runs)

        draft_runs = _eval_gha_job_runs(
            gh_release_if,
            ancestor_results={"metadata": "success", "r2-preflight-estimate": "skipped", "studio": "success"},
            direct_results={"metadata": "success", "r2-preflight-estimate": "skipped", "studio": "success"},
            inputs={"draft": True, "candidate_only": False},
            outputs={"metadata.outputs.allow_release": "true"},
            event_name="workflow_dispatch",
            ref="refs/heads/main",
        )
        self.assertFalse(draft_runs)

        cleanup_on_failed_release = _eval_gha_job_runs(
            cleanup_if,
            ancestor_results={"metadata": "success", "github-release": "failure", "post-release-verify": "skipped", "cache-safety-window": "skipped"},
            direct_results={"metadata": "success", "github-release": "failure", "post-release-verify": "skipped", "cache-safety-window": "skipped"},
            inputs={"draft": False, "candidate_only": False},
            outputs={},
            event_name="push",
            ref="refs/tags/v0.0.82",
        )
        self.assertFalse(cleanup_on_failed_release)

        formal_base = {
            "IS_DRAFT": "false", "CANDIDATE_ONLY": "false", "ALLOW_RELEASE": "true", "TRUSTED_REF": "true",
            "METADATA_RESULT": "success", "PREFLIGHT_ESTIMATE_RESULT": "success", "STUDIO_RESULT": "success",
            "CANDIDATE_RESULT": "skipped", "CANDIDATE_PREFLIGHT_RESULT": "skipped",
            "RELEASE_RESULT": "success", "VERIFY_RESULT": "success",
        }
        self.assertEqual(self._run_gate("release", formal_base), 0)
        for bad_est in ("failure", "cancelled", "skipped", ""):
            self.assertEqual(self._run_gate("release", {**formal_base, "PREFLIGHT_ESTIMATE_RESULT": bad_est}), 1)
        self.assertEqual(
            self._run_gate("release", {**formal_base, "PREFLIGHT_ESTIMATE_RESULT": "failure", "RELEASE_RESULT": "skipped", "VERIFY_RESULT": "skipped"}),
            1,
        )

        cand_trusted = {
            "IS_DRAFT": "false", "CANDIDATE_ONLY": "true", "ALLOW_RELEASE": "false", "TRUSTED_REF": "true",
            "METADATA_RESULT": "success", "PREFLIGHT_ESTIMATE_RESULT": "skipped", "STUDIO_RESULT": "success",
            "CANDIDATE_RESULT": "success", "CANDIDATE_PREFLIGHT_RESULT": "success",
            "RELEASE_RESULT": "skipped", "VERIFY_RESULT": "skipped",
        }
        self.assertEqual(self._run_gate("release", cand_trusted), 0)
        for bad_cand_pre in ("failure", "cancelled", "skipped", ""):
            self.assertEqual(self._run_gate("release", {**cand_trusted, "CANDIDATE_PREFLIGHT_RESULT": bad_cand_pre}), 1)
        self.assertEqual(self._run_gate("release", {**cand_trusted, "PREFLIGHT_ESTIMATE_RESULT": "success"}), 1)
        self.assertEqual(self._run_gate("release", {**cand_trusted, "PREFLIGHT_ESTIMATE_RESULT": "failure"}), 1)

        cand_untrusted = {**cand_trusted, "TRUSTED_REF": "false"}
        self.assertEqual(self._run_gate("release", cand_untrusted), 0)
        self.assertEqual(self._run_gate("release", {**cand_untrusted, "CANDIDATE_PREFLIGHT_RESULT": "failure"}), 1)
        self.assertEqual(self._run_gate("release", {**cand_untrusted, "CANDIDATE_PREFLIGHT_RESULT": "skipped"}), 1)

        draft_gate = {
            **formal_base, "IS_DRAFT": "true", "PREFLIGHT_ESTIMATE_RESULT": "skipped",
            "CANDIDATE_RESULT": "success", "VERIFY_RESULT": "skipped",
        }
        self.assertEqual(self._run_gate("release", draft_gate), 0)
        self.assertEqual(self._run_gate("release", {**draft_gate, "PREFLIGHT_ESTIMATE_RESULT": "success"}), 1)

        cand_pre_block = _extract_job_block(release_yml, "candidate-r2-preflight")
        self.assertNotIn("environment: github-release", cand_pre_block)
        self.assertNotIn("secrets.R2_", cand_pre_block)
        self.assertNotIn("secrets.CLOUDFLARE_API_TOKEN", cand_pre_block)
        self.assertIn("--public-only", cand_pre_block)

        est_if = _extract_job_if(_extract_job_block(release_yml, "r2-preflight-estimate"))
        for ref, draft, cand, allow, expected in (
            ("refs/heads/main", False, True, "false", False),
            ("refs/heads/main", True, True, "false", False),
            ("refs/heads/main", True, False, "true", False),
            ("refs/heads/feat/x", False, True, "false", False),
            ("refs/heads/main", False, False, "true", False),
        ):
            with self.subTest(est_combo=(ref, draft, cand)):
                expr = est_if.replace("startsWith(github.ref, 'refs/tags/v')", str(ref.startswith("refs/tags/v")))
                self.assertEqual(
                    _eval_gha_job_runs(
                        expr, ancestor_results={"metadata": "success"}, direct_results={"metadata": "success"},
                        inputs={"draft": draft, "candidate_only": cand}, outputs={"metadata.outputs.allow_release": allow},
                        event_name="workflow_dispatch", ref=ref,
                    ),
                    expected,
                )

        for wf_name in ("engine-radar.yml", "hardware-train.yml"):
            wf_text = (REPO_ROOT / ".github/workflows" / wf_name).read_text(encoding="utf-8")
            stage_step = wf_text.split("id: source_stage\n", 1)[1].split("\n      - name: ", 1)[0]
            self.assertIn("github.ref == 'refs/heads/main'", stage_step, msg=wf_name)
            if wf_name == "engine-radar.yml":
                self.assertIn("inputs.dry_run != true", stage_step)


if __name__ == "__main__":
    unittest.main()
