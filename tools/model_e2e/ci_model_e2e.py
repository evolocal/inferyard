"""Full-chain model e2e: run the real Go CLI against a live Prism llama-server and
assert the workspace layout contract on macOS, Windows and Linux.

The script is the single entry used by both local pre-flight and CI: it never
downloads anything itself (assets arrive as arguments), starts the service the
way the operator guide prescribes (external process, exact frozen arguments),
then drives init -> device-check -> platform preparation -> bind -> run ->
report for zh-smoke and zh-svg-pelican against the same service. It asserts the
two-directory layout (bench-ops preparation, bench-work holding only the runs
and one studio.json), verifies sealed runs and studio.json via the Go CLI,
verifies scoring end to end, and proves studio.json is unchanged after deleting
bench-ops.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import platform
import shutil
import socket
import subprocess
import sys
import tarfile
import tempfile
import time
import tomllib
import urllib.request
import zipfile
from pathlib import Path
from typing import TypedDict

sys.path.insert(0, str(Path(__file__).resolve().parent))
from linux_candidate import prepare_linux_candidate
from workspace_layout import assert_workspace, slice_smoke_bundle

REPO_ROOT = Path(__file__).resolve().parents[2]
SMOKE_BUNDLE = "zh-smoke"
SVG_BUNDLE = "zh-svg-pelican"
DEFAULT_SMOKE_CASES = 6
_CLI_BIN: Path | None = None

type JsonData = str | int | float | bool | None | list[JsonData] | dict[str, JsonData]
type CandidateIdentity = tuple[str, list[str], str, str | None, dict[str, str], str | None]


class _RequestScore(TypedDict):
    quality: str
    state: str


class _QualitySummary(TypedDict):
    denominator: int
    numerator: int
    complete: bool


class _RunDashboard(TypedDict):
    quality: _QualitySummary


class _StudioRun(TypedDict):
    requests: list[_RequestScore]
    dashboard: _RunDashboard


class StudioDocument(TypedDict):
    runs: list[_StudioRun]


def resolve_cli_bin(cli_arg: Path | None, work_root: Path) -> Path:
    """Resolve the Go inferyard CLI binary from --cli, INFERYARD_CLI, PATH, or go build."""
    if cli_arg is not None:
        resolved = cli_arg.resolve()
        if not resolved.is_file():
            raise SystemExit(f"--cli binary not found: {resolved}")
        return resolved
    env_cli = os.environ.get("INFERYARD_CLI", "").strip()
    if env_cli:
        resolved = Path(env_cli).resolve()
        if not resolved.is_file():
            raise SystemExit(f"INFERYARD_CLI binary not found: {resolved}")
        return resolved
    found = shutil.which("inferyard")
    if found:
        return Path(found).resolve()
    ext = ".exe" if platform.system() == "Windows" else ""
    built = work_root / "bin" / f"inferyard{ext}"
    built.parent.mkdir(parents=True, exist_ok=True)
    res = subprocess.run(
        ["go", "build", "-o", str(built), "./cmd/inferyard"],
        cwd=REPO_ROOT, env={**os.environ, "CGO_ENABLED": "0"},
        capture_output=True, text=True, check=False,
    )
    if res.returncode != 0:
        raise SystemExit(
            f"failed to build Go inferyard binary (exit {res.returncode})\n"
            f"stdout: {res.stdout.strip()}\nstderr: {res.stderr.strip()}"
        )
    return built


def cli(args: list[str], *, check: bool = True) -> tuple[int, JsonData]:
    """Run the Go inferyard CLI binary and return (returncode, parsed stdout JSON)."""
    if _CLI_BIN is None:
        raise SystemExit("CLI binary not initialized")
    completed = subprocess.run([str(_CLI_BIN), *args], capture_output=True, text=True, check=False)
    if check and completed.returncode != 0:
        raise SystemExit(
            f"inferyard {' '.join(args)} failed with {completed.returncode}\n"
            f"stdout: {completed.stdout.strip()}\nstderr: {completed.stderr.strip()}"
        )
    payload = json.loads(completed.stdout) if completed.stdout.strip() else None
    return completed.returncode, payload


def pick_free_port(host: str = "127.0.0.1") -> int:
    """Allocate an ephemeral free loopback TCP port to avoid colliding with host services."""
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as sock:
        sock.bind((host, 0))
        return int(sock.getsockname()[1])


def wait_health(
    url: str,
    timeout_seconds: float = 120.0,
    *,
    process: subprocess.Popen[bytes] | subprocess.Popen[str] | None = None,
) -> None:
    deadline = time.monotonic() + timeout_seconds
    while time.monotonic() < deadline:
        if process is not None and process.poll() is not None:
            raise SystemExit(
                f"service at {url} exited before becoming healthy (exit {process.returncode})"
            )
        try:
            with urllib.request.urlopen(f"{url}/health", timeout=5) as response:
                if json.load(response).get("status") == "ok":
                    if process is not None and process.poll() is not None:
                        raise SystemExit(
                            f"service at {url} exited before becoming healthy (exit {process.returncode})"
                        )
                    return
        except (OSError, ValueError):
            pass
        time.sleep(1.0)
    raise SystemExit(f"service at {url} did not become healthy in {timeout_seconds}s")


def extract_engine(archive: Path, destination: Path) -> Path:
    destination.mkdir(parents=True, exist_ok=True)
    if archive.suffix == ".zip":
        with zipfile.ZipFile(archive) as bundle:
            bundle.extractall(destination)
    else:
        with tarfile.open(archive, "r:gz") as bundle:
            bundle.extractall(destination)
    servers = [p for p in sorted(destination.rglob("llama-server*")) if p.is_file() and p.stem == "llama-server"]
    if len(servers) != 1:
        raise SystemExit(f"expected exactly one llama-server binary, found {servers}")
    binary = servers[0].resolve()
    subprocess.run([str(binary), "--version"], cwd=binary.parent, capture_output=True, timeout=180, check=True)
    return binary


def read_candidate(path: Path) -> CandidateIdentity:
    data = tomllib.loads(path.read_text(encoding="utf-8"))
    engine = data["engine"]
    binary, cwd, env = engine.get("binary_path"), engine.get("working_directory"), engine.get("environment") or {}
    if binary is None:
        inst = json.loads(Path(engine["installation_path"]).read_text(encoding="utf-8"))
        binary = inst["installation"]["executable"]
        cwd = cwd or inst["installation"].get("working_directory")
    return binary, engine["startup_args"], data["endpoint"]["url"], cwd, env, engine.get("adapter")


def prepare_runtime(root: Path, preflight: Path, engine_archive: Path, runtime_archive: Path | None) -> Path:
    """Windows only: prepare the frozen runtime once, shared by both candidates."""
    recommended = json.loads(preflight.read_text(encoding="utf-8"))["recommendation"]["selected"]["mode"]
    if recommended == "cpu":
        profile = "prism-b10743-adfffbe-win-cpu-x64"
    elif recommended == "cuda":
        profile = "prism-b10743-adfffbe-win-cuda-12.4-x64"
        if runtime_archive is None:
            raise SystemExit(
                "preflight recommends cuda; pass --runtime-archive with the "
                "cudart-llama-bin-win-cuda-12.4-x64.zip archive"
            )
    else:
        raise SystemExit(f"unsupported recommended runtime mode: {recommended}")
    assets = root / "assets"
    assets.mkdir(parents=True, exist_ok=True)
    prepare_args = [
        "runtime", "prepare", "--profile", profile,
        "--archive", str(engine_archive.resolve()), "--out", str(assets / "runtime"),
    ]
    if recommended == "cuda" and runtime_archive is not None:
        prepare_args += ["--runtime-archive", str(runtime_archive.resolve())]
    cli(prepare_args)
    return assets / "runtime" / "runtime-receipt.json"


def prepare_candidate(
    root: Path,
    bench_ops: Path,
    bundle: str,
    *,
    preflight: Path,
    model: Path,
    engine_binary: Path | None,
    model_source: Path | None,
    port: int,
) -> Path:
    bundle_path = bench_ops / "bundles" / f"{bundle}.json"
    results, system, out = root / "bench-work" / "results", platform.system(), bench_ops / "candidate"
    source_args = ["--model-source", str(model_source)] if model_source else []
    if system == "Darwin":
        cli([
            "config", "create", "--preflight", str(preflight), "--engine", str(engine_binary),
            "--bundle", str(bundle_path), "--results", str(results), "--port", str(port),
            "--out", str(out), *source_args,
        ])
        return out / "candidate.toml"
    if system == "Windows":
        receipt = root / "assets" / "runtime" / "runtime-receipt.json"
        cli([
            "config", "create", "--preflight", str(preflight), "--runtime-receipt", str(receipt),
            "--bundle", str(bundle_path), "--results", str(results), "--port", str(port),
            "--out", str(out), *source_args,
        ])
        return out / "candidate.toml"
    if system == "Linux":
        assert engine_binary is not None
        return prepare_linux_candidate(
            cli, root, bench_ops, bundle, model=model, engine_binary=engine_binary,
            source_args=source_args, port=port,
        )
    raise SystemExit(f"unsupported platform {system}")


def assert_scoring(document: StudioDocument, smoke_cases: int) -> dict[str, int]:
    """Prove the real scoring pipeline ran on real model output, not just wiring."""
    smoke = next(run for run in document["runs"] if len(run["requests"]) == smoke_cases)
    svg = next(run for run in document["runs"] if len(run["requests"]) == 1)
    quality = smoke["dashboard"]["quality"]
    if quality["denominator"] != smoke_cases or quality["complete"] is not True:
        raise SystemExit(f"smoke quality denominator incomplete: {quality}")
    states = [row["quality"] for row in smoke["requests"]]
    if any(state not in ("pass", "fail") for state in states):
        raise SystemExit(f"smoke cases were not quality-scored: {sorted(set(states))}")
    if any(row["state"] != "completed" for row in smoke["requests"]):
        raise SystemExit("smoke run contains requests that did not complete")
    if quality["numerator"] != states.count("pass"):
        raise SystemExit(f"dashboard numerator {quality['numerator']} != pass count {states.count('pass')}")
    if svg["requests"][0]["quality"] != "not_applicable":
        req0 = svg["requests"][0]
        stop_reason = svg.get("summary", {}).get("stop_reason") if isinstance(svg, dict) else None
        raise SystemExit(
            f"svg run lost its not_applicable score: state={req0.get('state')!r} "
            f"quality={req0.get('quality')!r} stop_reason={stop_reason!r}"
        )
    if len(document["runs"]) != 2:
        raise SystemExit("Studio document must hold exactly the two measured runs")
    return {"pass": states.count("pass"), "fail": states.count("fail"), "denominator": quality["denominator"]}


def _validate_studio_schema(schema: dict[str, JsonData], studio_path: Path) -> None:
    """Validate studio.json against the full Draft 2020-12 studio_report schema."""
    with tempfile.TemporaryDirectory() as tmp:
        schema_path = Path(tmp) / "studio_report.schema.json"
        schema_path.write_text(json.dumps(schema, ensure_ascii=False) + "\n", encoding="utf-8")
        go_bin = shutil.which("go")
        if go_bin:
            cmd = [
                go_bin, "run", "./cmd/export-schemas",
                "--validate-schema", str(schema_path),
                "--file", str(studio_path),
            ]
        elif shutil.which("mise"):
            cmd = [
                "mise", "exec", "--", "go", "run", "./cmd/export-schemas",
                "--validate-schema", str(schema_path),
                "--file", str(studio_path),
            ]
        else:
            raise SystemExit("go toolchain is required to validate studio.json against studio_report.schema.json")
        res = subprocess.run(
            cmd, cwd=REPO_ROOT, env={**os.environ, "CGO_ENABLED": "0"},
            capture_output=True, text=True, check=False,
        )
        if res.returncode != 0:
            raise SystemExit(
                f"studio.json failed studio_report schema validation (exit {res.returncode}):\n"
                f"{res.stderr.strip() or res.stdout.strip()}"
            )


def validate_studio(report: Path, run_dirs: list[Path]) -> tuple[StudioDocument, str]:
    """Verify sealed runs via Go CLI and validate studio.json against the full exported schema."""
    for run_dir in run_dirs:
        _, verified = cli(["verify", "--path", str(run_dir)])
        if verified.get("status") != "verified" or verified.get("completeness") != "complete":
            raise SystemExit(f"sealed run verify failed for {run_dir}: {verified}")
    _, schema = cli(["--schema", "studio_report"])
    if not isinstance(schema, dict) or not schema.get("$id"):
        raise SystemExit(f"invalid exported studio_report schema: {schema}")
    studio_path = report / "studio.json"
    _validate_studio_schema(schema, studio_path)
    raw = studio_path.read_bytes()
    document = json.loads(raw)
    return document, hashlib.sha256(raw).hexdigest()


def run_leg(bench_ops: Path, candidate: Path, *, pid: int, url: str) -> Path:
    """Bind the shared live service and execute one bundle end to end."""
    bound_dir = bench_ops / "bound" / "service-1"
    _, bound = cli([
        "config", "bind", "--candidate", str(candidate), "--pid", str(pid),
        "--endpoint", url, "--out", str(bound_dir),
    ])
    if bound["status"] != "prepared":
        raise SystemExit(f"bind failed: {bound['status']}")
    _, run = cli(["run", "--config", str(bound_dir / "config.toml")])
    if run["status"] != "finished" or run["completeness"] != "complete":
        raise SystemExit(f"run failed: {run['status']} / {run['completeness']}")
    return Path(run["evidence_dir"])


def main() -> int:
    global _CLI_BIN
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--cli", type=Path, default=None,
        help="path to standalone Go inferyard binary (defaults to INFERYARD_CLI, PATH, or go build)",
    )
    parser.add_argument("--model", type=Path, required=True)
    parser.add_argument("--engine-archive", type=Path, required=True)
    parser.add_argument("--runtime-archive", type=Path, help="cudart archive required for Windows cuda")
    parser.add_argument("--model-source", type=Path, help="remote_model_source record from `model acquire`")
    parser.add_argument(
        "--smoke-cases", type=int, default=DEFAULT_SMOKE_CASES,
        help="number of balanced zh-smoke cases to execute (default: 6; pass 24 for full bundle)",
    )
    parser.add_argument("--out", type=Path, required=True)
    args = parser.parse_args()

    root = args.out.resolve()
    if root.exists():
        raise SystemExit(f"--out must not exist: {root}")
    root.mkdir(parents=True)
    _CLI_BIN = resolve_cli_bin(args.cli, root)

    bench_ops_smoke, bench_ops_svg, bench_work = root / "bench-ops-smoke", root / "bench-ops-svg", root / "bench-work"
    _, smoke_init = cli(["init", "--out", str(bench_ops_smoke), "--bundle", SMOKE_BUNDLE])
    smoke_bundle_path = bench_ops_smoke / "bundles" / f"{SMOKE_BUNDLE}.json"
    smoke_cases = slice_smoke_bundle(smoke_bundle_path, args.smoke_cases)
    cli(["bundles", "verify", str(smoke_bundle_path)])
    cli(["init", "--out", str(bench_ops_svg), "--bundle", SVG_BUNDLE])
    preflight = bench_ops_smoke / "preflight" / "device-1" / "device-preflight.json"
    cli(["device-check", "--model", str(args.model), "--out", str(preflight.parent), "--json"])
    if smoke_init["status"] != "prepared":
        raise SystemExit(f"init failed: {smoke_init['status']}")

    engine_binary = extract_engine(args.engine_archive, root / "assets" / "engine") if platform.system() != "Windows" else None
    if platform.system() == "Windows":
        prepare_runtime(root, preflight, args.engine_archive, args.runtime_archive)
    service_port = pick_free_port()
    smoke_candidate = prepare_candidate(
        root, bench_ops_smoke, SMOKE_BUNDLE, preflight=preflight,
        model=args.model, engine_binary=engine_binary, model_source=args.model_source,
        port=service_port,
    )
    svg_candidate = prepare_candidate(
        root, bench_ops_svg, SVG_BUNDLE, preflight=preflight,
        model=args.model, engine_binary=engine_binary, model_source=args.model_source,
        port=service_port,
    )
    identity = read_candidate(smoke_candidate)
    if identity != read_candidate(svg_candidate):
        raise SystemExit("candidates disagree on the frozen service identity")

    binary, startup_args, url, service_cwd, service_env, adapter = identity
    popen_env = {**os.environ, **service_env} if service_env else None
    server_log = (root / "server.log").open("w", encoding="utf-8")
    try:
        service = subprocess.Popen(
            [binary, *startup_args], cwd=service_cwd, env=popen_env,
            stdout=server_log, stderr=subprocess.STDOUT,
        )
        try:
            wait_health(url, process=service)
            smoke_dir = run_leg(bench_ops_smoke, smoke_candidate, pid=service.pid, url=url)
            svg_dir = run_leg(bench_ops_svg, svg_candidate, pid=service.pid, url=url)
            cli(["report", "--runs", str(smoke_dir), str(svg_dir), "--out", str(bench_work / "report")])
            document, studio_sha256 = validate_studio(bench_work / "report", [smoke_dir, svg_dir])
            workspace_files = assert_workspace(
                bench_work, [smoke_dir, svg_dir], include_safety_checks=(adapter == "local_openai_v1"),
            )
            quality = assert_scoring(document, smoke_cases)
        finally:
            service.terminate()
            try:
                service.wait(timeout=30)
            except subprocess.TimeoutExpired:
                service.kill()
    finally:
        server_log.close()

    shutil.rmtree(bench_ops_smoke)
    shutil.rmtree(bench_ops_svg)
    unchanged = hashlib.sha256((bench_work / "report/studio.json").read_bytes()).hexdigest()
    if unchanged != studio_sha256:
        raise SystemExit("studio.json changed after bench-ops cleanup")

    summary = {
        "platform": f"{platform.system()}-{platform.machine()}",
        "smoke_run_dir": smoke_dir.name,
        "svg_run_dir": svg_dir.name,
        "smoke_quality": quality,
        "workspace_files": workspace_files,
        "studio_json_sha256": studio_sha256,
        "schema_validated": True,
        "studio_json_unchanged_after_cleanup": True,
        "bench_ops_deleted": True,
    }
    print(json.dumps(summary, ensure_ascii=False))
    return 0


if __name__ == "__main__":
    sys.exit(main())
