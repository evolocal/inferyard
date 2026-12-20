"""Minimal native Windows Studio release smoke runner driven by Win32 UI Automation."""

from __future__ import annotations

import json
import shutil
import subprocess
import sys
import time
from collections.abc import Sequence
from dataclasses import dataclass
from pathlib import Path

from smoke_common import (
    EXIT_PASS, EXIT_SKIPPED_BUSY, EXIT_SKIPPED_OFFLINE, SubprocessRunner,
    build_isolated_env, build_smoke_arg_parser, capture_host_inferyard_snapshot,
    dedupe_nonempty_texts, finalize_tree_report, prepare_binary_or_dry_run,
    wait_for_graceful_exit, write_skip_report,
)

SUITE_NAME, DEFAULT_OUT_DIR, MAX_UIA_NODES = "windows-uia-smoke", Path("build/windows-uia-smoke"), 512

# Prefer Windows PowerShell 5.1 (always ships UIAutomationClient/Types in .NET Framework).
DESKTOP_CHECK_PS = r"""
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
$res = @{ interactive = [System.Environment]::UserInteractive; desktop_unlocked = $false; uia_available = $false; reason = "" }
if (-not $res.interactive) { $res.reason = "Windows session is non-interactive"; $res | ConvertTo-Json -Compress; exit 0 }
Add-Type -TypeDefinition 'using System; using System.Runtime.InteropServices; public static class StudioDesktopProbe { [DllImport("user32.dll", SetLastError = true)] public static extern IntPtr OpenInputDesktop(uint f, bool i, uint a); [DllImport("user32.dll", SetLastError = true)] public static extern bool CloseDesktop(IntPtr h); }'
$h = [StudioDesktopProbe]::OpenInputDesktop(0, $false, 1)
if ($h -eq [IntPtr]::Zero) { $res.reason = "Windows desktop is locked or inaccessible"; $res | ConvertTo-Json -Compress; exit 0 }
[void][StudioDesktopProbe]::CloseDesktop($h); $res.desktop_unlocked = $true
try {
    Add-Type -AssemblyName UIAutomationClient, UIAutomationTypes -ErrorAction Stop
    if ($null -eq [System.Windows.Automation.AutomationElement]::RootElement) { throw "RootElement is null" }
    $res.uia_available = $true
} catch { $res.reason = "UIAutomationClient unavailable: $($_.Exception.Message)" }
$res | ConvertTo-Json -Compress
""".strip()

UIA_PROBE_PS = r"""
param([int]$TargetPid, [double]$TimeoutSec, [int]$MaxNodes)
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
Add-Type -AssemblyName UIAutomationClient, UIAutomationTypes -ErrorAction Stop
$res = @{ found = $false; window_title = ""; nodes = @(); control_count = 0; closed = $false; error = "" }
$root = [System.Windows.Automation.AutomationElement]::RootElement
$cond = New-Object System.Windows.Automation.PropertyCondition([System.Windows.Automation.AutomationElement]::ProcessIdProperty, $TargetPid)
$walker = [System.Windows.Automation.TreeWalker]::ControlViewWalker
$deadline = [DateTime]::UtcNow.AddSeconds($TimeoutSec); $win = $null; $count = 0
$names = New-Object System.Collections.Generic.List[string]
while ([DateTime]::UtcNow -lt $deadline) {
    if (-not (Get-Process -Id $TargetPid -ErrorAction SilentlyContinue)) { $res.error = "Studio process exited before UIA window appeared"; $res | ConvertTo-Json -Compress; exit 0 }
    $wins = $root.FindAll([System.Windows.Automation.TreeScope]::Children, $cond)
    if ($wins.Count -gt 0) {
        $win = $wins.Item(0); $res.found = $true; $res.window_title = [string]$win.Current.Name; $names.Clear(); $count = 0
        $stack = New-Object System.Collections.Generic.Stack[System.Windows.Automation.AutomationElement]; $stack.Push($win)
        while ($stack.Count -gt 0 -and $count -lt $MaxNodes) {
            $cur = $stack.Pop(); $count++
            try {
                $n = [string]$cur.Current.Name; if (-not [string]::IsNullOrWhiteSpace($n)) { $names.Add($n) }
                $child = $walker.GetFirstChild($cur)
                while ($null -ne $child -and $count -lt $MaxNodes) { $stack.Push($child); $child = $walker.GetNextSibling($child) }
            } catch [System.Windows.Automation.ElementNotAvailableException] {}
        }
        if ($names.Count -gt 1) { break }
    }
    Start-Sleep -Milliseconds 250
}
if ($null -eq $win) { $res.error = "Timed out waiting for Studio top-level UIA window"; $res | ConvertTo-Json -Compress; exit 0 }
$res.nodes = @($names.ToArray()); $res.control_count = $count
try {
    $pat = $null
    if ($win.TryGetCurrentPattern([System.Windows.Automation.WindowPattern]::Pattern, [ref]$pat)) { $pat.Close(); $res.closed = $true }
    elseif ($p = Get-Process -Id $TargetPid -ErrorAction SilentlyContinue) { $res.closed = [bool]$p.CloseMainWindow() }
} catch { $res.error = "Failed to close Studio window cleanly: $($_.Exception.Message)" }
$res | ConvertTo-Json -Compress
""".strip()

