"""Run real macOS window UI E2E verifying one-click upgrade and execution across engines."""

from __future__ import annotations

import argparse
import json
import os
import shutil
from pathlib import Path

from engines_stage import (
    ALL_UPGRADABLE_ENGINES,
    LIGHTWEIGHT_ENGINES,
    MLX_BASE_VERSION,
    POLYSTRATA_DOWNGRADED_VERSION,
    VLLM_BASE_VERSION,
    StagedEnginesEnv,
    parse_engines_arg,
    stage_engines_environment,
    verify_host_assets_unchanged,
)
from ui_runner_common import (
    add_real_ui_args,
    execute_xcode_suite,
    load_json_dict,
    prepare_real_ui_session,
    terminate_workspace_processes,
    xcode_command,
)

PASS_MARKER = "Test Case '-[PreviewUITests.EnginesRealUITests testAllSupportedEnginesUpgradeAndRun]' passed"
__all__ = [
    "ALL_UPGRADABLE_ENGINES", "LIGHTWEIGHT_ENGINES", "PASS_MARKER", "main",
    "parse_engines_arg", "stage_engines_environment", "verify_post_upgrade_disk_state",
]


def _read_dist_info_version(venv_dir: Path, dist_prefix: str) -> str:
    for meta in sorted(venv_dir.glob(f"lib/python*/site-packages/{dist_prefix}-*.dist-info/METADATA")):
        for line in meta.read_text(encoding="utf-8", errors="replace").splitlines():
            if line.startswith("Version:"):
                return line.partition(":")[2].strip()
    return ""


def _semver_tuple(raw: str) -> tuple[int, ...]:
    base = raw.strip().lstrip("vV").split("+", 1)[0].split("-", 1)[0]
    return tuple(int(seg) for seg in base.split(".") if seg.isdigit())


