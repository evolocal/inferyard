package remote

import (
	"fmt"
	"strings"
)

func cleanManualStateDir(stateDir string) string {
	dir := strings.TrimSpace(stateDir)
	if dir == "" || strings.ContainsAny(dir, "\r\n\x00") {
		return ""
	}
	return dir
}

func manualUnixVersionAndAsset(version string) string {
	if ver, ok := strictSemver(version); ok {
		return fmt.Sprintf(
			`V=%s; F="inferyardd-v%s-${O}-${A}"; U1=%s; U2=%s`,
			shellQuote(ver), ver,
			shellQuote(inferyardPrimaryReleaseDownloadBase+ver),
			shellQuote(inferyardReleaseDownloadBase+ver),
		)
	}
	return fmt.Sprintf(
		`V=""; if M=$(curl -fsSL %s 2>/dev/null); then `+
			`V=$(printf '%%s\n' "$M" | awk '{s=s " " $0} END {if (match(s, /[^\\]"tag_name"[ \t\r]*:[ \t\r]*"[^"]*"/)) {v=substr(s, RSTART, RLENGTH); sub(/^[^"]*"tag_name"[ \t\r]*:[ \t\r]*"v?/, "", v); sub(/"$/, "", v); if (v ~ /^[0-9]+\.[0-9]+\.[0-9]+$/) print v}}' || true); `+
			`fi; `+
			`if [ -z "$V" ]; then `+
			`LU=$(curl -fsSL -o /dev/null -w '%%{url_effective}' %s); `+
			`case "$LU" in */tag/v*) V=${LU##*/tag/v}; V=${V%%%%[/?#]*} ;; *) exit 1 ;; esac; `+
			`fi; `+
			`printf '%%s\n' "$V" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+$' || exit 1; `+
			`F="inferyardd-v${V}-${O}-${A}"; U1="%s${V}"; U2="%s${V}"`,
		shellQuote(inferyardUpdateManifestURL),
		shellQuote(inferyardReleaseLatestURL),
		inferyardPrimaryReleaseDownloadBase,
		inferyardReleaseDownloadBase,
	)
}

func manualWindowsVersionAndAsset(version string) string {
	if ver, ok := strictSemver(version); ok {
		return fmt.Sprintf(
			`$V=%s; $F=%s; $Us=@(%s,%s)`,
			powerShellQuote(ver),
			powerShellQuote("inferyardd-v"+ver+"-windows-amd64.exe"),
			powerShellQuote(inferyardPrimaryReleaseDownloadBase+ver),
			powerShellQuote(inferyardReleaseDownloadBase+ver),
		)
	}
	return fmt.Sprintf(
		`$V=$null; try { $Mp=@{UseBasicParsing=$true;Uri=%s}; if ($env:HTTPS_PROXY) { $Mp.Proxy=$env:HTTPS_PROXY }; `+
			`$Mr=Invoke-WebRequest @Mp; $Mj=if ($Mr.Content -is [byte[]]) { [System.Text.Encoding]::UTF8.GetString($Mr.Content) } else { [string]$Mr.Content }; `+
			`$Mo=$Mj | ConvertFrom-Json; if ($Mo -and $Mo.tag_name) { $Vc=([string]$Mo.tag_name).Trim(); `+
			`if ($Vc.StartsWith('v')) { $Vc=$Vc.Substring(1) }; if ($Vc -match '\A\d+\.\d+\.\d+\z') { $V=$Vc } } } catch {}; `+
			`if (-not $V) { `+
			`$Rq=[System.Net.HttpWebRequest][System.Net.WebRequest]::Create(%s); `+
			`$Rq.AllowAutoRedirect=$true; $Rq.MaximumAutomaticRedirections=5; $Rq.UserAgent='inferyard-installer'; `+
			`if ($env:HTTPS_PROXY) { $Rq.Proxy=New-Object System.Net.WebProxy($env:HTTPS_PROXY) }; `+
			`$Rs=$Rq.GetResponse(); try { $LU=$Rs.ResponseUri.AbsoluteUri } finally { $Rs.Close() }; `+
			`if (-not ($LU -match '/tag/v(\d+\.\d+\.\d+)(?:[/?#]|$)')) { throw "Failed to resolve latest InferYard release tag from $LU" }; `+
			`$V=$Matches[1] }; `+
			`$F="inferyardd-v${V}-windows-amd64.exe"; $Us=@("%s${V}","%s${V}")`,
		powerShellQuote(inferyardUpdateManifestURL),
		powerShellQuote(inferyardReleaseLatestURL),
		inferyardPrimaryReleaseDownloadBase,
		inferyardReleaseDownloadBase,
	)
}

