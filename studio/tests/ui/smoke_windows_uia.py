"""Native Windows Studio release smoke runner driven by Win32 UI Automation."""

from __future__ import annotations

import json
import shutil
import subprocess
import sys
import time
from collections.abc import Sequence
from dataclasses import dataclass
from pathlib import Path
from typing import TypedDict

from smoke_common import (
    EXIT_PASS, EXIT_SKIPPED_BUSY, EXIT_SKIPPED_OFFLINE, LANDING_PAGE_ID,
    MAX_ACCESSIBILITY_NODES, PageSnapshot, SubprocessRunner,
    build_isolated_env, build_smoke_arg_parser, capture_host_inferyard_snapshot,
    dedupe_nonempty_texts, finalize_session_report, prepare_binary_or_dry_run,
    shutdown_isolated_daemon, smoke_navigation_plan, wait_for_graceful_exit,
    write_skip_report,
)

SUITE_NAME = "windows-uia-smoke"
DEFAULT_OUT_DIR = Path("build/windows-uia-smoke")
MAX_UIA_NODES = MAX_ACCESSIBILITY_NODES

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
param([int]$TargetPid, [double]$TimeoutSec, [int]$MaxNodes, [string]$PlanPath)
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
Add-Type -AssemblyName UIAutomationClient, UIAutomationTypes -ErrorAction Stop
$plan = [System.IO.File]::ReadAllText($PlanPath, [System.Text.Encoding]::UTF8) | ConvertFrom-Json
$res = @{ found = $false; window_title = ""; nodes = @(); control_count = 0; pages = @(); closed = $false; error = "" }
$root = [System.Windows.Automation.AutomationElement]::RootElement
$cond = New-Object System.Windows.Automation.PropertyCondition([System.Windows.Automation.AutomationElement]::ProcessIdProperty, $TargetPid)
$walker = [System.Windows.Automation.TreeWalker]::ControlViewWalker

function Test-UiaLabelMatch([string]$actual, [string]$expected) {
    if ([string]::IsNullOrWhiteSpace($actual)) { return $false }
    $s = $actual.Trim()
    if ($s -eq $expected) { return $true }
    $dotPrefix = "$expected · "
    if ($s.StartsWith($dotPrefix)) {
        $rest = $s.Substring($dotPrefix.Length)
        return ($rest.Length -gt 0 -and [char]::IsDigit($rest[0]))
    }
    if ($s.StartsWith("$expected (") -or $s.StartsWith("$expected(")) {
        return ($s -match ('^' + [regex]::Escape($expected) + ' ?\(\d+\)$'))
    }
    return $false
}

function Test-AllMarkers($texts, $markers) {
    foreach ($m in @($markers)) {
        $hit = $false
        foreach ($t in @($texts)) {
            if (Test-UiaLabelMatch ([string]$t) ([string]$m)) { $hit = $true; break }
        }
        if (-not $hit) { return $false }
    }
    return $true
}

function Collect-UiaTree($win, $walker, [int]$maxNodes) {
    $seen = New-Object 'System.Collections.Generic.HashSet[string]'
    $ordered = New-Object 'System.Collections.Generic.List[string]'
    $stack = New-Object 'System.Collections.Generic.Stack[System.Windows.Automation.AutomationElement]'
    $stack.Push($win); $count = 0
    while ($stack.Count -gt 0 -and $count -lt $maxNodes) {
        $cur = $stack.Pop(); $count++
        try {
            $n = [string]$cur.Current.Name
            if (-not [string]::IsNullOrWhiteSpace($n)) {
                $trimmed = $n.Trim()
                if ($seen.Add($trimmed)) { $ordered.Add($trimmed) }
            }
            $child = $walker.GetFirstChild($cur)
            while ($null -ne $child -and $count -lt $maxNodes) {
                $stack.Push($child); $child = $walker.GetNextSibling($child)
            }
        } catch [System.Windows.Automation.ElementNotAvailableException] {}
    }
    return @{ control_count = $count; unique_texts = @($ordered.ToArray()) }
}

function Test-UiaInvokable($el, [bool]$isTab) {
    if ($null -eq $el) { return $false }
    $pat = $null
    try {
        if ($isTab) {
            if ($el.TryGetCurrentPattern([System.Windows.Automation.SelectionItemPattern]::Pattern, [ref]$pat)) { return $true }
            if ($el.TryGetCurrentPattern([System.Windows.Automation.InvokePattern]::Pattern, [ref]$pat)) { return $true }
            return $false
        }
        if ($el.TryGetCurrentPattern([System.Windows.Automation.InvokePattern]::Pattern, [ref]$pat)) { return $true }
        if ($el.TryGetCurrentPattern([System.Windows.Automation.SelectionItemPattern]::Pattern, [ref]$pat)) { return $true }
    } catch [System.Windows.Automation.ElementNotAvailableException] {}
    return $false
}

