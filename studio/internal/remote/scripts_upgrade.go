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
			`V=%s; F="inferyardd-v%s-${O}-${A}"; U=%s`,
			shellQuote(ver), ver, shellQuote(inferyardReleaseDownloadBase+ver),
		)
	}
	return fmt.Sprintf(
		`LU=$(curl -fsSL -o /dev/null -w '%%{url_effective}' %s); `+
			`case "$LU" in */tag/v*) V=${LU##*/tag/v}; V=${V%%%%[/?#]*} ;; *) exit 1 ;; esac; `+
			`printf '%%s\n' "$V" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+$' || exit 1; `+
			`F="inferyardd-v${V}-${O}-${A}"; U="%s${V}"`,
		shellQuote(inferyardReleaseLatestURL), inferyardReleaseDownloadBase,
	)
}

func manualWindowsVersionAndAsset(version string) string {
	if ver, ok := strictSemver(version); ok {
		return fmt.Sprintf(
			`$V=%s; $F=%s; $U=%s`,
			powerShellQuote(ver),
			powerShellQuote("inferyardd-v"+ver+"-windows-amd64.exe"),
			powerShellQuote(inferyardReleaseDownloadBase+ver),
		)
	}
	return fmt.Sprintf(
		`$Rq=[System.Net.HttpWebRequest][System.Net.WebRequest]::Create(%s); `+
			`$Rq.AllowAutoRedirect=$true; $Rq.MaximumAutomaticRedirections=5; $Rq.UserAgent='inferyard-installer'; `+
			`if ($env:HTTPS_PROXY) { $Rq.Proxy=New-Object System.Net.WebProxy($env:HTTPS_PROXY) }; `+
			`$Rs=$Rq.GetResponse(); try { $LU=$Rs.ResponseUri.AbsoluteUri } finally { $Rs.Close() }; `+
			`if (-not ($LU -match '/tag/v(\d+\.\d+\.\d+)(?:[/?#]|$)')) { throw "Failed to resolve latest InferYard release tag from $LU" }; `+
			`$V=$Matches[1]; $F="inferyardd-v${V}-windows-amd64.exe"; $U="%s${V}"`,
		powerShellQuote(inferyardReleaseLatestURL), inferyardReleaseDownloadBase,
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
		`T=$(mktemp -d); TB=""; trap 'rm -rf "$T" ${TB:+"$TB"}' EXIT HUP INT TERM; ` +
		`curl -fsSL -o "$T/SHA256SUMS" "$U/SHA256SUMS"; curl -fsSL -o "$T/$F" "$U/$F"; ` +
		`E=$(awk -v t="$F" '{sub(/\r$/,"");if(NF!=2)next;h=tolower($1);n=$2;sub(/^\*/,"",n);sub(/^\.\//,"",n);if(n==t&&length(h)==64&&h~/^[0-9a-f]+$/){print h;exit 0}}' "$T/SHA256SUMS"); ` +
		`[ -n "$E" ] || exit 1; ` +
		`if command -v sha256sum >/dev/null 2>&1; then S=$(sha256sum "$T/$F" | awk '{print tolower($1)}'); ` +
		`elif command -v shasum >/dev/null 2>&1; then S=$(shasum -a 256 "$T/$F" | awk '{print tolower($1)}'); ` +
		`else exit 1; fi; ` +
		`[ -n "$S" ] && [ "$S" = "$E" ] || exit 1; ` +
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
		`Invoke-WebRequest @P -Uri "$U/SHA256SUMS" -OutFile $TS; Invoke-WebRequest @P -Uri "$U/$F" -OutFile $TB; ` +
		`$E=$null; foreach ($L in @(Get-Content -LiteralPath $TS)) { ` +
		`if ($null -ne $L -and $L.Trim() -match '^([0-9a-fA-F]{64})\s+\*?(?:\./)?(.+)$' -and $Matches[2].Trim() -eq $F) { $E=$Matches[1].ToLowerInvariant(); break } }; ` +
		`if (-not $E) { throw "Missing SHA-256 entry for $F in SHA256SUMS" }; ` +
		`if ((Get-FileHash -Algorithm SHA256 -Path $TB).Hash.ToLowerInvariant() -ne $E) { throw "SHA-256 checksum mismatch for $F" }; ` +
		sdExpr + `; $D=Join-Path (Join-Path $SD 'runtime') $V; New-Item -ItemType Directory -Path $D -Force | Out-Null; ` +
		`$B=Join-Path $D 'inferyardd.exe'; $SB=Join-Path $D ('.inferyardd.tmp.'+$PID+'.exe'); ` +
		`Copy-Item -LiteralPath $TB -Destination $SB -Force; Move-Item -LiteralPath $SB -Destination $B -Force; $SB=$null; ` +
		`try { if ($env:LOCALAPPDATA) { $LD=Join-Path (Join-Path $env:LOCALAPPDATA 'inferyard') 'bin'; ` +
		`New-Item -ItemType Directory -Path $LD -Force | Out-Null; Copy-Item -LiteralPath $B -Destination (Join-Path $LD 'inferyardd.exe') -Force } } catch {} ` +
		`} finally { if ($SB -and (Test-Path -LiteralPath $SB)) { Remove-Item -LiteralPath $SB -Force -ErrorAction SilentlyContinue }; ` +
		`Remove-Item -LiteralPath $T -Recurse -Force -ErrorAction SilentlyContinue }` +
		connectTail + ` }`
}
