<#
.SYNOPSIS
  Install the standalone pure-Go InferYard CLI (inferyard.exe) on Windows x64.

.DESCRIPTION
  Downloads the release binary and SHA256SUMS, verifies the SHA-256 checksum,
  and atomically installs inferyard.exe into the target bin directory.
  Refuses to install a duplicate standalone copy when InferYard Studio is detected
  unless -LinkStudio or -ForceStandalone is passed.

.EXAMPLE
  irm https://updates.evolocal.ai/install.ps1 | iex

.EXAMPLE
  .\install.ps1 -Version 0.0.49 -InstallDir "$env:LOCALAPPDATA\inferyard\bin"
#>
[CmdletBinding()]
param(
  [string]$Version = $env:INFERYARD_VERSION,
  [string]$InstallDir = $env:INFERYARD_INSTALL_DIR,
  [string]$DownloadBase = $env:INFERYARD_DOWNLOAD_BASE,
  [string]$Repo = $(if ($env:INFERYARD_REPO) { $env:INFERYARD_REPO } else { 'evolocal/inferyard' }),
  [string]$StudioCli = $env:INFERYARD_STUDIO_CLI,
  [switch]$LinkStudio,
  [switch]$ForceStandalone,
  [switch]$Help
)

$ErrorActionPreference = 'Stop'

if ($Help) {
  Write-Output @'
Install the standalone pure-Go InferYard CLI (inferyard.exe) on Windows x64.

Usage:
  irm https://updates.evolocal.ai/install.ps1 | iex
  .\install.ps1 [-Version <X.Y.Z>] [-InstallDir <path>] [-Repo <owner/repo>] [-DownloadBase <url>] [-LinkStudio | -ForceStandalone] [-StudioCli <path>]

Parameters:
  -Version <X.Y.Z>      Install a specific release version (leading 'v' optional).
                        Defaults to the latest GitHub Release.
  -InstallDir <path>    Target binary directory (default: %LOCALAPPDATA%\inferyard\bin).
  -Repo <owner/repo>    GitHub repository (default: evolocal/inferyard).
  -DownloadBase <url>   Base URL hosting SHA256SUMS and release binaries
                        (for mirrors or local testing).
  -LinkStudio           Configure user PATH to use the detected InferYard Studio CLI
                        instead of downloading a standalone copy.
  -ForceStandalone      Install a standalone binary even if InferYard Studio is detected.
  -StudioCli <path>     Explicit path to InferYard Studio's bundled inferyard.exe.
  -Help                 Show this help message and exit.

Environment variables:
  INFERYARD_VERSION               Same as -Version
  INFERYARD_INSTALL_DIR           Same as -InstallDir
  INFERYARD_REPO                  Same as -Repo
  INFERYARD_DOWNLOAD_BASE         Same as -DownloadBase
  INFERYARD_STUDIO_CLI            Same as -StudioCli
  INFERYARD_IGNORE_SYSTEM_STUDIO  Set to 1 to skip default Windows Studio path detection
  HTTPS_PROXY                     Optional HTTPS proxy URL
'@
  return
}

if ($LinkStudio -and $ForceStandalone) {
  throw '-LinkStudio and -ForceStandalone are mutually exclusive'
}