LEFTOVER_PROCESSES_PS = r"""
param([int]$TargetPid, [string]$RunDir)
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
$pids = @(Get-CimInstance Win32_Process | Where-Object {
    $_.ProcessId -eq $TargetPid -or (($_.Name -in @("inferyard-studio.exe", "inferyardd.exe")) -and $_.CommandLine -and $_.CommandLine.Contains($RunDir))
} | ForEach-Object { [int]$_.ProcessId })
@{ pids = $pids } | ConvertTo-Json -Compress
""".strip()


@dataclass(frozen=True)
class WindowsDesktopCheck:
    available: bool
    reason: str = ""


@dataclass(frozen=True)
class UiaProbeResult:
    found: bool
    window_title: str
    nodes: tuple[str, ...]
    control_count: int
    closed: bool
    error: str = ""


def resolve_powershell() -> str | None:
    return shutil.which("powershell") or shutil.which("pwsh")


def _extract_json_line(stdout: str) -> str:
    for line in reversed(stdout.splitlines()):
        stripped = line.strip()
        if stripped.startswith("{") and stripped.endswith("}"):
            return stripped
    return stdout.strip()


def _ps_command(shell: str, script: str) -> list[str]:
    return [shell, "-NoProfile", "-NonInteractive", "-Command", script]


def parse_desktop_check_output(stdout: str, stderr: str, returncode: int) -> WindowsDesktopCheck:
    if returncode != 0:
        return WindowsDesktopCheck(False, f"PowerShell desktop check failed: {(stderr or stdout).strip() or f'exit {returncode}'}")
    try:
        doc = json.loads(_extract_json_line(stdout))
    except json.JSONDecodeError as exc:
        return WindowsDesktopCheck(False, f"Invalid desktop probe JSON: {exc}")
    if not isinstance(doc, dict):
        return WindowsDesktopCheck(False, "Desktop probe did not return a JSON object")
    if doc.get("interactive") is True and doc.get("desktop_unlocked") is True and doc.get("uia_available") is True:
        return WindowsDesktopCheck(True)
    return WindowsDesktopCheck(False, str(doc.get("reason") or "Interactive unlocked Windows desktop with UIA is required"))


def parse_uia_probe_output(stdout: str, stderr: str, returncode: int) -> UiaProbeResult:
    if returncode != 0:
        return UiaProbeResult(False, "", (), 0, False, f"PowerShell UIA probe failed: {(stderr or stdout).strip() or f'exit {returncode}'}")
    try:
        doc = json.loads(_extract_json_line(stdout))
    except json.JSONDecodeError as exc:
        return UiaProbeResult(False, "", (), 0, False, f"Invalid UIA probe JSON: {exc}")
    if not isinstance(doc, dict):
        return UiaProbeResult(False, "", (), 0, False, "UIA probe did not return a JSON object")
    raw_nodes = doc.get("nodes")
    node_list = [raw_nodes] if isinstance(raw_nodes, str) else (
        [str(item) for item in raw_nodes if isinstance(item, str)] if isinstance(raw_nodes, list) else []
    )
    raw_count = doc.get("control_count", len(node_list))
    count = int(raw_count) if isinstance(raw_count, int) else len(node_list)
    return UiaProbeResult(
        bool(doc.get("found", False)), str(doc.get("window_title") or ""),
        dedupe_nonempty_texts(node_list), count, bool(doc.get("closed", False)), str(doc.get("error") or ""),
    )


def parse_leftover_pids(stdout: str) -> tuple[int, ...]:
    if not stdout.strip():
        return ()
    try:
        doc = json.loads(_extract_json_line(stdout))
    except json.JSONDecodeError:
        return ()
    raw = doc.get("pids") if isinstance(doc, dict) else None
    if isinstance(raw, int):
        return (raw,)
    if isinstance(raw, list):
        return tuple(sorted({int(item) for item in raw if isinstance(item, int)}))
    return ()


def check_windows_desktop(
    *, powershell: str | None = None, runner: SubprocessRunner = subprocess.run
) -> WindowsDesktopCheck:
    shell = resolve_powershell() if powershell is None else powershell
    if not shell:
        return WindowsDesktopCheck(False, "PowerShell executable not found in PATH")
    try:
        proc = runner(_ps_command(shell, DESKTOP_CHECK_PS), capture_output=True, text=True, timeout=20.0, check=False)
    except (OSError, subprocess.SubprocessError) as exc:
        return WindowsDesktopCheck(False, f"PowerShell invocation failed: {exc}")
    return parse_desktop_check_output(proc.stdout, proc.stderr, int(proc.returncode))


