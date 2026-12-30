"""Linux candidate preparation helpers for ci_model_e2e.py (pure stdlib)."""

from __future__ import annotations

import json
import re
import subprocess
import tomllib
from collections.abc import Callable, Sequence
from pathlib import Path

_BARE_KEY_RE = re.compile(r"^[A-Za-z0-9_-]+$")
_PRISM_VERSION_RE = re.compile(r"\bversion:\s*(\d+)\s*\(([0-9a-f]{7,40})\)")
_PRISM_BUILD_COMMIT_RE = re.compile(r"\(\s*build\s+(\d+)\s*,\s*commit\s+([0-9a-f]{7,40})\s*\)")
_PRISM_RELEASE_RE = re.compile(r"\b(?:prism-)?b(\d+)-([0-9a-f]{7,40})\b")

type TomlValue = bool | int | float | str | list[TomlValue] | dict[str, TomlValue]
type CliPayload = str | int | float | bool | None | list[CliPayload] | dict[str, CliPayload]
type CliFn = Callable[[list[str]], tuple[int, CliPayload]]


def _read_trimmed(path: Path) -> str | None:
    try:
        text = path.read_text(encoding="utf-8", errors="replace").strip()
    except OSError:
        return None
    return text or None


def _linux_environment_snapshot(sys_root: Path = Path("/sys")) -> dict[str, str | bool | None]:
    """Read Linux sysfs power/cpufreq fields matching internal/platforms/linux_env_linux.go."""
    cpufreq = sys_root / "devices/system/cpu/cpu0/cpufreq"
    ac_online: bool | None = None
    ps_dir = sys_root / "class/power_supply"
    if ps_dir.is_dir():
        states: list[bool] = []
        for entry in sorted(ps_dir.iterdir()):
            typ = _read_trimmed(entry / "type")
            if typ not in {"Mains", "USB", "USB_C"}:
                continue
            online = _read_trimmed(entry / "online")
            if online in {"0", "1"}:
                states.append(online == "1")
        if states:
            ac_online = any(states)
    return {
        "profile": _read_trimmed(sys_root / "firmware/acpi/platform_profile"),
        "governor": _read_trimmed(cpufreq / "scaling_governor"),
        "epp": _read_trimmed(cpufreq / "energy_performance_preference"),
        "ac_online": ac_online,
    }


def _toml_key(key: str) -> str:
    return key if _BARE_KEY_RE.fullmatch(key) else json.dumps(key, ensure_ascii=False)


def _toml_value(value: TomlValue) -> str:
    if isinstance(value, bool):
        return "true" if value else "false"
    if isinstance(value, (int, float)):
        return repr(value)
    if isinstance(value, str):
        return json.dumps(value, ensure_ascii=False)
    if isinstance(value, list):
        return "[" + ", ".join(_toml_value(item) for item in value) + "]"
    if isinstance(value, dict):
        pairs = ", ".join(f"{_toml_key(str(k))} = {_toml_value(v)}" for k, v in value.items())
        return "{" + pairs + "}"
    raise TypeError(f"unsupported TOML value: {type(value).__name__}")


def _render_toml_table(doc: dict[str, TomlValue], prefix: list[str], lines: list[str]) -> None:
    scalars = [(k, v) for k, v in doc.items() if not isinstance(v, dict)]
    tables = [(k, v) for k, v in doc.items() if isinstance(v, dict)]
    if prefix and (scalars or not tables):
        if lines:
            lines.append("")
        lines.append("[" + ".".join(_toml_key(p) for p in prefix) + "]")
    for k, v in scalars:
        lines.append(f"{_toml_key(k)} = {_toml_value(v)}")
    for k, v in tables:
        _render_toml_table(v, [*prefix, k], lines)


def _render_toml(doc: dict[str, TomlValue]) -> str:
    lines: list[str] = []
    _render_toml_table(doc, [], lines)
    return "\n".join(lines) + "\n"


def _detect_prism_release(engine_binary: Path) -> str | None:
    """Detect the Prism/llama.cpp build release (`prism-b<num>-<hash>`) from `--version`."""
    try:
        res = subprocess.run(
            [str(engine_binary), "--version"],
            cwd=engine_binary.parent,
            capture_output=True,
            text=True,
            encoding="utf-8",
            errors="replace",
            timeout=30,
            check=False,
        )
    except OSError:
        return None
    combined = f"{res.stdout}\n{res.stderr}"
    for pattern in (_PRISM_VERSION_RE, _PRISM_BUILD_COMMIT_RE, _PRISM_RELEASE_RE):
        if match := pattern.search(combined):
            return f"prism-b{match.group(1)}-{match.group(2)}"
    return None