function Find-UiaTarget($win, $walker, [string]$label, [bool]$isTab, [int]$maxNodes) {
    $stack = New-Object 'System.Collections.Generic.Stack[System.Windows.Automation.AutomationElement]'
    $stack.Push($win); $count = 0; $best = $null; $bestScore = 0
    while ($stack.Count -gt 0 -and $count -lt $maxNodes) {
        $cur = $stack.Pop(); $count++
        try {
            $n = [string]$cur.Current.Name
            if (Test-UiaLabelMatch $n $label) {
                $ct = $cur.Current.ControlType
                $score = 1
                if ($isTab) {
                    if ($ct -eq [System.Windows.Automation.ControlType]::TabItem -or $ct -eq [System.Windows.Automation.ControlType]::RadioButton) { $score = 3 }
                    elseif ($ct -eq [System.Windows.Automation.ControlType]::Button -or $ct -eq [System.Windows.Automation.ControlType]::ListItem) { $score = 2 }
                } else {
                    if ($ct -eq [System.Windows.Automation.ControlType]::Button) { $score = 3 }
                    elseif ($ct -eq [System.Windows.Automation.ControlType]::ListItem -or $ct -eq [System.Windows.Automation.ControlType]::TabItem -or $ct -eq [System.Windows.Automation.ControlType]::RadioButton) { $score = 2 }
                }
                if (Test-UiaInvokable $cur $isTab) { $score += 10 }
                if ($score -gt $bestScore) { $best = $cur; $bestScore = $score; if ($score -eq 13) { break } }
            }
            $child = $walker.GetFirstChild($cur)
            while ($null -ne $child -and $count -lt $maxNodes) {
                $stack.Push($child); $child = $walker.GetNextSibling($child)
            }
        } catch [System.Windows.Automation.ElementNotAvailableException] {}
    }
    return $best
}

function Invoke-UiaTarget($el, [bool]$isTab) {
    $pat = $null
    if ($isTab) {
        if ($el.TryGetCurrentPattern([System.Windows.Automation.SelectionItemPattern]::Pattern, [ref]$pat)) { $pat.Select(); return $true }
        if ($el.TryGetCurrentPattern([System.Windows.Automation.InvokePattern]::Pattern, [ref]$pat)) { $pat.Invoke(); return $true }
        return $false
    }
    if ($el.TryGetCurrentPattern([System.Windows.Automation.InvokePattern]::Pattern, [ref]$pat)) { $pat.Invoke(); return $true }
    if ($el.TryGetCurrentPattern([System.Windows.Automation.SelectionItemPattern]::Pattern, [ref]$pat)) { $pat.Select(); return $true }
    return $false
}

$deadline = [DateTime]::UtcNow.AddSeconds($TimeoutSec); $win = $null; $landing = @{ control_count = 0; unique_texts = @() }
while ([DateTime]::UtcNow -lt $deadline) {
    if (-not (Get-Process -Id $TargetPid -ErrorAction SilentlyContinue)) { $res.error = "Studio process exited before UIA window appeared"; $res | ConvertTo-Json -Depth 6 -Compress; exit 0 }
    $wins = $root.FindAll([System.Windows.Automation.TreeScope]::Children, $cond)
    if ($wins.Count -gt 0) {
        $win = $wins.Item(0); $res.found = $true; $res.window_title = [string]$win.Current.Name
        $landing = Collect-UiaTree $win $walker $MaxNodes
        if (Test-AllMarkers $landing.unique_texts $plan.required_landing_controls) { break }
    }
    Start-Sleep -Milliseconds 250
}
if ($null -eq $win) { $res.error = "Timed out waiting for Studio top-level UIA window"; $res | ConvertTo-Json -Depth 6 -Compress; exit 0 }

$pages = New-Object 'System.Collections.ArrayList'
[void]$pages.Add(@{ page = [string]$plan.landing_page_id; control_count = [int]$landing.control_count; unique_texts = @($landing.unique_texts); invoked = $true; error = "" })
$res.nodes = @($landing.unique_texts); $res.control_count = [int]$landing.control_count

