package remote

import (
	"fmt"
	"regexp"
	"strings"
)

const (
	inferyardUpdateManifestURL          = "https://updates.evolocal.ai/latest.json"
	inferyardPrimaryReleaseDownloadBase = "https://updates.evolocal.ai/releases/v"
	inferyardReleaseDownloadBase        = "https://github.com/evolocal/inferyard/releases/download/v"
	inferyardReleaseLatestURL           = "https://github.com/evolocal/inferyard/releases/latest"
)

var strictSemverPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
}

func powerShellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}

func strictSemver(version string) (string, bool) {
	trimmed := strings.TrimPrefix(strings.TrimSpace(version), "v")
	if !strictSemverPattern.MatchString(trimmed) {
		return "", false
	}
	return trimmed, true
}

func isHTTPURL(value string) bool {
	lower := strings.ToLower(value)
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")
}

func unixHubFlags(addrs []string) string {
	var hubFlags strings.Builder
	for _, addr := range addrs {
		fmt.Fprintf(&hubFlags, " --hub %s", shellQuote(addr))
	}
	return hubFlags.String()
}

func windowsHubList(addrs []string) string {
	var hubs strings.Builder
	for index, addr := range addrs {
		if index > 0 {
			hubs.WriteString(", ")
		}
		hubs.WriteString(powerShellQuote(addr))
	}
	return hubs.String()
}

func unixJoinScript(session PairingSession, version, source, proxy string) (string, error) {
	if strings.ContainsAny(version+source+proxy, "\r\n\x00") {
		return "", fmt.Errorf("invalid pairing script metadata")
	}
	var script strings.Builder
	script.WriteString("#!/bin/sh\nset -eu\n")
	if proxy != "" {
		fmt.Fprintf(&script, "export HTTPS_PROXY=%s HTTP_PROXY=%s\n", shellQuote(proxy), shellQuote(proxy))
	}
	if source != "" && !isHTTPURL(source) {
		fmt.Fprintf(&script, "export INFERYARD_MODEL_SOURCE=%s\n", shellQuote(source))
	}
	script.WriteString(unixPlatformDetectSnippet())
	script.WriteString(unixVersionResolveSnippet(version))
	script.WriteString(unixInstallInferyarddSnippet())
	fmt.Fprintf(&script, "exec \"$BIN\" node join%s --code %s --ca-sha256 %s\n",
		unixHubFlags(session.CandidateAddrs), shellQuote(session.Code), shellQuote(session.CASha256))
	return script.String(), nil
}

func windowsJoinScript(session PairingSession, version, source, proxy string) (string, error) {
	if strings.ContainsAny(version+source+proxy, "\r\n\x00") {
		return "", fmt.Errorf("invalid pairing script metadata")
	}
	var script strings.Builder
	script.WriteString("$ErrorActionPreference = 'Stop'\n")
	script.WriteString("try { [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12 } catch {}\n")
	if proxy != "" {
		fmt.Fprintf(&script, "$env:HTTPS_PROXY = %s\n$env:HTTP_PROXY = %s\n", powerShellQuote(proxy), powerShellQuote(proxy))
	}
	if source != "" && !isHTTPURL(source) {
		fmt.Fprintf(&script, "$env:INFERYARD_MODEL_SOURCE = %s\n", powerShellQuote(source))
	}
	script.WriteString(windowsArchCheckSnippet())
	script.WriteString(windowsVersionResolveSnippet(version))
	script.WriteString(windowsInstallInferyarddSnippet())
	fmt.Fprintf(&script, "$Hubs = @(%s)\n", windowsHubList(session.CandidateAddrs))
	script.WriteString("$HubArgs = @(foreach ($Hub in $Hubs) { '--hub'; $Hub })\n")
	fmt.Fprintf(&script, "& $Bin node join @HubArgs --code %s --ca-sha256 %s\n",
		powerShellQuote(session.Code), powerShellQuote(session.CASha256))
	return script.String(), nil
}