def fill_linux_template(
    template: Path,
    out_dir: Path,
    *,
    bundle: str,
    assets: Path,
    details: dict[str, CliPayload],
    results: Path,
    port: int = 48857,
    engine_release: str | None = None,
) -> Path:
    model_info = details["model"]
    template_info = details["template"]
    engine_info = details["engine"]
    if not isinstance(model_info, dict) or not isinstance(template_info, dict) or not isinstance(engine_info, dict):
        raise SystemExit("config assets output missing model/template/engine details")
    startup_args = [
        "-m",
        str(model_info["path"]),
        "-ngl",
        "0",
        "-t",
        "4",
        "-tb",
        "4",
        "-c",
        "4096",
        "-np",
        "1",
        "--host",
        "127.0.0.1",
        "--port",
        str(port),
        "--no-webui",
        "--reasoning",
        "off",
        "--jinja",
        "--chat-template-kwargs",
        '{"enable_thinking":false}',
        "--no-cache-prompt",
        "--no-cache-idle-slots",
        "--cache-ram",
        "0",
        "--slots",
    ]
    observed = _linux_environment_snapshot()
    required = {
        "profile": observed.get("profile"),
        "governor": observed.get("governor"),
        "ac_online": observed.get("ac_online"),
    }
    unavailable = sorted(key for key, value in required.items() if value is None)
    if unavailable:
        raise SystemExit(
            f"linux environment fields unavailable: {unavailable}; "
            "this machine does not satisfy the strict Linux environment admission"
        )
    epp = observed.get("epp")
    replacements = {
        "REPLACE_DEVICE_ID": "ci-linux-x64",
        "REPLACE_MODEL_NAME": "InferYard Tiny Gemma4 VL",
        "REPLACE_MODEL_REVISION": "local",
        "REPLACE_MODEL_PATH": json.dumps(str(model_info["path"]))[1:-1],
        "REPLACE_ASSET_DIR": json.dumps(assets.name)[1:-1],
        "REPLACE_TEMPLATE_SHA256": str(template_info["sha256"]),
        "REPLACE_ENGINE_PATH": json.dumps(str(engine_info["path"]))[1:-1],
        "REPLACE_ENGINE_SHA256": str(engine_info["sha256"]),
        '"REPLACE_EXACT_STARTUP_ARGUMENTS"': ", ".join(json.dumps(item) for item in startup_args),
        'url = "http://127.0.0.1:48857"': f'url = "http://127.0.0.1:{port}"',
        "REPLACE_SELECTED_BUNDLE": bundle,
        "REPLACE_BUNDLE_VERSION": json.loads(
            (out_dir / "bundles" / f"{bundle}.json").read_text(encoding="utf-8")
        )["version"],
        "REPLACE_ACTUAL_BACKGROUND_LOAD": "ci disposable runner",
        'reasoning_mode = "on"': 'reasoning_mode = "off"',
        "\nthreads = 1": "\nthreads = 4",
        "\nthreads_batch = 1": "\nthreads_batch = 4",
        '"../results"': json.dumps(str(results)),
        '"REPLACE_MEMORY_BUDGET_BYTES"': "268435456",
        '"REPLACE_DISK_BUDGET_BYTES"': "5368709120",
        'profile = "unknown"': f'profile = "{required["profile"]}"',
        'governor = "unknown"': f'governor = "{required["governor"]}"',
        'epp = "unknown"': (
            f'epp = "{epp}"' if epp is not None else 'epp = "unknown"\nrequire_epp_match = false'
        ),
        "\nac_online = true": f"\nac_online = {str(required['ac_online']).lower()}",
        "\nseed = 42": "\nseed = 1",
        'seed_support = "unknown"': 'seed_support = "supported"',
    }
    text = template.read_text(encoding="utf-8")
    if engine_release:
        updated, count = re.subn(
            r'(?m)^release\s*=\s*"[^"]*"',
            f"release = {json.dumps(engine_release)}",
            text,
            count=1,
        )
        if count != 1:
            raise SystemExit("linux template lost engine release field")
        text = updated
    for old, new in replacements.items():
        if old not in text:
            raise SystemExit(f"linux template lost placeholder {old}")
        text = text.replace(old, new)
    candidate_dir = out_dir / "candidate"
    candidate_dir.mkdir(parents=True)
    path = candidate_dir / "candidate.toml"
    path.write_text(text, encoding="utf-8")
    return path


def prepare_linux_candidate(
    cli_fn: CliFn,
    root: Path,
    bench_ops: Path,
    bundle: str,
    *,
    model: Path,
    engine_binary: Path,
    source_args: Sequence[str],
    port: int = 48857,
) -> Path:
    """Prepare a Linux candidate via strict template on bare-metal or local-engine installation on VMs."""
    bundle_path = bench_ops / "bundles" / f"{bundle}.json"
    results = root / "bench-work" / "results"
    out = bench_ops / "candidate"
    observed = _linux_environment_snapshot()
    if not all(observed.get(key) is not None for key in ("profile", "governor", "ac_online")):
        installation = root / "assets" / "linux-installation.json"
        if not installation.is_file():
            cli_fn(
                [
                    "engine",
                    "init-installation",
                    "--family",
                    "llama-cpp",
                    "--executable",
                    str(engine_binary),
                    "--out",
                    str(installation),
                ]
            )
        cli_fn(
            [
                "config",
                "create",
                "--installation",
                str(installation),
                "--model",
                str(model),
                "--context-size",
                "4096",
                "--bundle",
                str(bundle_path),
                "--results",
                str(results),
                "--port",
                str(port),
                "--out",
                str(out),
                *source_args,
            ]
        )
        candidate_path = out / "candidate.toml"
        doc = tomllib.loads(candidate_path.read_text(encoding="utf-8"))
        doc["conditions"]["environment_admission"] = {
            "definition": "environment-admission.v2",
            "required_fields": [],
        }
        candidate_path.write_text(_render_toml(doc), encoding="utf-8")
        return candidate_path
    assets = bench_ops / "assets" / "local-model"
    _, payload = cli_fn(
        [
            "config",
            "assets",
            "--model",
            str(model),
            "--engine",
            str(engine_binary),
            "--out",
            str(assets),
        ]
    )
    details = payload.get("details") if isinstance(payload, dict) else None
    if not isinstance(details, dict):
        raise SystemExit("config assets did not return details payload")
    return fill_linux_template(
        bench_ops / "configs" / "linux.example.toml",
        bench_ops,
        bundle=bundle,
        assets=assets,
        details=details,
        results=results,
        port=port,
        engine_release=_detect_prism_release(engine_binary),
    )