foreach ($step in @($plan.steps)) {
    if (-not (Get-Process -Id $TargetPid -ErrorAction SilentlyContinue)) {
        [void]$pages.Add(@{ page = [string]$step.page_id; control_count = 0; unique_texts = @(); invoked = $false; error = "Studio process exited during navigation" })
        break
    }
    $target = $null; $findDeadline = [DateTime]::UtcNow.AddSeconds(3.0)
    while ([DateTime]::UtcNow -lt $findDeadline) {
        $cand = Find-UiaTarget $win $walker ([string]$step.trigger_label) ([bool]$step.is_tab) $MaxNodes
        if ($null -ne $cand) {
            $target = $cand
            if (Test-UiaInvokable $target ([bool]$step.is_tab)) { break }
        }
        Start-Sleep -Milliseconds 150
    }
    if ($null -eq $target) {
        [void]$pages.Add(@{ page = [string]$step.page_id; control_count = 0; unique_texts = @(); invoked = $false; error = "Control '$($step.trigger_label)' not found in UIA tree" })
        continue
    }
    $invoked = $false; $stepErr = ""
    for ($attempt = 0; $attempt -lt 3; $attempt++) {
        if ($attempt -gt 0) {
            Start-Sleep -Milliseconds 250
            $refetched = Find-UiaTarget $win $walker ([string]$step.trigger_label) ([bool]$step.is_tab) $MaxNodes
            if ($null -ne $refetched) { $target = $refetched }
        }
        try {
            $invoked = Invoke-UiaTarget $target ([bool]$step.is_tab)
            if ($invoked) { $stepErr = ""; break }
            $stepErr = "Control '$($step.trigger_label)' supports neither InvokePattern nor SelectionItemPattern"
        } catch {
            $stepErr = "Failed to invoke '$($step.trigger_label)': $($_.Exception.Message)"
        }
    }
    if (-not $invoked) {
        [void]$pages.Add(@{ page = [string]$step.page_id; control_count = 0; unique_texts = @(); invoked = $false; error = $stepErr })
        continue
    }
    $snap = @{ control_count = 0; unique_texts = @() }; $stepDeadline = [DateTime]::UtcNow.AddSeconds(4.0)
    while ([DateTime]::UtcNow -lt $stepDeadline) {
        Start-Sleep -Milliseconds 150
        $snap = Collect-UiaTree $win $walker $MaxNodes
        if (Test-AllMarkers $snap.unique_texts $step.expected_markers) { break }
    }
    [void]$pages.Add(@{ page = [string]$step.page_id; control_count = [int]$snap.control_count; unique_texts = @($snap.unique_texts); invoked = $true; error = "" })
}