# Enforce TLS 1.2+ on Windows PowerShell 5.1.
try {
  [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
} catch {}

# Verify Windows x64 architecture.
$Arch = ''
try {
  $Arch = [string][System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture
} catch {}
if (-not $Arch) {
  $Arch = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
}
if ($Arch -notin @('X64', 'AMD64')) {
  throw "Unsupported Windows architecture: $Arch (only windows-amd64 is supported)"
}

# Validate repository name.
$Repo = $Repo.Trim()
if ($Repo -notmatch '\A[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+\z' -or $Repo.Contains('..')) {
  throw "Invalid repository name: $Repo (expected owner/repo)"
}

# Resolve target install directory.
if ([string]::IsNullOrWhiteSpace($InstallDir)) {
  if ([string]::IsNullOrWhiteSpace($env:LOCALAPPDATA)) {
    throw 'LOCALAPPDATA is not set; pass -InstallDir <path>'
  }
  $InstallDir = Join-Path (Join-Path $env:LOCALAPPDATA 'inferyard') 'bin'
}
if ($InstallDir -match '[\r\n\0]') {
  throw "Invalid install directory: $InstallDir"
}

if (-not [string]::IsNullOrWhiteSpace($StudioCli) -and $StudioCli -match '[\r\n\0]') {
  throw "Invalid Studio CLI path: $StudioCli"
}

# Validate optional DownloadBase override.
$BaseUrl = $null
if (-not [string]::IsNullOrWhiteSpace($DownloadBase)) {
  $TrimmedBase = $DownloadBase.Trim()
  if ($TrimmedBase -notmatch '\Ahttps?://\S+\z' -or $TrimmedBase -match '[\r\n\0]') {
    throw "Invalid download base URL: $DownloadBase"
  }
  $BaseUrl = $TrimmedBase.TrimEnd('/')
}

# Validate explicit Version before Studio detection or network calls.
$Ver = $null
if (-not [string]::IsNullOrWhiteSpace($Version)) {
  $Candidate = $Version.Trim()
  if ($Candidate.StartsWith('v')) {
    $Candidate = $Candidate.Substring(1)
  }
  if ($Candidate -notmatch '\A\d+\.\d+\.\d+\z') {
    throw "Invalid version: $Version (expected strict X.Y.Z)"
  }
  $Ver = $Candidate
}

# Detect existing InferYard Studio bundled CLI unless -ForceStandalone is set.
if (-not $ForceStandalone) {
  $DetectedStudioCli = $null
  if (-not [string]::IsNullOrWhiteSpace($StudioCli)) {
    $TrimmedStudio = $StudioCli.Trim()
    if (Test-Path -LiteralPath $TrimmedStudio -PathType Leaf) {
      $DetectedStudioCli = (Get-Item -LiteralPath $TrimmedStudio).FullName
    } elseif ($PSBoundParameters.ContainsKey('StudioCli')) {
      throw "Specified Studio CLI not found: $TrimmedStudio"
    }
  }

  if (-not $DetectedStudioCli -and $env:INFERYARD_IGNORE_SYSTEM_STUDIO -ne '1') {
    $StudioCandidates = @()
    if (-not [string]::IsNullOrWhiteSpace($env:LOCALAPPDATA)) {
      $StudioCandidates += Join-Path (Join-Path (Join-Path $env:LOCALAPPDATA 'Programs') 'InferYard Studio') 'bin\inferyard.exe'
    }
    if (-not [string]::IsNullOrWhiteSpace($env:ProgramFiles)) {
      $StudioCandidates += Join-Path (Join-Path $env:ProgramFiles 'InferYard Studio') 'bin\inferyard.exe'
    }
    foreach ($Cand in $StudioCandidates) {
      if (Test-Path -LiteralPath $Cand -PathType Leaf) {
        $DetectedStudioCli = (Get-Item -LiteralPath $Cand).FullName
        break
      }
    }
  }

  if ($LinkStudio) {
    if (-not $DetectedStudioCli) {
      throw 'InferYard Studio CLI not found; install InferYard Studio or pass -StudioCli <path>'
    }
    $StudioBinDir = (Split-Path -Parent $DetectedStudioCli).TrimEnd('\')

    # Clean up stale standalone inferyard.exe when it is not the Studio binary itself.
    $StaleTargets = @()
    $StaleTargets += Join-Path $InstallDir 'inferyard.exe'
    if (-not [string]::IsNullOrWhiteSpace($env:LOCALAPPDATA)) {
      $DefaultStandalone = Join-Path (Join-Path (Join-Path $env:LOCALAPPDATA 'inferyard') 'bin') 'inferyard.exe'
      if ($StaleTargets -notcontains $DefaultStandalone) {
        $StaleTargets += $DefaultStandalone
      }
    }
    foreach ($StaleBin in $StaleTargets) {
      if (Test-Path -LiteralPath $StaleBin -PathType Leaf) {
        $ResolvedStale = (Get-Item -LiteralPath $StaleBin).FullName
        if (-not [string]::Equals($ResolvedStale, $DetectedStudioCli, [System.StringComparison]::OrdinalIgnoreCase)) {
          Remove-Item -LiteralPath $ResolvedStale -Force
          Write-Output "Removed stale standalone CLI at $ResolvedStale"
        }
      }
    }

    # Ensure Studio's bin directory is on user PATH (HKCU\Environment\Path).
    $UserPathRaw = [System.Environment]::GetEnvironmentVariable('Path', 'User')
    $UserEntries = if ($UserPathRaw) {
      @($UserPathRaw -split ';' | Where-Object { -not [string]::IsNullOrWhiteSpace($_) } | ForEach-Object { $_.Trim().TrimEnd('\') })
    } else {
      @()
    }
    $AlreadyInUserPath = $false
    foreach ($Entry in $UserEntries) {
      if ([string]::Equals($Entry, $StudioBinDir, [System.StringComparison]::OrdinalIgnoreCase)) {
        $AlreadyInUserPath = $true
        break
      }
    }

    if ($AlreadyInUserPath) {
      Write-Output "Studio CLI bin directory is already in user PATH: $StudioBinDir"
    } elseif ($env:INFERYARD_SKIP_USER_PATH_MUTATION -eq '1') {
      Write-Output "Add Studio CLI bin directory to your user PATH:"
      Write-Output "  [Environment]::SetEnvironmentVariable('Path', `"$StudioBinDir;`" + [Environment]::GetEnvironmentVariable('Path', 'User'), 'User')"
    } else {
      try {
        $UpdatedUserPath = if ([string]::IsNullOrWhiteSpace($UserPathRaw)) { $StudioBinDir } else { "$StudioBinDir;$UserPathRaw" }
        [System.Environment]::SetEnvironmentVariable('Path', $UpdatedUserPath, 'User')
        Write-Output "Added Studio CLI bin directory to user PATH: $StudioBinDir"
      } catch {
        Write-Output "Unable to update user PATH automatically ($($_.Exception.Message)). Run:"
        Write-Output "  [Environment]::SetEnvironmentVariable('Path', `"$StudioBinDir;`" + [Environment]::GetEnvironmentVariable('Path', 'User'), 'User')"
      }
    }

    Write-Output "Linked InferYard Studio CLI: $DetectedStudioCli"
    $SessionEntries = if ($env:PATH) {
      @($env:PATH -split ';' | ForEach-Object { $_.Trim().TrimEnd('\') })
    } else {
      @()
    }
    if ($SessionEntries -notcontains $StudioBinDir) {
      Write-Output ''
      Write-Output "For the current PowerShell session, run:"
      Write-Output "  `$env:PATH = `"$StudioBinDir;`$env:PATH`""
    }
    return
  }

  if ($DetectedStudioCli) {
    throw @"
InferYard Studio already includes the inferyard CLI at:
  $DetectedStudioCli

Refusing to install a duplicate standalone binary to avoid PATH conflicts.
Choose one of:
  1. Enable CLI integration in InferYard Studio (Settings -> CLI)
  2. Re-run with -LinkStudio to put Studio's CLI bin directory on your user PATH
  3. Re-run with -ForceStandalone to install a separate standalone binary
"@
  }
}

# Resolve latest release version if not pinned.
if (-not $Ver) {
  $LatestEndpoint = "https://github.com/$Repo/releases/latest"
  $Req = [System.Net.HttpWebRequest][System.Net.WebRequest]::Create($LatestEndpoint)
  $Req.AllowAutoRedirect = $true
  $Req.MaximumAutomaticRedirections = 5
  $Req.UserAgent = 'inferyard-installer'
  if ($env:HTTPS_PROXY) {
    $Req.Proxy = New-Object System.Net.WebProxy($env:HTTPS_PROXY)
  }
  $Resp = $Req.GetResponse()
  try {
    $LatestUrl = $Resp.ResponseUri.AbsoluteUri
  } finally {
    $Resp.Close()
  }
  if (-not ($LatestUrl -match '/tag/v(\d+\.\d+\.\d+)(?:[/?#]|$)')) {
    throw "Failed to resolve latest InferYard release tag from $LatestUrl"
  }
  $Ver = $Matches[1]
}

$Asset = "inferyard-v$Ver-windows-amd64.exe"
if (-not $BaseUrl) {
  $BaseUrl = "https://github.com/$Repo/releases/download/v$Ver"
}

$TmpDir = Join-Path ([System.IO.Path]::GetTempPath()) ('inferyard-install-' + [System.Guid]::NewGuid().ToString('N'))
$StageBin = $null
New-Item -ItemType Directory -Path $TmpDir -Force | Out-Null

try {
  $TmpSums = Join-Path $TmpDir 'SHA256SUMS'
  $TmpBin = Join-Path $TmpDir $Asset

  $IwrParams = @{ UseBasicParsing = $true }
  if ($env:HTTPS_PROXY) {
    $IwrParams.Proxy = $env:HTTPS_PROXY
  } elseif ($BaseUrl.StartsWith('http://', [System.StringComparison]::OrdinalIgnoreCase) -and $env:HTTP_PROXY) {
    $IwrParams.Proxy = $env:HTTP_PROXY
  }

  Write-Output "Downloading inferyard v$Ver (windows-amd64)..."
  Invoke-WebRequest @IwrParams -Uri "$BaseUrl/SHA256SUMS" -OutFile $TmpSums
  Invoke-WebRequest @IwrParams -Uri "$BaseUrl/$Asset" -OutFile $TmpBin

  $ExpectedSha = $null
  foreach ($Line in @(Get-Content -LiteralPath $TmpSums)) {
    if ($null -eq $Line) { continue }
    $Trimmed = $Line.Trim()
    if ($Trimmed -match '^([0-9a-fA-F]{64})\s+\*?(?:\./)?(.+)$' -and $Matches[2].Trim() -eq $Asset) {
      $ExpectedSha = $Matches[1].ToLowerInvariant()
      break
    }
  }
  if (-not $ExpectedSha) {
    throw "Missing SHA-256 entry for $Asset in SHA256SUMS"
  }

  $Sha256 = [System.Security.Cryptography.SHA256]::Create()
  $BinStream = [System.IO.File]::OpenRead($TmpBin)
  try {
    $ActualSha = ([System.BitConverter]::ToString($Sha256.ComputeHash($BinStream)) -replace '-', '').ToLowerInvariant()
  } finally {
    $BinStream.Dispose()
    $Sha256.Dispose()
  }
  if ($ActualSha -ne $ExpectedSha) {
    throw "SHA-256 checksum mismatch for $Asset (expected $ExpectedSha, got $ActualSha)"
  }

  $InstallDirInfo = New-Item -ItemType Directory -Path $InstallDir -Force
  $ResolvedInstallDir = $InstallDirInfo.FullName
  $TargetBin = Join-Path $ResolvedInstallDir 'inferyard.exe'
  if (Test-Path -LiteralPath $TargetBin -PathType Container) {
    throw "Install destination is an existing directory: $TargetBin"
  }
  $StageBin = Join-Path $ResolvedInstallDir ('.inferyard.tmp.' + [System.Guid]::NewGuid().ToString('N') + '.exe')
  Copy-Item -LiteralPath $TmpBin -Destination $StageBin -Force
  if (Test-Path -LiteralPath $TargetBin -PathType Leaf) {
    [System.IO.File]::Replace($StageBin, $TargetBin, [NullString]::Value)
  } else {
    [System.IO.File]::Move($StageBin, $TargetBin)
  }
  $StageBin = $null

  Write-Output "Installed inferyard v$Ver to $TargetBin"

  $NormalizedInstallDir = $ResolvedInstallDir.TrimEnd('\')
  $PathEntries = if ($env:PATH) {
    @($env:PATH -split ';' | ForEach-Object { $_.Trim().TrimEnd('\') })
  } else {
    @()
  }
  if ($PathEntries -notcontains $NormalizedInstallDir) {
    Write-Output ''
    Write-Output "Add $NormalizedInstallDir to your PATH to run inferyard directly:"
    Write-Output "  `$env:PATH = `"$NormalizedInstallDir;`$env:PATH`""
  }
} finally {
  if ($StageBin -and (Test-Path -LiteralPath $StageBin)) {
    Remove-Item -LiteralPath $StageBin -Force -ErrorAction SilentlyContinue
  }
  if (Test-Path -LiteralPath $TmpDir) {
    Remove-Item -LiteralPath $TmpDir -Recurse -Force -ErrorAction SilentlyContinue
  }
}
