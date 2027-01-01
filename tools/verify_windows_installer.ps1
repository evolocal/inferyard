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

function Assert-InstalledBinaries {
  param([string]$InstallDir)

  $binary = Join-Path $InstallDir 'inferyard-studio.exe'
  if (-not (Test-Path -LiteralPath $binary -PathType Leaf)) { throw "Installed executable is missing: $binary" }
  & $binary --help *> $null
  if ($LASTEXITCODE -ne 0) { throw "Installed --help exit code: $LASTEXITCODE" }
  & $binary --debug-ui *> $null
  if ($LASTEXITCODE -ne 2) { throw "Installed --debug-ui exit code: $LASTEXITCODE" }

  $cli = Join-Path $InstallDir 'bin\inferyard.exe'
  if (-not (Test-Path -LiteralPath $cli -PathType Leaf)) { throw "Installed CLI executable is missing: $cli" }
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

  $daemon = Join-Path $InstallDir 'bin\inferyardd.exe'
  if (-not (Test-Path -LiteralPath $daemon -PathType Leaf)) { throw "Installed daemon executable is missing: $daemon" }
  $daemonVersion = (& $daemon --version | Out-String).Trim()
  if ($LASTEXITCODE -ne 0) { throw "Installed daemon --version exit code: $LASTEXITCODE" }
  if (-not $daemonVersion.StartsWith("inferyardd $($env:VERSION)")) {
    throw "Unexpected installed daemon --version output: $daemonVersion"
  }
}

$installer = (Resolve-Path "dist/studio-windows-amd64/inferyard-studio-v$($env:VERSION)-windows-amd64.exe").Path
$userProgramsDir = [Environment]::GetFolderPath('Programs')
$commonProgramsDir = [Environment]::GetFolderPath('CommonPrograms')
$userStartMenuGroup = Join-Path $userProgramsDir 'InferYard Studio'
$userStartMenuShortcut = Join-Path $userStartMenuGroup 'InferYard Studio.lnk'
$commonStartMenuGroup = if ([string]::IsNullOrWhiteSpace($commonProgramsDir)) { '' } else { Join-Path $commonProgramsDir 'InferYard Studio' }

$install = Join-Path $env:RUNNER_TEMP 'inferyard-studio-install'
$result = Start-Process -FilePath $installer -ArgumentList @(
  '/SP-', '/VERYSILENT', '/SUPPRESSMSGBOXES', '/NORESTART', "/DIR=`"$install`""
) -Wait -PassThru
if ($result.ExitCode -ne 0) { throw "Installer exit code: $($result.ExitCode)" }

Assert-InstalledBinaries -InstallDir $install

$cli = Join-Path $install 'bin\inferyard.exe'
$daemon = Join-Path $install 'bin\inferyardd.exe'
$binDir = Join-Path $install 'bin'
if (-not (Test-UserPathContainsDir -TargetDir $binDir)) {
  throw "Installer did not add '$binDir' to user PATH"
}
if (-not (Test-Path -LiteralPath $userStartMenuShortcut -PathType Leaf)) {
  throw "Installer did not create Start Menu shortcut '$userStartMenuShortcut'"
}

$uninstaller = Join-Path $install 'unins000.exe'
if (-not (Test-Path -LiteralPath $uninstaller -PathType Leaf)) { throw 'Uninstaller is missing' }
$result = Start-Process -FilePath $uninstaller -ArgumentList @(
  '/VERYSILENT', '/SUPPRESSMSGBOXES', '/NORESTART'
) -Wait -PassThru
if ($result.ExitCode -ne 0) { throw "Uninstaller exit code: $($result.ExitCode)" }

$deadline = [DateTime]::UtcNow.AddSeconds(30)
while (((Test-Path -LiteralPath $install) -or (Test-Path -LiteralPath $userStartMenuGroup) -or (Test-UserPathContainsDir -TargetDir $binDir)) -and ([DateTime]::UtcNow -lt $deadline)) {
  Start-Sleep -Milliseconds 100
}
if (Test-Path -LiteralPath $install) { throw 'Uninstall did not remove the application directory within 30 seconds' }
if (Test-Path -LiteralPath $cli) { throw 'Uninstall did not remove the installed CLI executable' }
if (Test-Path -LiteralPath $daemon) { throw 'Uninstall did not remove the installed daemon executable' }
if (Test-Path -LiteralPath $userStartMenuShortcut) {
  throw "Uninstall did not remove Start Menu shortcut '$userStartMenuShortcut'"
}
if (Test-Path -LiteralPath $userStartMenuGroup) {
  throw "Uninstall did not remove Start Menu folder '$userStartMenuGroup' within 30 seconds"
}
if (Test-UserPathContainsDir -TargetDir $binDir) {
  throw "Uninstaller did not remove '$binDir' from user PATH within 30 seconds"
}

$isolatedInstall = Join-Path $env:RUNNER_TEMP 'inferyard-studio-install-isolated'
$isolatedBinDir = Join-Path $isolatedInstall 'bin'
$isolatedResult = Start-Process -FilePath $installer -ArgumentList @(
  '/SP-', '/VERYSILENT', '/SUPPRESSMSGBOXES', '/NORESTART', '/NOICONS', '/TASKS="!addtopath"', "/DIR=`"$isolatedInstall`""
) -Wait -PassThru
if ($isolatedResult.ExitCode -ne 0) { throw "Isolated installer exit code: $($isolatedResult.ExitCode)" }

Assert-InstalledBinaries -InstallDir $isolatedInstall

if (Test-UserPathContainsDir -TargetDir $isolatedBinDir) {
  throw "Isolated installer unexpectedly added '$isolatedBinDir' to user PATH"
}
if (Test-Path -LiteralPath $userStartMenuShortcut) {
  throw "Isolated /NOICONS install created Start Menu shortcut '$userStartMenuShortcut'"
}
if (Test-Path -LiteralPath $userStartMenuGroup) {
  throw "Isolated /NOICONS install created Start Menu folder '$userStartMenuGroup'"
}
if ($commonStartMenuGroup -and (Test-Path -LiteralPath $commonStartMenuGroup)) {
  throw "Isolated /NOICONS install created common Start Menu folder '$commonStartMenuGroup'"
}

$isolatedUninstaller = Join-Path $isolatedInstall 'unins000.exe'
if (-not (Test-Path -LiteralPath $isolatedUninstaller -PathType Leaf)) { throw 'Isolated uninstaller is missing' }
$isolatedUninstallResult = Start-Process -FilePath $isolatedUninstaller -ArgumentList @(
  '/VERYSILENT', '/SUPPRESSMSGBOXES', '/NORESTART'
) -Wait -PassThru
if ($isolatedUninstallResult.ExitCode -ne 0) { throw "Isolated uninstaller exit code: $($isolatedUninstallResult.ExitCode)" }

$isolatedDeadline = [DateTime]::UtcNow.AddSeconds(30)
while ((Test-Path -LiteralPath $isolatedInstall) -and ([DateTime]::UtcNow -lt $isolatedDeadline)) {
  Start-Sleep -Milliseconds 100
}
if (Test-Path -LiteralPath $isolatedInstall) {
  throw 'Isolated uninstall did not remove the application directory within 30 seconds'
}
if (Test-Path -LiteralPath $userStartMenuGroup) {
  throw "Isolated uninstall left Start Menu folder '$userStartMenuGroup'"
}
if (Test-UserPathContainsDir -TargetDir $isolatedBinDir) {
  throw "Isolated install modified user PATH with '$isolatedBinDir'"
}
exit 0