def verify_post_upgrade_disk_state(workspace: Path, engines: tuple[str, ...]) -> tuple[dict[str, str], list[str]]:
    versions: dict[str, str] = {}
    errors: list[str] = []
    engines_root = workspace / "engines"

    if "llama-cpp" in engines:
        upgraded_llama = ""
        for child in sorted(engines_root.glob("llama-cpp*")):
            if (receipt := child / ".inferyard-managed-engine.json").is_file() and any(child.rglob("llama-server")):
                doc = load_json_dict(receipt)
                ver = str(doc.get("version") or "").strip()
                if doc.get("install_mode") == "binary" and ver and "b10743" not in ver:
                    upgraded_llama = ver
                    break
        if upgraded_llama:
            versions["llama-cpp"] = upgraded_llama
            if (engines_root / "llama-prism-b10743").exists():
                errors.append("replaced llama-prism-b10743 directory was not cleaned up")
        else:
            errors.append("llama-cpp one-click upgrade did not create a verified managed binary")

    if "mlx-lm" in engines:
        mlx_ver = _read_dist_info_version(engines_root / "mlx-lm-managed/venv", "mlx_lm")
        if mlx_ver and _semver_tuple(mlx_ver) > _semver_tuple(MLX_BASE_VERSION):
            versions["mlx-lm"] = mlx_ver
        else:
            errors.append(f"mlx-lm venv was not upgraded past {MLX_BASE_VERSION} (found {mlx_ver!r})")

    if "vllm" in engines:
        vllm_venv = engines_root / "vllm-managed/venv"
        vllm_ver, metal_ver = _read_dist_info_version(vllm_venv, "vllm"), _read_dist_info_version(vllm_venv, "vllm_metal")
        if vllm_ver and metal_ver and _semver_tuple(vllm_ver) > _semver_tuple(VLLM_BASE_VERSION) and _semver_tuple(metal_ver) > _semver_tuple(VLLM_BASE_VERSION):
            versions["vllm"] = f"{vllm_ver} (vllm-metal {metal_ver})"
        else:
            errors.append(f"vllm venv was not upgraded past {VLLM_BASE_VERSION} (vllm={vllm_ver!r}, vllm-metal={metal_ver!r})")

    if "polystrata" in engines:
        upgraded_ps = next(
            (
                ver
                for child in sorted(engines_root.glob("polystrata-*"))
                if (child / "installation.json").is_file() and (child / ".inferyard-runtime.json").is_file()
                and (ver := child.name.removeprefix("polystrata-")) and ver != POLYSTRATA_DOWNGRADED_VERSION
            ),
            "",
        )
        if upgraded_ps:
            versions["polystrata"] = upgraded_ps
        else:
            errors.append("polystrata one-click upgrade did not produce a new polystrata-* directory")

    return versions, errors


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    add_real_ui_args(parser, Path("build/engines-ui-e2e"), allow_test_without_building=True)
    parser.add_argument("--engines", type=str, default="all", help="comma-separated engines, 'lightweight', or 'all'")
    parser.add_argument("--lightweight", action="store_true", help="3-engine lightweight tier with SmolLM2-135M")
    parser.add_argument("--installation", type=Path, default=None, help="local PolyStrata installation.json")
    parser.add_argument("--cache-dir", type=Path, default=Path("build/engines-ui-cache"))
    args = parser.parse_args()
    engines_box: list[tuple[str, ...]] = []

    def _parse_engines() -> None:
        try:
            engines_box.append(parse_engines_arg(args.engines, lightweight=args.lightweight))
        except ValueError as exc:
            parser.error(str(exc))

    cli, output, derived_data, app = prepare_real_ui_session(
        parser, args,
        darwin_error="real-machine Studio engines UI E2E requires macOS, an unlocked desktop, and Xcode",
        bundle_id_prefix="local.inferyard.studio-engines-ui",
        precheck=_parse_engines,
    )
    engines = engines_box[0]
    cache_dir = args.cache_dir.expanduser().resolve()
    cache_dir.mkdir(parents=True, exist_ok=True)
    try:
        staged: StagedEnginesEnv = stage_engines_environment(
            output, cli, cache_dir, engines, polystrata_installation=args.installation
        )
    except FileNotFoundError as exc:
        shutil.rmtree(output, ignore_errors=True)
        parser.error(str(exc))

    try:
        print(f"Engines real UI E2E artifacts: {output}\nSelected engines: {', '.join(engines)}", flush=True)
        env = dict(
            os.environ,
            TEST_RUNNER_INFERYARD_ENGINES_UI_APP=str(app),
            TEST_RUNNER_INFERYARD_ENGINES_UI_HOME=str(staged.home),
            TEST_RUNNER_INFERYARD_ENGINES_UI_HOST_LOCK_DIR=str(staged.host_lock_dir),
            TEST_RUNNER_INFERYARD_ENGINES_UI_ENGINES=",".join(engines),
            TEST_RUNNER_INFERYARD_ENGINES_UI_POLYSTRATA_MODEL=(
                staged.polystrata.model_name if staged.polystrata is not None else ""
            ),
        )
        for api_key in ("INFERYARD_ENGINE_UPDATE_GITHUB_API", "INFERYARD_ENGINE_UPDATE_PYPI_API"):
            if val := os.environ.get(api_key, "").strip():
                env[f"TEST_RUNNER_{api_key}"] = val

        def _post_check(code: int, _log: str) -> tuple[int, dict[str, dict[str, str] | list[str]]]:
            upgraded_versions, upgrade_errors = verify_post_upgrade_disk_state(staged.workspace, engines)
            if code == 0 and upgrade_errors:
                code = 67
                for err_msg in upgrade_errors:
                    print(f"Post-upgrade verification failed: {err_msg}", flush=True)
            if upgraded_versions:
                print(f"Upgraded versions: {json.dumps(upgraded_versions, ensure_ascii=False)}", flush=True)
            return code, {"upgraded_versions": upgraded_versions, "upgrade_errors": upgrade_errors}

        def _on_failure(_log: str) -> None:
            for eng_log in sorted((staged.workspace / "logs").glob("*.log"))[-4:]:
                tail = eng_log.read_text(encoding="utf-8", errors="replace").splitlines()[-80:]
                print(f"=== {eng_log.name} (tail) ===\n" + "\n".join(tail), flush=True)

        return execute_xcode_suite(
            xcode_command(
                derived_data,
                action="test-without-building" if args.test_without_building else "test",
                output=output,
                only_testing="PreviewUITests/EnginesRealUITests",
                timeout=2400,
            ),
            env, output,
            suite="engines-real-lightweight" if engines == LIGHTWEIGHT_ENGINES else "engines-real",
            label="Engines real UI E2E", pass_marker=PASS_MARKER, test_name="EnginesRealUITests",
            extra_manifest={"engines": list(engines), "app": str(app)},
            workspace_for_report=staged.workspace, post_check=_post_check, on_failure=_on_failure,
        )
    finally:
        terminate_workspace_processes(staged.workspace)
        if not args.keep_workspace:
            shutil.rmtree(staged.workspace, ignore_errors=True)
            shutil.rmtree(staged.home / ".cache", ignore_errors=True)
        verify_host_assets_unchanged(staged)


if __name__ == "__main__":
    raise SystemExit(main())