// ManualUpgradeCommandUnix renders a single-line POSIX command that downloads,
// SHA-256 verifies, and stages inferyardd (and optionally refreshes autostart or starts node connect).
func ManualUpgradeCommandUnix(version, stateDir string, startConnect bool) string {
	dir := cleanManualStateDir(stateDir)
	sdExpr := `SD="${INFERYARD_NODE_STATE_DIR:-$HOME/.inferyard/node}"`
	if dir != "" {
		sdExpr = "SD=" + shellQuote(dir)
	}
	connectTail := ""
	if startConnect {
		connectCmd := `exec "$B" node connect`
		if dir != "" {
			connectCmd += ` --state-dir "$SD"`
		}
		connectTail = `; if [ -f "$SD/autostart.json" ] && [ ! -L "$SD/autostart.json" ]; then ` +
			`exec "$B" node autostart install --state-dir "$SD"; else ` + connectCmd + `; fi`
	}
	return `(set -eu; ` +
		`case "$(uname -s)" in Darwin) O=darwin ;; Linux) O=linux ;; *) exit 1 ;; esac; ` +
		`case "$(uname -m)" in arm64|aarch64) A=arm64 ;; x86_64|amd64) A=amd64 ;; *) exit 1 ;; esac; ` +
		manualUnixVersionAndAsset(version) + `; ` +
		`if command -v sha256sum >/dev/null 2>&1; then H=sha256sum; ` +
		`elif command -v shasum >/dev/null 2>&1; then H=shasum; ` +
		`else exit 1; fi; ` +
		`T=$(mktemp -d); TB=""; trap 'rm -rf "$T" ${TB:+"$TB"}' EXIT HUP INT TERM; ` +
		`OK=0; for U in "$U1" "$U2"; do rm -f "$T/SHA256SUMS" "$T/$F"; ` +
		`curl -fsSL -o "$T/SHA256SUMS" "$U/SHA256SUMS" || continue; ` +
		`curl -fsSL -o "$T/$F" "$U/$F" || continue; ` +
		`E=$(awk -v t="$F" '{sub(/\r$/,"");if(NF!=2)next;h=tolower($1);n=$2;sub(/^\*/,"",n);sub(/^\.\//,"",n);if(n==t&&length(h)==64&&h~/^[0-9a-f]+$/){if(f!=""&&f!=h){c=1;exit 0}f=h}}END{if(!c&&f!="")print f}' "$T/SHA256SUMS" || true); ` +
		`[ -n "$E" ] || continue; ` +
		`if [ "$H" = sha256sum ]; then S=$(sha256sum "$T/$F" | awk '{print tolower($1)}'); ` +
		`else S=$(shasum -a 256 "$T/$F" | awk '{print tolower($1)}'); fi; ` +
		`[ -n "$S" ] && [ "$S" = "$E" ] || continue; OK=1; break; done; ` +
		`[ "$OK" = 1 ] || exit 1; ` +
		sdExpr + `; D="$SD/runtime/$V"; B="$D/inferyardd"; mkdir -p "$D"; ` +
		`TB="$D/.inferyardd.tmp.$$"; cp "$T/$F" "$TB"; chmod 0700 "$TB"; mv -f "$TB" "$B"; TB=""; ` +
		`(mkdir -p "$HOME/.local/bin" && ln -sf "$B" "$HOME/.local/bin/inferyardd") 2>/dev/null || true; ` +
		`rm -rf "$T"` + connectTail + `)`
}