func unixPlatformDetectSnippet() string {
	return `RAW_OS=$(uname -s)
case "$RAW_OS" in
  Darwin) OS="darwin" ;;
  Linux) OS="linux" ;;
  *) printf 'Unsupported OS: %s\n' "$RAW_OS" >&2; exit 1 ;;
esac
RAW_ARCH=$(uname -m)
case "$RAW_ARCH" in
  arm64|aarch64) ARCH="arm64" ;;
  x86_64|amd64) ARCH="amd64" ;;
  *) printf 'Unsupported architecture: %s\n' "$RAW_ARCH" >&2; exit 1 ;;
esac
`
}

func unixVersionResolveSnippet(version string) string {
	if ver, ok := strictSemver(version); ok {
		return fmt.Sprintf("VER=%s\n", shellQuote(ver))
	}
	return fmt.Sprintf(`VER=""
if MANIFEST=$(curl -fsSL %s 2>/dev/null); then
  VER=$(printf '%%s\n' "$MANIFEST" | awk '
    { s = s " " $0 }
    END {
      if (match(s, /[^\\]"tag_name"[ \t\r]*:[ \t\r]*"[^"]*"/)) {
        v = substr(s, RSTART, RLENGTH)
        sub(/^[^"]*"tag_name"[ \t\r]*:[ \t\r]*"v?/, "", v)
        sub(/"$/, "", v)
        if (v ~ /^[0-9]+\.[0-9]+\.[0-9]+$/) print v
      }
    }
  ' || true)
fi
if [ -z "$VER" ]; then
  LATEST_URL=$(curl -fsSL -o /dev/null -w '%%{url_effective}' %s)
  case "$LATEST_URL" in
    */tag/v*) VER=${LATEST_URL##*/tag/v} ;;
    *) printf 'Failed to resolve latest InferYard release tag from %%s\n' "$LATEST_URL" >&2; exit 1 ;;
  esac
  VER=${VER%%%%[/?#]*}
fi
if ! printf '%%s\n' "$VER" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+$'; then
  printf 'Invalid resolved InferYard release version: %%s\n' "$VER" >&2
  exit 1
fi
`, shellQuote(inferyardUpdateManifestURL), shellQuote(inferyardReleaseLatestURL))
}

func unixInstallInferyarddSnippet() string {
	return `ASSET="inferyardd-v${VER}-${OS}-${ARCH}"
PRIMARY_BASE_URL="` + inferyardPrimaryReleaseDownloadBase + `${VER}"
FALLBACK_BASE_URL="` + inferyardReleaseDownloadBase + `${VER}"
if command -v sha256sum >/dev/null 2>&1; then
  SHA_TOOL="sha256sum"
elif command -v shasum >/dev/null 2>&1; then
  SHA_TOOL="shasum"
else
  printf 'Neither sha256sum nor shasum is available to verify %s\n' "$ASSET" >&2
  exit 1
fi
TMP_DIR=$(mktemp -d)
TMP_BIN=""
trap 'rm -rf "$TMP_DIR" ${TMP_BIN:+"$TMP_BIN"}' EXIT HUP INT TERM
VERIFIED=0
LAST_ERR=""
for BASE_URL in "$PRIMARY_BASE_URL" "$FALLBACK_BASE_URL"; do
  rm -f "$TMP_DIR/SHA256SUMS" "$TMP_DIR/$ASSET"
  if ! curl --fail --silent --show-error --location --output "$TMP_DIR/SHA256SUMS" "$BASE_URL/SHA256SUMS"; then
    LAST_ERR="Failed to download SHA256SUMS from $BASE_URL"
    continue
  fi
  if ! curl --fail --silent --show-error --location --output "$TMP_DIR/$ASSET" "$BASE_URL/$ASSET"; then
    LAST_ERR="Failed to download $ASSET from $BASE_URL"
    continue
  fi
  EXPECTED_SHA=$(awk -v target="$ASSET" '
    {
      sub(/\r$/, "", $0)
      if (NF != 2) next
      hash = tolower($1)
      name = $2
      sub(/^\*/, "", name)
      sub(/^\.\//, "", name)
      if (name == target && length(hash) == 64 && hash ~ /^[0-9a-f]+$/) {
        if (found != "" && found != hash) { conflict = 1; exit 0 }
        found = hash
      }
    }
    END { if (!conflict && found != "") print found }
  ' "$TMP_DIR/SHA256SUMS" || true)
  if [ -z "$EXPECTED_SHA" ]; then
    LAST_ERR="Missing SHA-256 entry for $ASSET in SHA256SUMS"
    continue
  fi
  if [ "$SHA_TOOL" = "sha256sum" ]; then
    ACTUAL_SHA=$(sha256sum "$TMP_DIR/$ASSET" | awk '{print tolower($1)}')
  else
    ACTUAL_SHA=$(shasum -a 256 "$TMP_DIR/$ASSET" | awk '{print tolower($1)}')
  fi
  if [ -z "$ACTUAL_SHA" ] || [ "$ACTUAL_SHA" != "$EXPECTED_SHA" ]; then
    LAST_ERR="SHA-256 checksum mismatch for $ASSET"
    continue
  fi
  VERIFIED=1
  break
done
if [ "$VERIFIED" != "1" ]; then
  printf '%s\n' "${LAST_ERR:-Failed to download and verify $ASSET}" >&2
  exit 1
fi
STATE_DIR="${INFERYARD_NODE_STATE_DIR:-$HOME/.inferyard/node}"
BIN_DIR="$STATE_DIR/runtime/$VER"
BIN="$BIN_DIR/inferyardd"
mkdir -p "$BIN_DIR"
TMP_BIN="$BIN_DIR/.inferyardd.tmp.$$"
cp "$TMP_DIR/$ASSET" "$TMP_BIN"
chmod 0700 "$TMP_BIN"
mv -f "$TMP_BIN" "$BIN"
TMP_BIN=""
rm -rf "$TMP_DIR"
(mkdir -p "$HOME/.local/bin" && ln -sf "$BIN" "$HOME/.local/bin/inferyardd") 2>/dev/null || true
`
}

