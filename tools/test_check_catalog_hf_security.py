from __future__ import annotations

from contextlib import redirect_stdout
import hashlib
import io
import json
from pathlib import Path
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
import check_catalog_hf_security as patrol


def _write_catalog(path: Path, repos: list[str]) -> None:
    doc: patrol.CatalogDocument = {
        "models": [{"artifacts": [{"sources": {"hf": {"repo": repo}}} for repo in repos]}]
    }
    path.write_text(json.dumps(doc, indent=2) + "\n", encoding="utf-8")


def _write_raw(path: Path, raw_json: str) -> None:
    path.write_text(raw_json + "\n", encoding="utf-8")


class CatalogHFSecurityPatrolTests(unittest.TestCase):
    def test_extract_hf_repos_deduplicates_and_sorts(self) -> None:
        doc: patrol.CatalogDocument = {
            "models": [
                {
                    "artifacts": [
                        {"sources": {"hf": {"repo": "Qwen/Qwen3-0.6B-GGUF"}}},
                        {"sources": {"hf": {"repo": "Qwen/Qwen3-0.6B-GGUF"}}},
                        {"sources": {"polystrata": {"family": "qwen"}}},
                        {"sources": {"modelscope": {"repo": "Qwen/Qwen3-0.6B-GGUF"}}},
                        {"sources": {"hf": {"repo": "Abiray/Sample-GGUF/"}}},
                    ]
                }
            ]
        }
        self.assertEqual(
            patrol.extract_hf_repos(doc),
            ["Abiray/Sample-GGUF", "Qwen/Qwen3-0.6B-GGUF"],
        )

    def test_clean_catalog_passes_with_zero_exit(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            cat = root / "catalog.json"
            pol = root / "security-policy.json"
            _write_catalog(cat, ["Qwen/Qwen3-0.6B-GGUF", "unsloth/Qwen4-35B-A3B-GGUF"])
            _write_raw(pol, json.dumps({"schema_version": 1, "definition": "model-security-policy.v1", "advisories": []}))
            before_sha = hashlib.sha256(pol.read_bytes()).hexdigest()

            def fake_fetch(url: str, timeout: float, token: str) -> patrol.FetchResult:
                self.assertIn("?securityStatus=true", url)
                return patrol.FetchResult(
                    status_code=200,
                    body=json.dumps({"disabled": False, "securityStatus": {"scansDone": True, "filesWithIssue": []}}),
                )

            out_json = root / "report.json"
            out_md = root / "report.md"
            buf = io.StringIO()
            with redirect_stdout(buf):
                rc = patrol.main(
                    [
                        "--catalog",
                        str(cat),
                        "--policy",
                        str(pol),
                        "--out-json",
                        str(out_json),
                        "--out-markdown",
                        str(out_md),
                        "--fail-on-findings",
                    ],
                    fetcher=fake_fetch,
                    sleep_fn=lambda _: None,
                )
            self.assertEqual(rc, 0)
            parsed = json.loads(buf.getvalue())
            self.assertEqual(parsed["repo_count"], 2)
            self.assertEqual(parsed["clean_count"], 2)
            self.assertEqual(parsed["finding_count"], 0)
            self.assertEqual(hashlib.sha256(pol.read_bytes()).hexdigest(), before_sha)
            self.assertTrue(out_json.is_file())
            self.assertIn("passed `securityStatus`", out_md.read_text(encoding="utf-8"))

    def test_detects_disabled_unsafe_404_403_and_network_error(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            cat = root / "catalog.json"
            pol = root / "security-policy.json"
            _write_catalog(
                cat,
                [
                    "AmbreAi/Qwen4-35B-A3B-Uncensored-GGUF",
                    "Evil/UnsafePickle",
                    "Ghost/DeletedRepo",
                    "Locked/PrivateRepo",
                    "Flaky/NetworkDown",
                ],
            )
            _write_raw(
                pol,
                json.dumps(
                    {
                        "schema_version": 1,
                        "definition": "model-security-policy.v1",
                        "advisories": [
                            {
                                "id": "EVO-SEC-2026-0001",
                                "status": "active",
                                "severity": "block",
                                "scope": "repo",
                                "repo": "AmbreAi/Qwen4-35B-A3B-Uncensored-GGUF",
                                "summary": "Known poisoned repo",
                                "added_at": "2026-12-25",
                            }
                        ],
                    }
                ),
            )
            policy_before = pol.read_bytes()

            def fake_fetch(url: str, timeout: float, token: str) -> patrol.FetchResult:
                if "AmbreAi/Qwen4-35B-A3B-Uncensored-GGUF" in url:
                    return patrol.FetchResult(status_code=200, body=json.dumps({"disabled": True}))
                if "Evil/UnsafePickle" in url:
                    return patrol.FetchResult(
                        status_code=200,
                        body=json.dumps(
                            {
                                "disabled": False,
                                "securityStatus": {
                                    "scansDone": True,
                                    "filesWithIssue": [{"path": "pytorch_model.bin", "level": "unsafe"}],
                                },
                            }
                        ),
                    )
                if "Ghost/DeletedRepo" in url:
                    return patrol.FetchResult(status_code=404, error="HTTP 404")
                if "Locked/PrivateRepo" in url:
                    return patrol.FetchResult(status_code=403, error="HTTP 403")
                return patrol.FetchResult(status_code=0, error="connection reset by peer")

            buf = io.StringIO()
            with redirect_stdout(buf):
                rc = patrol.main(
                    ["--catalog", str(cat), "--policy", str(pol), "--retries", "1", "--fail-on-findings"],
                    fetcher=fake_fetch,
                    sleep_fn=lambda _: None,
                )
            self.assertEqual(rc, 1)
            self.assertEqual(pol.read_bytes(), policy_before)
            parsed = json.loads(buf.getvalue())
            self.assertEqual(parsed["finding_count"], 5)
            by_repo = {item["repo"]: item for item in parsed["findings"]}
            self.assertEqual(by_repo["AmbreAi/Qwen4-35B-A3B-Uncensored-GGUF"]["code"], "repo_disabled")
            self.assertTrue(by_repo["AmbreAi/Qwen4-35B-A3B-Uncensored-GGUF"]["already_blocked"])
            self.assertEqual(by_repo["Evil/UnsafePickle"]["code"], "hf_security_unsafe")
            self.assertIn("pytorch_model.bin", by_repo["Evil/UnsafePickle"]["detail"])
            self.assertEqual(by_repo["Ghost/DeletedRepo"]["code"], "repo_not_found")
            self.assertEqual(by_repo["Locked/PrivateRepo"]["code"], "repo_access_denied")
            self.assertEqual(by_repo["Flaky/NetworkDown"]["code"], "fetch_error")

    def test_retries_transient_503_before_succeeding(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            cat = root / "catalog.json"
            _write_catalog(cat, ["Qwen/Qwen3-0.6B-GGUF"])
            calls = 0

            def fake_fetch(url: str, timeout: float, token: str) -> patrol.FetchResult:
                nonlocal calls
                calls += 1
                if calls == 1:
                    return patrol.FetchResult(status_code=503, error="service unavailable")
                return patrol.FetchResult(
                    status_code=200,
                    body=json.dumps({"disabled": False, "securityStatus": "safe"}),
                )

            report = patrol.patrol_catalog(cat, retries=2, fetcher=fake_fetch, sleep_fn=lambda _: None)
            self.assertEqual(calls, 2)
            self.assertEqual(report.clean_count, 1)
            self.assertEqual(report.finding_count, 0)


if __name__ == "__main__":
    unittest.main()