$res.pages = @($pages.ToArray())
try {
    $pat = $null
    if ($win.TryGetCurrentPattern([System.Windows.Automation.WindowPattern]::Pattern, [ref]$pat)) { $pat.Close(); $res.closed = $true }
    elseif ($p = Get-Process -Id $TargetPid -ErrorAction SilentlyContinue) { $res.closed = [bool]$p.CloseMainWindow() }
} catch { $res.error = "Failed to close Studio window cleanly: $($_.Exception.Message)" }
$res | ConvertTo-Json -Depth 6 -Compress
""".strip()

LEFTOVER_PROCESSES_PS = r"""
param([int]$TargetPid, [string]$RunDir)
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
$pids = @(Get-CimInstance Win32_Process -ErrorAction Stop | Where-Object {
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
    pages: tuple[PageSnapshot, ...] = ()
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


class UiaPagePayloadDict(TypedDict, total=False):
    page: str
    control_count: int
    unique_texts: list[str] | str
    invoked: bool
    error: str


class UiaProbePayloadDict(TypedDict, total=False):
    found: bool
    window_title: str
    nodes: list[str] | str
    control_count: int
    pages: list[UiaPagePayloadDict] | UiaPagePayloadDict
    closed: bool
    error: str


def _coerce_str_list(raw: list[str] | str | None) -> list[str]:
    if isinstance(raw, str):
        return [raw]
    if isinstance(raw, list):
        return [str(item) for item in raw if isinstance(item, str)]
    return []


def _parse_uia_pages(raw_pages: list[UiaPagePayloadDict] | UiaPagePayloadDict | None) -> tuple[PageSnapshot, ...]:
    items = [raw_pages] if isinstance(raw_pages, dict) else (raw_pages if isinstance(raw_pages, list) else [])
    snapshots: list[PageSnapshot] = []
    for item in items:
        if not isinstance(item, dict):
            continue
        page_id = str(item.get("page") or "").strip()
        if not page_id:
            continue
        texts = dedupe_nonempty_texts(_coerce_str_list(item.get("unique_texts")))
        raw_count = item.get("control_count", len(texts))
        count = int(raw_count) if isinstance(raw_count, int) else len(texts)
        snapshots.append(PageSnapshot(
            page=page_id,
            control_count=count,
            unique_texts=texts,
            invoked=bool(item.get("invoked", True)),
            error=str(item.get("error") or ""),
        ))
    return tuple(snapshots)


def parse_uia_probe_output(stdout: str, stderr: str, returncode: int) -> UiaProbeResult:
    if returncode != 0:
        return UiaProbeResult(False, "", (), 0, False, (), f"PowerShell UIA probe failed: {(stderr or stdout).strip() or f'exit {returncode}'}")
    try:
        doc = json.loads(_extract_json_line(stdout))
    except json.JSONDecodeError as exc:
        return UiaProbeResult(False, "", (), 0, False, (), f"Invalid UIA probe JSON: {exc}")
    if not isinstance(doc, dict):
        return UiaProbeResult(False, "", (), 0, False, (), "UIA probe did not return a JSON object")
    found = bool(doc.get("found", False))
    node_list = _coerce_str_list(doc.get("nodes"))
    deduped_nodes = dedupe_nonempty_texts(node_list)
    raw_count = doc.get("control_count", len(node_list))
    count = int(raw_count) if isinstance(raw_count, int) else len(node_list)
    pages = _parse_uia_pages(doc.get("pages"))
    if not pages and found:
        pages = (PageSnapshot(LANDING_PAGE_ID, count, deduped_nodes, invoked=True),)
    return UiaProbeResult(
        found, str(doc.get("window_title") or ""), deduped_nodes, count,
        bool(doc.get("closed", False)), pages, str(doc.get("error") or ""),
    )


def parse_leftover_pids(stdout: str) -> tuple[int, ...]:
    try:
        doc = json.loads(_extract_json_line(stdout))
    except json.JSONDecodeError as exc:
        raise RuntimeError("Invalid process inventory") from exc
    raw = doc.get("pids") if isinstance(doc, dict) else None
    if not isinstance(raw, list) or any(type(item) is not int or item <= 0 for item in raw):
        raise RuntimeError("Invalid process inventory")
    return tuple(sorted(set(raw)))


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
    if proc.returncode != 0:
        raise RuntimeError("Unable to query Windows processes")
    return parse_leftover_pids(proc.stdout)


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

    plan_path = out_dir / "uia-plan.json"
    plan_path.write_text(
        json.dumps(smoke_navigation_plan(args.locale).to_driver_dict(), ensure_ascii=False) + "\n",
        encoding="utf-8",
    )
    host_snapshot, errors, leftovers = capture_host_inferyard_snapshot(host_home), [], ()
    probe = UiaProbeResult(False, "", (), 0, False, (), "UIA probe did not run")
    proc: subprocess.Popen[bytes] | None = None
    try:
        with (out_dir / "studio.log").open("wb") as log_fh:
            proc = subprocess.Popen([str(binary)], env=isolated.env, stdout=log_fh, stderr=subprocess.STDOUT)
            escaped_plan = str(plan_path).replace("'", "''")
            script = f"& {{ {UIA_PROBE_PS} }} {proc.pid} {args.timeout:.2f} {MAX_UIA_NODES} '{escaped_plan}'"
            ps_res = subprocess.run(
                _ps_command(shell, script), capture_output=True, text=True,
                encoding="utf-8", timeout=args.timeout + 45.0, check=False,
            )
            probe = parse_uia_probe_output(ps_res.stdout, ps_res.stderr, int(ps_res.returncode))
            errors.extend(msg for cond, msg in (
                (bool(probe.error), probe.error),
                (not probe.found, "Studio top-level UIA window was not found"),
                (not probe.closed, "Studio window could not be closed cleanly via UIA/WM_CLOSE"),
            ) if cond)
            errors.extend(wait_for_graceful_exit(proc, min(15.0, max(5.0, args.timeout / 2.0)), "window close"))
        shutdown_isolated_daemon(binary, isolated, target_platform="win32")
        leftovers = _query_leftovers(shell, proc.pid, out_dir)
        if leftovers:
            errors.append(f"Leftover Studio/daemon processes after close: {leftovers}")
    finally:
        if proc is not None and proc.poll() is None:
            proc.kill()
            proc.wait(timeout=5.0)
        for pid in leftovers:
            subprocess.run(_ps_command(shell, f"Stop-Process -Id {pid} -Force -ErrorAction SilentlyContinue"), capture_output=True, text=True, timeout=10.0, check=False)
    return finalize_session_report(
        SUITE_NAME, plat, out_dir, binary=binary, locale=args.locale, started=started,
        window_title=probe.window_title, pages=probe.pages, tree_found=probe.found,
        host_snapshot=host_snapshot, leftovers=leftovers,
        accessibility_mode="uia", errors=errors,
    )


if __name__ == "__main__":
    raise SystemExit(main())