func windowsArchCheckSnippet() string {
	return `$Arch = ''
try { $Arch = [string][System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture } catch {}
if (-not $Arch) { $Arch = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE } }
if ($Arch -notin @('X64', 'AMD64')) { throw "Unsupported Windows architecture: $Arch (only windows-amd64 is supported)" }
`
}

func windowsVersionResolveSnippet(version string) string {
	if ver, ok := strictSemver(version); ok {
		return fmt.Sprintf("$Ver = %s\n", powerShellQuote(ver))
	}
	return fmt.Sprintf(`$Ver = $null
try {
  $ManifestIwr = @{ UseBasicParsing = $true; Uri = %s }
  if ($env:HTTPS_PROXY) { $ManifestIwr.Proxy = $env:HTTPS_PROXY }
  $ManifestResp = Invoke-WebRequest @ManifestIwr
  $ManifestRaw = if ($ManifestResp.Content -is [byte[]]) { [System.Text.Encoding]::UTF8.GetString($ManifestResp.Content) } else { [string]$ManifestResp.Content }
  $Manifest = $ManifestRaw | ConvertFrom-Json
  if ($Manifest -and $Manifest.tag_name) {
    $Candidate = ([string]$Manifest.tag_name).Trim()
    if ($Candidate.StartsWith('v')) { $Candidate = $Candidate.Substring(1) }
    if ($Candidate -match '\A\d+\.\d+\.\d+\z') { $Ver = $Candidate }
  }
} catch {}
if (-not $Ver) {
  $Req = [System.Net.HttpWebRequest][System.Net.WebRequest]::Create(%s)
  $Req.AllowAutoRedirect = $true
  $Req.MaximumAutomaticRedirections = 5
  $Req.UserAgent = 'inferyard-installer'
  if ($env:HTTPS_PROXY) { $Req.Proxy = New-Object System.Net.WebProxy($env:HTTPS_PROXY) }
  $Resp = $Req.GetResponse()
  try { $LatestUrl = $Resp.ResponseUri.AbsoluteUri } finally { $Resp.Close() }
  if (-not ($LatestUrl -match '/tag/v(\d+\.\d+\.\d+)(?:[/?#]|$)')) {
    throw "Failed to resolve latest InferYard release tag from $LatestUrl"
  }
  $Ver = $Matches[1]
}
`, powerShellQuote(inferyardUpdateManifestURL), powerShellQuote(inferyardReleaseLatestURL))
}