def _query_leftovers(shell: str, pid: int, run_dir: Path) -> tuple[int, ...]:
    escaped = str(run_dir).replace("'", "''")
    script = f"& {{ {LEFTOVER_PROCESSES_PS} }} {pid} '{escaped}'"
    proc = subprocess.run(_ps_command(shell, script), capture_output=True, text=True, encoding="utf-8", timeout=15.0, check=False)
    return parse_leftover_pids(proc.stdout) if proc.returncode == 0 else ()


def main(
    argv: Sequence[str] | None = None, *, platform_name: str | None = None, host_home: Path | None = None
) -> int:
    parser = build_smoke_arg_parser(__doc__ or "Windows UIA Studio smoke runner.", DEFAULT_OUT_DIR)
    args = parser.parse_args(list(argv) if argv is not None else None)
    plat = sys.platform if platform_name is None else platform_name
    if plat != "win32":
        print(f"Windows UIA smoke requires win32; current platform is {plat}", file=sys.stderr)
        return EXIT_SKIPPED_OFFLINE
    if args.timeout <= 0:
        parser.error("--timeout must be positive")
    started, shell = time.perf_counter(), resolve_powershell()
    desktop = check_windows_desktop(powershell=shell)
    if args.check_desktop:
        if not desktop.available:
            print(desktop.reason, file=sys.stderr)
            return EXIT_SKIPPED_BUSY
        print("Windows interactive desktop and UIAutomationClient ready", flush=True)
        return EXIT_PASS
    out_dir = args.out_dir.expanduser().resolve()
    out_dir.mkdir(parents=True, exist_ok=True)
    if not desktop.available or shell is None:
        return write_skip_report(
            SUITE_NAME, plat, out_dir, binary=args.binary, locale=args.locale, started=started,
            exit_code=EXIT_SKIPPED_BUSY, accessibility_mode="uia", reason=desktop.reason or "PowerShell unavailable",
        )
    isolated = build_isolated_env(out_dir, locale=args.locale, target_platform="win32")
    binary, early_rc = prepare_binary_or_dry_run(
        SUITE_NAME, plat, args, out_dir, started,
        accessibility_mode="uia", dry_run_detail=f"shell={shell}", target_platform="win32",
    )
    if early_rc is not None or binary is None:
        return EXIT_PASS if early_rc is None else early_rc

    host_snapshot, errors, leftovers = capture_host_inferyard_snapshot(host_home), [], ()
    probe = UiaProbeResult(False, "", (), 0, False, "UIA probe did not run")
    proc: subprocess.Popen[bytes] | None = None
    try:
        with (out_dir / "studio.log").open("wb") as log_fh:
            proc = subprocess.Popen([str(binary)], env=isolated.env, stdout=log_fh, stderr=subprocess.STDOUT)
            script = f"& {{ {UIA_PROBE_PS} }} {proc.pid} {args.timeout:.2f} {MAX_UIA_NODES}"
            ps_res = subprocess.run(_ps_command(shell, script), capture_output=True, text=True, encoding="utf-8", timeout=args.timeout + 20.0, check=False)
            probe = parse_uia_probe_output(ps_res.stdout, ps_res.stderr, int(ps_res.returncode))
            errors.extend(msg for cond, msg in (
                (bool(probe.error), probe.error),
                (not probe.found, "Studio top-level UIA window was not found"),
                (not probe.closed, "Studio window could not be closed cleanly via UIA/WM_CLOSE"),
            ) if cond)
            errors.extend(wait_for_graceful_exit(proc, min(15.0, max(5.0, args.timeout / 2.0)), "window close"))
        leftovers = _query_leftovers(shell, proc.pid, out_dir)
        if leftovers:
            errors.append(f"Leftover Studio/daemon processes after close: {leftovers}")
    finally:
        if proc is not None and proc.poll() is None:
            proc.kill()
            proc.wait(timeout=5.0)
        for pid in leftovers:
            subprocess.run(_ps_command(shell, f"Stop-Process -Id {pid} -Force -ErrorAction SilentlyContinue"), capture_output=True, text=True, timeout=10.0, check=False)
    return finalize_tree_report(
        SUITE_NAME, plat, out_dir, binary=binary, locale=args.locale, started=started,
        window_title=probe.window_title, texts=probe.nodes, control_count=probe.control_count,
        tree_found=probe.found, host_snapshot=host_snapshot, leftovers=leftovers,
        accessibility_mode="uia", errors=errors,
    )


if __name__ == "__main__":
    raise SystemExit(main())
