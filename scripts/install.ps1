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
                        Defaults to the latest release.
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
  INFERYARD_LINK_STUDIO           Set to 1 or true for -LinkStudio (works with irm | iex)
  INFERYARD_FORCE_STANDALONE      Set to 1 or true for -ForceStandalone (works with irm | iex)
  INFERYARD_IGNORE_SYSTEM_STUDIO  Set to 1 to skip default Windows Studio path detection
  HTTPS_PROXY                     Optional HTTPS proxy URL
'@
  return
}

function Test-TruthyEnv {
  param([string]$Value)
  if ([string]::IsNullOrWhiteSpace($Value)) {
    return $false
  }
  $Norm = $Value.Trim().ToLowerInvariant()
  return ($Norm -eq '1' -or $Norm -eq 'true')
}

if (-not $LinkStudio -and (Test-TruthyEnv -Value $env:INFERYARD_LINK_STUDIO)) {
  $LinkStudio = $true
}
if (-not $ForceStandalone -and (Test-TruthyEnv -Value $env:INFERYARD_FORCE_STANDALONE)) {
  $ForceStandalone = $true
}

if ($LinkStudio -and $ForceStandalone) {
  throw '-LinkStudio and -ForceStandalone are mutually exclusive'
}

try {
  [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
} catch {}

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

$DefaultRepo = 'evolocal/inferyard'
$Repo = $Repo.Trim()
if ($Repo -notmatch '\A[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+\z' -or $Repo.Contains('..')) {
  throw "Invalid repository name: $Repo (expected owner/repo)"
}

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

function Test-ValidInstallerUrl {
  param([string]$Url)
  if ([string]::IsNullOrWhiteSpace($Url) -or $Url -match '[\s\x00-\x1f\x7f]') {
    return $false
  }
  if ($Url -imatch '\Ahttps://[^/?#]+') {
    return $true
  }
  if ($Url -imatch '\Ahttp://(?:127\.0\.0\.1|localhost|\[::1\])(?::\d+)?(?:/.*)?\z') {
    return $true
  }
  return $false
}

$BaseUrl = $null
if (-not [string]::IsNullOrWhiteSpace($DownloadBase)) {
  $TrimmedBase = $DownloadBase.Trim()
  if (-not (Test-ValidInstallerUrl -Url $TrimmedBase)) {
    throw "Invalid download base URL: $DownloadBase"
  }
  $BaseUrl = $TrimmedBase.TrimEnd('/')
}

$UpdateBase = if (-not [string]::IsNullOrWhiteSpace($env:INFERYARD_UPDATE_BASE)) {
  $env:INFERYARD_UPDATE_BASE.Trim()
} else {
  'https://updates.evolocal.ai'
}
if (-not (Test-ValidInstallerUrl -Url $UpdateBase)) {
  throw "Invalid update base URL: $UpdateBase"
}
$UpdateBase = $UpdateBase.TrimEnd('/')

$GitHubBase = if (-not [string]::IsNullOrWhiteSpace($env:INFERYARD_GITHUB_BASE)) {
  $env:INFERYARD_GITHUB_BASE.Trim()
} else {
  'https://github.com'
}
if (-not (Test-ValidInstallerUrl -Url $GitHubBase)) {
  throw "Invalid GitHub base URL: $GitHubBase"
}
$GitHubBase = $GitHubBase.TrimEnd('/')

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

    $TargetBin = Join-Path $InstallDir 'inferyard.exe'
    if (Test-Path -LiteralPath $TargetBin -PathType Leaf) {
      $ResolvedStale = (Get-Item -LiteralPath $TargetBin).FullName
      if (-not [string]::Equals($ResolvedStale, $DetectedStudioCli, [System.StringComparison]::OrdinalIgnoreCase)) {
        Remove-Item -LiteralPath $ResolvedStale -Force
        Write-Output "Removed stale standalone CLI at $ResolvedStale"
      }
    }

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
  1. Enable CLI integration in InferYard Studio (Settings -> Desktop & Background -> Command-Line Tool)
  2. Link Studio's CLI bin directory onto your user PATH (-LinkStudio):
     & ([scriptblock]::Create((irm https://updates.evolocal.ai/install.ps1))) -LinkStudio
     or: `$env:INFERYARD_LINK_STUDIO='1'; irm https://updates.evolocal.ai/install.ps1 | iex
  3. Install a separate standalone binary (-ForceStandalone):
     & ([scriptblock]::Create((irm https://updates.evolocal.ai/install.ps1))) -ForceStandalone
     or: `$env:INFERYARD_FORCE_STANDALONE='1'; irm https://updates.evolocal.ai/install.ps1 | iex
"@
  }
}

function Open-SafeHttpResponse {
  param(
    [string]$Uri,
    [int]$MaxRedirects = 5
  )
  $CurrentUri = [System.Uri]$Uri
  $RequireHttps = $CurrentUri.Scheme.Equals('https', [System.StringComparison]::OrdinalIgnoreCase)
  for ($Hop = 0; $Hop -le $MaxRedirects; $Hop++) {
    if ($RequireHttps -and -not $CurrentUri.Scheme.Equals('https', [System.StringComparison]::OrdinalIgnoreCase)) {
      throw "Refusing insecure redirect from HTTPS to $($CurrentUri.AbsoluteUri)"
    }
    if (-not (Test-ValidInstallerUrl -Url $CurrentUri.AbsoluteUri)) {
      throw "Refusing redirect to disallowed URL: $($CurrentUri.AbsoluteUri)"
    }
    $Req = [System.Net.HttpWebRequest][System.Net.WebRequest]::Create($CurrentUri)
    $Req.AllowAutoRedirect = $false
    $Req.UserAgent = 'inferyard-installer'
    if ($env:HTTPS_PROXY) {
      $Req.Proxy = New-Object System.Net.WebProxy($env:HTTPS_PROXY)
    } elseif ($CurrentUri.Scheme.Equals('http', [System.StringComparison]::OrdinalIgnoreCase) -and $env:HTTP_PROXY) {
      $Req.Proxy = New-Object System.Net.WebProxy($env:HTTP_PROXY)
    }
    $Resp = $null
    try {
      $Resp = $Req.GetResponse()
    } catch [System.Net.WebException] {
      $WebResp = $_.Exception.Response
      if ($null -eq $WebResp) { throw }
      $StatusCode = [int]$WebResp.StatusCode
      if ($StatusCode -in @(301, 302, 303, 307, 308)) {
        $Loc = $WebResp.Headers['Location']
        $WebResp.Close()
        if ([string]::IsNullOrWhiteSpace($Loc)) {
          throw "Redirect from $($CurrentUri.AbsoluteUri) missing Location header"
        }
        if ($Hop -eq $MaxRedirects) {
          throw "Too many redirects resolving $Uri"
        }
        $CurrentUri = New-Object System.Uri($CurrentUri, $Loc)
        continue
      }
      $WebResp.Close()
      throw
    }
    $StatusCode = [int]$Resp.StatusCode
    if ($StatusCode -in @(301, 302, 303, 307, 308)) {
      $Loc = $Resp.Headers['Location']
      $Resp.Close()
      if ([string]::IsNullOrWhiteSpace($Loc)) {
        throw "Redirect from $($CurrentUri.AbsoluteUri) missing Location header"
      }
      if ($Hop -eq $MaxRedirects) {
        throw "Too many redirects resolving $Uri"
      }
      $CurrentUri = New-Object System.Uri($CurrentUri, $Loc)
      continue
    }
    return $Resp
  }
  throw "Too many redirects resolving $Uri"
}

function Invoke-SafeDownload {
  param(
    [string]$Uri,
    [string]$OutFile
  )
  $Resp = Open-SafeHttpResponse -Uri $Uri
  try {
    $InStream = $Resp.GetResponseStream()
    $OutStream = [System.IO.File]::Open($OutFile, [System.IO.FileMode]::Create, [System.IO.FileAccess]::Write, [System.IO.FileShare]::None)
    try {
      $InStream.CopyTo($OutStream)
    } catch {
      $OutStream.Dispose()
      Remove-Item -LiteralPath $OutFile -Force -ErrorAction SilentlyContinue
      throw
    } finally {
      $OutStream.Dispose()
      $InStream.Dispose()
    }
  } finally {
    $Resp.Close()
  }
}

function Invoke-DownloadAndVerify {
  param(
    [string]$DownloadBaseUrl,
    [string]$AssetName,
    [string]$SumsPath,
    [string]$BinPath
  )
  if (Test-Path -LiteralPath $SumsPath) {
    Remove-Item -LiteralPath $SumsPath -Force
  }
  if (Test-Path -LiteralPath $BinPath) {
    Remove-Item -LiteralPath $BinPath -Force
  }

  Invoke-SafeDownload -Uri "$DownloadBaseUrl/SHA256SUMS" -OutFile $SumsPath

  $ExpectedSha = $null
  foreach ($Line in @(Get-Content -LiteralPath $SumsPath)) {
    if ($null -eq $Line) { continue }
    $Trimmed = $Line.Trim()
    if ($Trimmed -match '^([0-9a-fA-F]{64})\s+\*?(?:\./)?(\S+)$' -and $Matches[2] -eq $AssetName) {
      $CandidateSha = $Matches[1].ToLowerInvariant()
      if ($null -eq $ExpectedSha) {
        $ExpectedSha = $CandidateSha
      } elseif ($ExpectedSha -ne $CandidateSha) {
        throw "Conflicting SHA-256 entries for $AssetName in SHA256SUMS"
      }
    }
  }
  if (-not $ExpectedSha) {
    throw "Missing SHA-256 entry for $AssetName in SHA256SUMS"
  }

  Invoke-SafeDownload -Uri "$DownloadBaseUrl/$AssetName" -OutFile $BinPath

  $Sha256 = [System.Security.Cryptography.SHA256]::Create()
  $BinStream = [System.IO.File]::OpenRead($BinPath)
  try {
    $ActualSha = ([System.BitConverter]::ToString($Sha256.ComputeHash($BinStream)) -replace '-', '').ToLowerInvariant()
  } finally {
    $BinStream.Dispose()
    $Sha256.Dispose()
  }
  if ($ActualSha -ne $ExpectedSha) {
    throw "SHA-256 checksum mismatch for $AssetName (expected $ExpectedSha, got $ActualSha)"
  }
}

$TmpDir = Join-Path ([System.IO.Path]::GetTempPath()) ('inferyard-install-' + [System.Guid]::NewGuid().ToString('N'))
$StageBin = $null

try {
  New-Item -ItemType Directory -Path $TmpDir -Force | Out-Null
  if (-not $Ver) {
    if ($Repo -ceq $DefaultRepo -and -not $BaseUrl) {
      try {
        $ManifestUrl = "$UpdateBase/latest.json"
        $TmpManifest = Join-Path $TmpDir 'latest.json'
        Invoke-SafeDownload -Uri $ManifestUrl -OutFile $TmpManifest
        $ManifestObj = [System.IO.File]::ReadAllText($TmpManifest, [System.Text.Encoding]::UTF8) | ConvertFrom-Json
        if ($null -ne $ManifestObj) {
          $IsDraft = $false
          $IsPrerelease = $false
          if ($ManifestObj.PSObject.Properties['draft']) { $IsDraft = ($ManifestObj.draft -eq $true) }
          if ($ManifestObj.PSObject.Properties['prerelease']) { $IsPrerelease = ($ManifestObj.prerelease -eq $true) }
          if (-not $IsDraft -and -not $IsPrerelease -and $ManifestObj.PSObject.Properties['tag_name'] -and ($ManifestObj.tag_name -is [string])) {
            $TagName = $ManifestObj.tag_name.Trim()
            if ($TagName -cmatch '\Av(\d+\.\d+\.\d+)\z') {
              $Ver = $Matches[1]
            }
          }
        }
      } catch {
        $Ver = $null
      }
    }

    if (-not $Ver) {
      $LatestEndpoint = "$GitHubBase/$Repo/releases/latest"
      $Resp = Open-SafeHttpResponse -Uri $LatestEndpoint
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
  }

  $Asset = "inferyard-v$Ver-windows-amd64.exe"
  $PrimaryBase = $null
  $FallbackBase = $null
  if ($BaseUrl) {
    $PrimaryBase = $BaseUrl
  } elseif ($Repo -ceq $DefaultRepo) {
    $PrimaryBase = "$UpdateBase/releases/v$Ver"
    $CandidateFallback = "$GitHubBase/$Repo/releases/download/v$Ver"
    if ($CandidateFallback -ne $PrimaryBase) {
      $FallbackBase = $CandidateFallback
    }
  } else {
    $PrimaryBase = "$GitHubBase/$Repo/releases/download/v$Ver"
  }

  $TmpSums = Join-Path $TmpDir 'SHA256SUMS'
  $TmpBin = Join-Path $TmpDir $Asset

  Write-Output "Downloading inferyard v$Ver (windows-amd64)..."
  if ($FallbackBase) {
    try {
      Invoke-DownloadAndVerify -DownloadBaseUrl $PrimaryBase -AssetName $Asset -SumsPath $TmpSums -BinPath $TmpBin
    } catch {
      $ErrMsg = $_.Exception.Message
      if ($ErrMsg -match 'SHA-256 checksum mismatch|Conflicting SHA-256 entries') {
        [System.Console]::Error.WriteLine("Warning: $ErrMsg from primary download mirror; falling back to GitHub Releases...")
      } else {
        [System.Console]::Error.WriteLine('Primary download mirror unavailable; falling back to GitHub Releases...')
      }
      Invoke-DownloadAndVerify -DownloadBaseUrl $FallbackBase -AssetName $Asset -SumsPath $TmpSums -BinPath $TmpBin
    }
  } else {
    Invoke-DownloadAndVerify -DownloadBaseUrl $PrimaryBase -AssetName $Asset -SumsPath $TmpSums -BinPath $TmpBin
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
  $UserPathRaw = [System.Environment]::GetEnvironmentVariable('Path', 'User')
  $UserEntries = if ($UserPathRaw) {
    @($UserPathRaw -split ';' | Where-Object { -not [string]::IsNullOrWhiteSpace($_) } | ForEach-Object { $_.Trim().TrimEnd('\') })
  } else {
    @()
  }
  $AlreadyInUserPath = $false
  foreach ($Entry in $UserEntries) {
    if ([string]::Equals($Entry, $NormalizedInstallDir, [System.StringComparison]::OrdinalIgnoreCase)) {
      $AlreadyInUserPath = $true
      break
    }
  }

  if ($AlreadyInUserPath) {
    Write-Output "Install directory is already in user PATH: $NormalizedInstallDir"
  } elseif ($env:INFERYARD_SKIP_USER_PATH_MUTATION -eq '1') {
    Write-Output "Add $NormalizedInstallDir to your user PATH:"
    Write-Output "  [Environment]::SetEnvironmentVariable('Path', `"$NormalizedInstallDir;`" + [Environment]::GetEnvironmentVariable('Path', 'User'), 'User')"
  } else {
    try {
      $UpdatedUserPath = if ([string]::IsNullOrWhiteSpace($UserPathRaw)) { $NormalizedInstallDir } else { "$NormalizedInstallDir;$UserPathRaw" }
      [System.Environment]::SetEnvironmentVariable('Path', $UpdatedUserPath, 'User')
      Write-Output "Added $NormalizedInstallDir to user PATH (open a new terminal to run inferyard directly)"
    } catch {
      Write-Output "Unable to update user PATH automatically ($($_.Exception.Message)). Run:"
      Write-Output "  [Environment]::SetEnvironmentVariable('Path', `"$NormalizedInstallDir;`" + [Environment]::GetEnvironmentVariable('Path', 'User'), 'User')"
    }
  }

  $PathEntries = if ($env:PATH) {
    @($env:PATH -split ';' | ForEach-Object { $_.Trim().TrimEnd('\') })
  } else {
    @()
  }
  if ($PathEntries -notcontains $NormalizedInstallDir) {
    Write-Output ''
    Write-Output "For the current PowerShell session, run:"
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
