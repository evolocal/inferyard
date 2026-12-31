$ErrorActionPreference = 'Stop'
$PSNativeCommandUseErrorActionPreference = $false

function Test-UserPathContainsDir {
  param([string]$TargetDir)
  $raw = [Environment]::GetEnvironmentVariable('Path', 'User')
  if ([string]::IsNullOrWhiteSpace($raw)) { return $false }
  $norm = $TargetDir.Trim().Trim('"').TrimEnd('\')
  foreach ($entry in ($raw -split ';')) {
    $clean = $entry.Trim().Trim('"').TrimEnd('\')
    if ($clean -and $clean.Equals($norm, [System.StringComparison]::OrdinalIgnoreCase)) {
      return $true
    }
  }
  return $false
}

$installer = (Resolve-Path "dist/studio-windows-amd64/inferyard-studio-v$($env:VERSION)-windows-amd64.exe").Path
$install = Join-Path $env:RUNNER_TEMP 'inferyard-studio-install'
$result = Start-Process -FilePath $installer -ArgumentList @(
  '/SP-', '/VERYSILENT', '/SUPPRESSMSGBOXES', '/NORESTART', "/DIR=`"$install`""
) -Wait -PassThru
if ($result.ExitCode -ne 0) { throw "Installer exit code: $($result.ExitCode)" }

$binary = Join-Path $install 'inferyard-studio.exe'
if (-not (Test-Path -LiteralPath $binary -PathType Leaf)) { throw 'Installed executable is missing' }
& $binary --help *> $null
if ($LASTEXITCODE -ne 0) { throw "Installed --help exit code: $LASTEXITCODE" }
& $binary --debug-ui *> $null
if ($LASTEXITCODE -ne 2) { throw "Installed --debug-ui exit code: $LASTEXITCODE" }

$cli = Join-Path $install 'bin\inferyard.exe'
if (-not (Test-Path -LiteralPath $cli -PathType Leaf)) { throw 'Installed CLI executable is missing' }
$cliVersion = (& $cli --version | Out-String).Trim()
if ($LASTEXITCODE -ne 0) { throw "Installed CLI --version exit code: $LASTEXITCODE" }
if (-not $cliVersion.StartsWith("inferyard $($env:VERSION)")) {
  throw "Unexpected installed CLI --version output: $cliVersion"
}
$cliVersionsRaw = (& $cli --versions | Out-String).Trim()
if ($LASTEXITCODE -ne 0) { throw "Installed CLI --versions exit code: $LASTEXITCODE" }
$cliVersions = $cliVersionsRaw | ConvertFrom-Json
if ($cliVersions.tool_version -ne $env:VERSION) {
  throw "Installed CLI tool_version mismatch: $cliVersionsRaw"
}

$daemon = Join-Path $install 'bin\inferyardd.exe'
if (-not (Test-Path -LiteralPath $daemon -PathType Leaf)) { throw 'Installed daemon executable is missing' }
$daemonVersion = (& $daemon --version | Out-String).Trim()
if ($LASTEXITCODE -ne 0) { throw "Installed daemon --version exit code: $LASTEXITCODE" }
if (-not $daemonVersion.StartsWith("inferyardd $($env:VERSION)")) {
  throw "Unexpected installed daemon --version output: $daemonVersion"
}

$binDir = Join-Path $install 'bin'
if (-not (Test-UserPathContainsDir -TargetDir $binDir)) {
  throw "Installer did not add '$binDir' to user PATH"
}

$uninstaller = Join-Path $install 'unins000.exe'
if (-not (Test-Path -LiteralPath $uninstaller -PathType Leaf)) { throw 'Uninstaller is missing' }
$result = Start-Process -FilePath $uninstaller -ArgumentList @(
  '/VERYSILENT', '/SUPPRESSMSGBOXES', '/NORESTART'
) -Wait -PassThru
if ($result.ExitCode -ne 0) { throw "Uninstaller exit code: $($result.ExitCode)" }

$deadline = [DateTime]::UtcNow.AddSeconds(30)
while (((Test-Path -LiteralPath $install) -or (Test-UserPathContainsDir -TargetDir $binDir)) -and ([DateTime]::UtcNow -lt $deadline)) {
  Start-Sleep -Milliseconds 100
}
if (Test-Path -LiteralPath $install) { throw 'Uninstall did not remove the application directory within 30 seconds' }
if (Test-Path -LiteralPath $cli) { throw 'Uninstall did not remove the installed CLI executable' }
if (Test-Path -LiteralPath $daemon) { throw 'Uninstall did not remove the installed daemon executable' }
if (Test-UserPathContainsDir -TargetDir $binDir) {
  throw "Uninstaller did not remove '$binDir' from user PATH within 30 seconds"
}
exit 0