// ManualUpgradeCommandWindows renders a single-line PowerShell command that downloads,
// SHA-256 verifies, and stages inferyardd.exe (and optionally refreshes autostart or starts node connect).
func ManualUpgradeCommandWindows(version, stateDir string, startConnect bool) string {
	dir := cleanManualStateDir(stateDir)
	sdExpr := `$SD=if ($env:INFERYARD_NODE_STATE_DIR) { $env:INFERYARD_NODE_STATE_DIR } else { Join-Path $HOME '.inferyard\node' }`
	if dir != "" {
		sdExpr = "$SD=" + powerShellQuote(dir)
	}
	connectTail := ""
	if startConnect {
		connectCmd := `& $B node connect`
		if dir != "" {
			connectCmd += ` --state-dir $SD`
		}
		connectTail = `; $M=Join-Path $SD 'autostart.json'; ` +
			`if ((Test-Path -LiteralPath $M -PathType Leaf) -and -not ((Get-Item -LiteralPath $M).Attributes -band [System.IO.FileAttributes]::ReparsePoint)) { ` +
			`& $B node autostart install --state-dir $SD } else { ` + connectCmd + ` }`
	}
	return `& { $ErrorActionPreference='Stop'; ` +
		`try { [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12 } catch {}; ` +
		`$A=''; try { $A=[string][System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture } catch {}; ` +
		`if (-not $A) { $A=if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE } }; ` +
		`if ($A -notin @('X64','AMD64')) { throw "Unsupported Windows architecture: $A" }; ` +
		manualWindowsVersionAndAsset(version) + `; ` +
		`$T=Join-Path ([System.IO.Path]::GetTempPath()) ('inferyard-upgrade-'+[System.Guid]::NewGuid().ToString('N')); ` +
		`$SB=$null; New-Item -ItemType Directory -Path $T -Force | Out-Null; ` +
		`try { $TS=Join-Path $T 'SHA256SUMS'; $TB=Join-Path $T $F; $P=@{UseBasicParsing=$true}; ` +
		`if ($env:HTTPS_PROXY) { $P.Proxy=$env:HTTPS_PROXY }; ` +
		`$Ok=$false; $Le=$null; foreach ($U in $Us) { try { ` +
		`if (Test-Path -LiteralPath $TS) { Remove-Item -LiteralPath $TS -Force -ErrorAction SilentlyContinue }; ` +
		`if (Test-Path -LiteralPath $TB) { Remove-Item -LiteralPath $TB -Force -ErrorAction SilentlyContinue }; ` +
		`Invoke-WebRequest @P -Uri "$U/SHA256SUMS" -OutFile $TS; Invoke-WebRequest @P -Uri "$U/$F" -OutFile $TB; ` +
		`$E=$null; foreach ($L in @(Get-Content -LiteralPath $TS)) { ` +
		`if ($null -ne $L -and $L.Trim() -match '^([0-9a-fA-F]{64})\s+\*?(?:\./)?(.+)$' -and $Matches[2].Trim() -eq $F) { ` +
		`$H=$Matches[1].ToLowerInvariant(); if ($E -and $E -ne $H) { throw "Conflicting SHA-256 entries for $F in SHA256SUMS" }; $E=$H } }; ` +
		`if (-not $E) { throw "Missing SHA-256 entry for $F in SHA256SUMS" }; ` +
		`if ((Get-FileHash -Algorithm SHA256 -Path $TB).Hash.ToLowerInvariant() -ne $E) { throw "SHA-256 checksum mismatch for $F" }; ` +
		`$Ok=$true; break } catch { $Le=$_.Exception.Message } }; ` +
		`if (-not $Ok) { if ($Le) { throw $Le } else { throw "Failed to download and verify $F" } }; ` +
		sdExpr + `; $D=Join-Path (Join-Path $SD 'runtime') $V; New-Item -ItemType Directory -Path $D -Force | Out-Null; ` +
		`$B=Join-Path $D 'inferyardd.exe'; $SB=Join-Path $D ('.inferyardd.tmp.'+$PID+'.exe'); ` +
		`Copy-Item -LiteralPath $TB -Destination $SB -Force; Move-Item -LiteralPath $SB -Destination $B -Force; $SB=$null; ` +
		`try { if ($env:LOCALAPPDATA) { $LD=Join-Path (Join-Path $env:LOCALAPPDATA 'inferyard') 'bin'; ` +
		`New-Item -ItemType Directory -Path $LD -Force | Out-Null; Copy-Item -LiteralPath $B -Destination (Join-Path $LD 'inferyardd.exe') -Force } } catch {} ` +
		`} finally { if ($SB -and (Test-Path -LiteralPath $SB)) { Remove-Item -LiteralPath $SB -Force -ErrorAction SilentlyContinue }; ` +
		`Remove-Item -LiteralPath $T -Recurse -Force -ErrorAction SilentlyContinue }` +
		connectTail + ` }`
}