func windowsInstallInferyarddSnippet() string {
	return `$Asset = "inferyardd-v${Ver}-windows-amd64.exe"
$BaseUrls = @("` + inferyardPrimaryReleaseDownloadBase + `${Ver}", "` + inferyardReleaseDownloadBase + `${Ver}")
$TmpDir = Join-Path ([System.IO.Path]::GetTempPath()) ('inferyard-join-' + [System.Guid]::NewGuid().ToString('N'))
$StageBin = $null
New-Item -ItemType Directory -Path $TmpDir -Force | Out-Null
try {
  $TmpSums = Join-Path $TmpDir 'SHA256SUMS'
  $TmpBin = Join-Path $TmpDir $Asset
  $IwrParams = @{ UseBasicParsing = $true }
  if ($env:HTTPS_PROXY) { $IwrParams.Proxy = $env:HTTPS_PROXY }
  $Verified = $false
  $LastErr = $null
  foreach ($BaseUrl in $BaseUrls) {
    try {
      if (Test-Path -LiteralPath $TmpSums) { Remove-Item -LiteralPath $TmpSums -Force -ErrorAction SilentlyContinue }
      if (Test-Path -LiteralPath $TmpBin) { Remove-Item -LiteralPath $TmpBin -Force -ErrorAction SilentlyContinue }
      Invoke-WebRequest @IwrParams -Uri "$BaseUrl/SHA256SUMS" -OutFile $TmpSums
      Invoke-WebRequest @IwrParams -Uri "$BaseUrl/$Asset" -OutFile $TmpBin
      $ExpectedSha = $null
      foreach ($Line in @(Get-Content -LiteralPath $TmpSums)) {
        if ($null -eq $Line) { continue }
        $Trimmed = $Line.Trim()
        if ($Trimmed -match '^([0-9a-fA-F]{64})\s+\*?(?:\./)?(.+)$' -and $Matches[2].Trim() -eq $Asset) {
          $Digest = $Matches[1].ToLowerInvariant()
          if ($ExpectedSha -and $ExpectedSha -ne $Digest) { throw "Conflicting SHA-256 entries for $Asset in SHA256SUMS" }
          $ExpectedSha = $Digest
        }
      }
      if (-not $ExpectedSha) { throw "Missing SHA-256 entry for $Asset in SHA256SUMS" }
      $ActualSha = (Get-FileHash -Algorithm SHA256 -Path $TmpBin).Hash.ToLowerInvariant()
      if ($ActualSha -ne $ExpectedSha) { throw "SHA-256 checksum mismatch for $Asset" }
      $Verified = $true
      break
    } catch {
      $LastErr = $_.Exception.Message
    }
  }
  if (-not $Verified) { if ($LastErr) { throw $LastErr } else { throw "Failed to download and verify $Asset" } }
  $StateDir = if ($env:INFERYARD_NODE_STATE_DIR) { $env:INFERYARD_NODE_STATE_DIR } else { Join-Path $HOME '.inferyard\node' }
  $BinDir = Join-Path (Join-Path $StateDir 'runtime') $Ver
  New-Item -ItemType Directory -Path $BinDir -Force | Out-Null
  $Bin = Join-Path $BinDir 'inferyardd.exe'
  $StageBin = Join-Path $BinDir ('.inferyardd.tmp.' + $PID + '.exe')
  Copy-Item -LiteralPath $TmpBin -Destination $StageBin -Force
  Move-Item -LiteralPath $StageBin -Destination $Bin -Force
  $StageBin = $null
  try {
    if ($env:LOCALAPPDATA) {
      $LocalBinDir = Join-Path (Join-Path $env:LOCALAPPDATA 'inferyard') 'bin'
      New-Item -ItemType Directory -Path $LocalBinDir -Force | Out-Null
      Copy-Item -LiteralPath $Bin -Destination (Join-Path $LocalBinDir 'inferyardd.exe') -Force
    }
  } catch {}
} finally {
  if ($StageBin -and (Test-Path -LiteralPath $StageBin)) { Remove-Item -LiteralPath $StageBin -Force -ErrorAction SilentlyContinue }
  Remove-Item -LiteralPath $TmpDir -Recurse -Force -ErrorAction SilentlyContinue
}
`
}
