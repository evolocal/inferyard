#!/bin/sh
set -eu


DEFAULT_REPO="evolocal/inferyard"
DEFAULT_UPDATE_BASE="https://updates.evolocal.ai"
DEFAULT_GITHUB_BASE="https://github.com"
DEFAULT_CURL_CONNECT_TIMEOUT="15"
DEFAULT_CURL_MAX_TIME="300"
TMP_DIR=""
TMP_BIN=""
TMP_LINK_DIR=""
LAST_DL_ERR=""
LAST_DL_KIND=""

usage() {
  cat <<'EOF'
Install the standalone pure-Go InferYard CLI (inferyard).

Usage:
  install.sh [options]
  curl -fsSL https://updates.evolocal.ai/install.sh | sh
  curl -fsSL https://updates.evolocal.ai/install.sh | sh -s -- --version <X.Y.Z>

Options:
  --version <X.Y.Z>      Install a specific release version (leading 'v' optional).
                         Defaults to the latest release.
  --dir <path>           Target binary directory (default: $HOME/.local/bin).
  --repo <owner/repo>    GitHub repository (default: evolocal/inferyard).
  --download-base <url>  Base URL hosting SHA256SUMS and release binaries
                         (for mirrors or local testing).
  --link-studio          Symlink inferyard to the detected InferYard Studio CLI
                         instead of downloading a standalone binary.
  --force-standalone     Install a standalone binary even if InferYard Studio is detected.
  --studio-cli <path>    Explicit path to InferYard Studio's bundled CLI binary.
  -h, --help             Show this help message and exit.

Environment variables:
  INFERYARD_VERSION               Same as --version
  INFERYARD_INSTALL_DIR           Same as --dir
  INFERYARD_REPO                  Same as --repo
  INFERYARD_DOWNLOAD_BASE         Same as --download-base
  INFERYARD_STUDIO_CLI            Same as --studio-cli
  INFERYARD_IGNORE_SYSTEM_STUDIO  Set to 1 to skip macOS Applications Studio detection
  INFERYARD_CURL_CONNECT_TIMEOUT  Override curl connect timeout in seconds (default: 15)
  INFERYARD_CURL_MAX_TIME         Override curl max transfer time in seconds (default: 300)
EOF
}

die() { printf 'Error: %s\n' "$*" >&2; exit 1; }

cleanup() {
  if [ -n "${TMP_BIN:-}" ]; then rm -f -- "$TMP_BIN" 2>/dev/null || true; TMP_BIN=""; fi
  if [ -n "${TMP_LINK_DIR:-}" ]; then rm -rf -- "$TMP_LINK_DIR" 2>/dev/null || true; TMP_LINK_DIR=""; fi
  if [ -n "${TMP_DIR:-}" ]; then rm -rf -- "$TMP_DIR" 2>/dev/null || true; TMP_DIR=""; fi
}

trap cleanup EXIT
trap 'cleanup; exit 129' HUP
trap 'cleanup; exit 130' INT
trap 'cleanup; exit 143' TERM

validate_semver() {
  case "$1" in
    ""|*[!0-9.]*|.*|*.|*..*|*.*.*.*) return 1 ;;
    *.*.*) return 0 ;;
    *) return 1 ;;
  esac
}

validate_repo() {
  case "$1" in
    ""|*[!A-Za-z0-9_./-]*|/*|*/|*//*|*..*|./*|*/.|*/*/*) return 1 ;;
    */*) return 0 ;;
    *) return 1 ;;
  esac
}

validate_url() {
  URL_TO_CHECK="$1" awk 'BEGIN {
    u = ENVIRON["URL_TO_CHECK"]
    if (u ~ /[ \t\r\n\f\v\001-\037\177]/) exit 1
    if (u ~ /^https:\/\/[^\/?#]+/) exit 0
    if (u ~ /^http:\/\/(127\.0\.0\.1|localhost|\[::1\])(:[0-9]+)?(\/.*)?$/) exit 0
    exit 1
  }'
}

validate_dir() {
  DIR_TO_CHECK="$1" awk 'BEGIN { d = ENVIRON["DIR_TO_CHECK"]; exit (d == "" || d ~ /[\001-\037\177]/) }'
}

detect_platform() {
  RAW_OS=$(uname -s)
  case "$RAW_OS" in
    Darwin) OS="darwin" ;;
    Linux) OS="linux" ;;
    *) die "Unsupported OS: $RAW_OS (supported: macOS, Linux)" ;;
  esac
  RAW_ARCH=$(uname -m)
  case "$RAW_ARCH" in
    arm64|aarch64) ARCH="arm64" ;;
    x86_64|amd64) ARCH="amd64" ;;
    *) die "Unsupported architecture: $RAW_ARCH (supported: arm64, amd64)" ;;
  esac
}

resolve_link_target() {
  _p="$1"; _hops=0
  while [ -L "$_p" ] && [ "$_hops" -lt 16 ]; do
    _dir=$(cd "$(dirname "$_p")" 2>/dev/null && pwd -P) || return 1
    _target=$(readlink "$_p") || return 1
    case "$_target" in /*) _p="$_target" ;; *) _p="${_dir}/${_target}" ;; esac
    _hops=$((_hops + 1))
  done
  [ ! -L "$_p" ] && [ -f "$_p" ] || return 1
  _dir=$(cd "$(dirname "$_p")" 2>/dev/null && pwd -P) || return 1
  if [ "$_dir" = "/" ]; then printf '/%s\n' "$(basename "$_p")"; else printf '%s/%s\n' "$_dir" "$(basename "$_p")"; fi
}

is_studio_cli_path() {
  _cand="$1"
  [ -f "$_cand" ] && [ -x "$_cand" ] || return 1
  case "$_cand" in *"/InferYard Studio.app/Contents/MacOS/"*|*"/InferYard Studio.app/Contents/Resources/bin/"*) return 0 ;; esac
  _dir=$(dirname "$_cand")
  [ -f "${_dir}/inferyard-studio" ] && [ -x "${_dir}/inferyard-studio" ]
}

detect_studio_cli() {
  _target_bin="$1"; _override="$2"; _override_from_flag="$3"
  DETECTED_STUDIO_CLI=""
  if [ -n "$_override" ]; then
    if [ -f "$_override" ] && [ -x "$_override" ]; then
      _resolved=$(resolve_link_target "$_override" 2>/dev/null || true)
      if [ -n "$_resolved" ] && [ -f "$_resolved" ] && [ -x "$_resolved" ]; then
        DETECTED_STUDIO_CLI="$_resolved"
        return 0
      fi
    fi
    if [ "$_override_from_flag" = "1" ]; then die "Specified Studio CLI is missing or not executable: $_override"; fi
  fi
  if [ "$OS" = "darwin" ] && [ "${INFERYARD_IGNORE_SYSTEM_STUDIO:-0}" != "1" ]; then
    for _base in "/Applications" "${HOME:+${HOME}/Applications}"; do
      [ -n "$_base" ] || continue
      for _rel in "Contents/MacOS/inferyard" "Contents/Resources/bin/inferyard"; do
        _cand="${_base}/InferYard Studio.app/${_rel}"
        if [ -f "$_cand" ] && [ -x "$_cand" ]; then
          DETECTED_STUDIO_CLI=$(resolve_link_target "$_cand" 2>/dev/null || printf '%s\n' "$_cand")
          return 0
        fi
      done
    done
  fi
  if [ -f "$_target_bin" ]; then
    _resolved=$(resolve_link_target "$_target_bin" 2>/dev/null || true)
    if [ -n "$_resolved" ] && is_studio_cli_path "$_resolved"; then
      DETECTED_STUDIO_CLI="$_resolved"
    fi
  fi
  return 0
}

resolve_timeout_seconds() {
  _val="$1"; _def="$2"
  case "$_val" in
    ""|*[!0-9]*|0) printf '%s\n' "$_def" ;;
    *) printf '%s\n' "$_val" ;;
  esac
}

check_install_dir_writable() {
  _dir="$1"
  _probe="$_dir"
  case "$_probe" in -*) _probe="./$_probe" ;; esac
  if [ -e "$_probe" ] && [ ! -d "$_probe" ]; then
    die "Install directory path exists and is not a directory: $_dir"
  fi
  if [ -L "$_probe" ] && [ ! -e "$_probe" ]; then
    die "Install directory path is a dangling symlink: $_dir"
  fi
  while [ ! -e "$_probe" ]; do
    _parent=$(dirname -- "$_probe")
    if [ "$_parent" = "$_probe" ]; then
      break
    fi
    _probe="$_parent"
  done
  if [ ! -d "$_probe" ] || [ ! -w "$_probe" ]; then
    printf 'Error: Install directory is not writable: %s\n' "$_dir" >&2
    if [ "$_probe" != "$_dir" ] && [ "$_probe" != "./$_dir" ]; then
      printf '  Parent directory is not writable: %s\n' "$_probe" >&2
    fi
    printf 'Choose one of:\n' >&2
    printf '  1. Install to a user-writable directory: --dir "%s/.local/bin"\n' "${HOME:-\$HOME}" >&2
    printf '  2. Re-run with elevated privileges (e.g. sudo) if installing to a system directory\n' >&2
    exit 1
  fi
}

print_path_hint() {
  _dir="$1"
  case ":${PATH:-}:" in
    *":${_dir}:"*|*":${_dir}/:"*) return 0 ;;
  esac
  _shell_name=$(basename -- "${SHELL:-sh}" 2>/dev/null || printf 'sh')
  printf '\nAdd %s to your PATH to run inferyard directly:\n' "$_dir"
  case "$_shell_name" in
    fish)
      case "$_dir" in
        *[[:space:]]*) printf '  fish_add_path "%s"\n' "$_dir" ;;
        *) printf '  fish_add_path %s\n' "$_dir" ;;
      esac
      ;;
    zsh)
      printf '  export PATH="%s:$PATH"\n' "$_dir"
      printf 'To make it persistent in zsh (~/.zshrc):\n'
      printf '  echo '\''export PATH="%s:$PATH"'\'' >> ~/.zshrc\n' "$_dir"
      ;;
    bash)
      printf '  export PATH="%s:$PATH"\n' "$_dir"
      if [ "${OS:-}" = "darwin" ]; then
        printf 'To make it persistent in bash (~/.bash_profile or ~/.bashrc):\n'
        printf '  echo '\''export PATH="%s:$PATH"'\'' >> ~/.bash_profile\n' "$_dir"
      else
        printf 'To make it persistent in bash (~/.bashrc or ~/.bash_profile):\n'
        printf '  echo '\''export PATH="%s:$PATH"'\'' >> ~/.bashrc\n' "$_dir"
      fi
      ;;
    *)
      printf '  export PATH="%s:$PATH"\n' "$_dir"
      printf 'To make it persistent, add the line above to your shell profile (~/.profile, ~/.bashrc, or ~/.zshrc).\n'
      ;;
  esac
}

curl_download() {
  _url="$1"; _dest="$2"; _quiet="${3:-0}"
  _ct=$(resolve_timeout_seconds "${INFERYARD_CURL_CONNECT_TIMEOUT:-}" "$DEFAULT_CURL_CONNECT_TIMEOUT")
  _mt=$(resolve_timeout_seconds "${INFERYARD_CURL_MAX_TIME:-}" "$DEFAULT_CURL_MAX_TIME")
  set -- --fail --silent --location --connect-timeout "$_ct" --max-time "$_mt"
  [ "$_quiet" = "1" ] || set -- "$@" --show-error
  case "$_url" in
    https://*) set -- "$@" --proto '=https' --proto-redir '=https' --tlsv1.2 ;;
    http://*)  set -- "$@" --proto '=http,https' --proto-redir '=http,https' ;;
    *) [ "$_quiet" = "1" ] && return 1; die "Unsupported URL scheme: $_url" ;;
  esac
  if [ "$_quiet" = "1" ]; then
    curl "$@" --output "$_dest" "$_url" 2>/dev/null
  else
    curl "$@" --output "$_dest" "$_url"
  fi
}

curl_effective_url() {
  _url="$1"
  _ct=$(resolve_timeout_seconds "${INFERYARD_CURL_CONNECT_TIMEOUT:-}" "$DEFAULT_CURL_CONNECT_TIMEOUT")
  _mt=$(resolve_timeout_seconds "${INFERYARD_CURL_MAX_TIME:-}" "$DEFAULT_CURL_MAX_TIME")
  case "$_url" in
    https://*) curl --fail --silent --show-error --location --connect-timeout "$_ct" --max-time "$_mt" --proto '=https' --proto-redir '=https' --tlsv1.2 -o /dev/null -w '%{url_effective}' "$_url" ;;
    http://*)  curl --fail --silent --show-error --location --connect-timeout "$_ct" --max-time "$_mt" --proto '=http,https' --proto-redir '=http,https' -o /dev/null -w '%{url_effective}' "$_url" ;;
    *) return 1 ;;
  esac
}

extract_manifest_tag_name() {
  if command -v jq >/dev/null 2>&1; then
    jq -er 'select(type=="object" and .draft!=true and .prerelease!=true) | .tag_name | strings | select(length>0)' "$1" 2>/dev/null
  elif command -v python3 >/dev/null 2>&1; then
    python3 -c 'import json,sys
d=json.load(open(sys.argv[1],encoding="utf-8"))
t=d.get("tag_name") if isinstance(d,dict) and d.get("draft") is not True and d.get("prerelease") is not True else None
sys.exit(1) if not isinstance(t,str) or not t else print(t)' "$1" 2>/dev/null
  else
    awk '
      { s = s $0 "\n" }
      END {
        d = 0; a = 0; expc = "obj"; k = ""; tag = ""; bad = 0
        while (length(s) > 0) {
          if (match(s, /^[ \t\r\n]+/)) { s = substr(s, RLENGTH + 1); continue }
          c = substr(s, 1, 1)
          if (c == "\"") {
            if (!match(s, /^"([^"\\]|\\.)*"/)) exit 1
            v = substr(s, 2, RLENGTH - 2); s = substr(s, RLENGTH + 1)
            if (d == 1 && a == 0) {
              if (expc == "k") { k = v; expc = ":" }
              else if (expc == "v") { if (k == "tag_name") tag = v; expc = "," }
            }
          } else if (index("{}[]:,", c)) {
            s = substr(s, 2)
            if (expc == "obj") { if (c != "{") exit 1; d = 1; expc = "k"; continue }
            if (d == 0) exit 1
            if (c == "{" || c == "[") { if (d == 1 && a == 0 && expc == "v") expc = ","; if (c == "{") d++; else a++ }
            else if (c == "}") { if (--d < 0) exit 1 }
            else if (c == "]") { if (--a < 0) exit 1 }
            else if (d == 1 && a == 0 && c == ":" && expc == ":") expc = "v"
            else if (d == 1 && a == 0 && c == "," && expc == ",") { expc = "k"; k = "" }
          } else if (match(s, /^[A-Za-z0-9_.+-]+/)) {
            v = substr(s, 1, RLENGTH); s = substr(s, RLENGTH + 1)
            if (d == 1 && a == 0 && expc == "v") {
              if ((k == "draft" || k == "prerelease") && v == "true") bad = 1
              expc = ","
            }
          } else exit 1
        }
        if (expc == "obj" || d != 0 || a != 0 || bad || tag == "") exit 1
        print tag
      }
    ' "$1"
  fi
}

resolve_latest_version_from_manifest() {
  _manifest_file="${TMP_DIR}/latest.json"
  rm -f "$_manifest_file" 2>/dev/null || true
  curl_download "$1" "$_manifest_file" "1" || return 1
  _tag=$(extract_manifest_tag_name "$_manifest_file") || return 1
  case "$_tag" in v*) _resolved="${_tag#v}" ;; *) return 1 ;; esac
  validate_semver "$_resolved" || return 1
  VER="$_resolved"
}

resolve_latest_version_from_github() {
  _latest_endpoint="${GITHUB_BASE}/${1}/releases/latest"
  _effective_url=$(curl_effective_url "$_latest_endpoint") || die "Failed to resolve latest InferYard release from $_latest_endpoint"
  case "$_effective_url" in */tag/v*) _resolved=${_effective_url##*/tag/v} ;; *) die "Failed to resolve latest InferYard release tag from $_effective_url" ;; esac
  _resolved=${_resolved%%[/?#]*}
  validate_semver "$_resolved" || die "Invalid resolved InferYard release version: $_resolved"
  VER="$_resolved"
}

extract_expected_sha() {
  TARGET_ASSET="$1" awk '
    BEGIN { target = ENVIRON["TARGET_ASSET"]; found = ""; conflict = 0 }
    {
      sub(/\r$/, "", $0)
      if (NF != 2) next
      hash = tolower($1); name = $2
      sub(/^\*/, "", name); sub(/^\.\//, "", name)
      if (name == target && length(hash) == 64 && hash ~ /^[0-9a-f]+$/) {
        if (found == "") found = hash
        else if (found != hash) { conflict = 1; exit 2 }
      }
    }
    END { if (conflict) exit 2; if (found == "") exit 1; print found }
  ' "$2"
}

compute_sha256() {
  if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1" | awk '{print tolower($1)}'
  elif command -v shasum >/dev/null 2>&1; then shasum -a 256 "$1" | awk '{print tolower($1)}'
  else die "Neither sha256sum nor shasum is available to verify SHA-256 checksums"
  fi
}

download_and_verify_from_base() {
  _base_url="$1"; _asset="$2"; _sums_file="$3"; _asset_file="$4"; _quiet="$5"
  rm -f -- "$_sums_file" "$_asset_file" 2>/dev/null || true
  LAST_DL_KIND="unavailable"
  if ! curl_download "${_base_url}/SHA256SUMS" "$_sums_file" "$_quiet"; then
    LAST_DL_ERR="Failed to download SHA256SUMS from ${_base_url}"; return 1
  fi
  _sha_rc=0
  EXPECTED_SHA=$(extract_expected_sha "$_asset" "$_sums_file") || _sha_rc=$?
  if [ "$_sha_rc" -eq 2 ]; then
    LAST_DL_KIND="checksum_mismatch"; LAST_DL_ERR="Conflicting SHA-256 entries for ${_asset} in SHA256SUMS"; return 1
  fi
  if [ "$_sha_rc" -ne 0 ] || [ -z "$EXPECTED_SHA" ]; then
    LAST_DL_ERR="Missing SHA-256 entry for ${_asset} in SHA256SUMS"; return 1
  fi
  if ! curl_download "${_base_url}/${_asset}" "$_asset_file" "$_quiet"; then
    LAST_DL_ERR="Failed to download ${_asset} from ${_base_url}"; return 1
  fi
  ACTUAL_SHA=$(compute_sha256 "$_asset_file") || { LAST_DL_ERR="Failed to compute SHA-256 checksum for ${_asset}"; return 1; }
  if [ -z "$ACTUAL_SHA" ] || [ "$ACTUAL_SHA" != "$EXPECTED_SHA" ]; then
    LAST_DL_KIND="checksum_mismatch"
    LAST_DL_ERR="SHA-256 checksum mismatch for ${_asset} (expected ${EXPECTED_SHA}, got ${ACTUAL_SHA:-empty})"
    return 1
  fi
}

main() {
  VERSION="${INFERYARD_VERSION:-}"
  INSTALL_DIR="${INFERYARD_INSTALL_DIR:-}"
  REPO="${INFERYARD_REPO:-$DEFAULT_REPO}"
  DOWNLOAD_BASE="${INFERYARD_DOWNLOAD_BASE:-}"
  UPDATE_BASE="${INFERYARD_UPDATE_BASE:-$DEFAULT_UPDATE_BASE}"
  GITHUB_BASE="${INFERYARD_GITHUB_BASE:-$DEFAULT_GITHUB_BASE}"
  STUDIO_CLI_OVERRIDE="${INFERYARD_STUDIO_CLI:-}"
  STUDIO_CLI_FLAG_SET=0; LINK_STUDIO=0; FORCE_STANDALONE=0

  while [ "$#" -gt 0 ]; do
    case "$1" in
      -h|--help) usage; exit 0 ;;
      --version) [ "$#" -ge 2 ] || die "--version requires a value"; VERSION="$2"; shift 2 ;;
      --version=*) VERSION="${1#--version=}"; shift ;;
      --dir) [ "$#" -ge 2 ] || die "--dir requires a value"; INSTALL_DIR="$2"; shift 2 ;;
      --dir=*) INSTALL_DIR="${1#--dir=}"; shift ;;
      --repo) [ "$#" -ge 2 ] || die "--repo requires a value"; REPO="$2"; shift 2 ;;
      --repo=*) REPO="${1#--repo=}"; shift ;;
      --download-base) [ "$#" -ge 2 ] || die "--download-base requires a value"; DOWNLOAD_BASE="$2"; shift 2 ;;
      --download-base=*) DOWNLOAD_BASE="${1#--download-base=}"; shift ;;
      --studio-cli) [ "$#" -ge 2 ] || die "--studio-cli requires a value"; STUDIO_CLI_OVERRIDE="$2"; STUDIO_CLI_FLAG_SET=1; shift 2 ;;
      --studio-cli=*) STUDIO_CLI_OVERRIDE="${1#--studio-cli=}"; STUDIO_CLI_FLAG_SET=1; shift ;;
      --link-studio) LINK_STUDIO=1; shift ;;
      --force-standalone) FORCE_STANDALONE=1; shift ;;
      --) shift; [ "$#" -eq 0 ] || die "Unexpected positional argument: $1" ;;
      *) die "Unknown option: $1 (run with --help for usage)" ;;
    esac
  done

  if [ "$LINK_STUDIO" = "1" ] && [ "$FORCE_STANDALONE" = "1" ]; then die "--link-studio and --force-standalone are mutually exclusive"; fi
  if [ -z "$INSTALL_DIR" ]; then
    [ -n "${HOME:-}" ] || die "HOME is not set; pass --dir <path>"
    INSTALL_DIR="${HOME}/.local/bin"
  fi
  validate_dir "$INSTALL_DIR" || die "Invalid install directory: $INSTALL_DIR"
  [ -z "$STUDIO_CLI_OVERRIDE" ] || validate_dir "$STUDIO_CLI_OVERRIDE" || die "Invalid Studio CLI path: $STUDIO_CLI_OVERRIDE"
  validate_repo "$REPO" || die "Invalid repository name: $REPO (expected owner/repo)"
  [ -z "$DOWNLOAD_BASE" ] || validate_url "$DOWNLOAD_BASE" || die "Invalid download base URL: $DOWNLOAD_BASE"
  validate_url "$UPDATE_BASE" || die "Invalid update base URL: $UPDATE_BASE"
  validate_url "$GITHUB_BASE" || die "Invalid GitHub base URL: $GITHUB_BASE"
  UPDATE_BASE="${UPDATE_BASE%/}"; GITHUB_BASE="${GITHUB_BASE%/}"
  if [ -n "$VERSION" ]; then
    VER="${VERSION#v}"
    validate_semver "$VER" || die "Invalid version: $VERSION (expected strict X.Y.Z)"
  fi

  detect_platform
  TARGET_DIR="${INSTALL_DIR%/}"; [ -n "$TARGET_DIR" ] || TARGET_DIR="/"
  TARGET_BIN="${TARGET_DIR}/inferyard"

  if [ "$FORCE_STANDALONE" != "1" ]; then
    detect_studio_cli "$TARGET_BIN" "$STUDIO_CLI_OVERRIDE" "$STUDIO_CLI_FLAG_SET"
    if [ "$LINK_STUDIO" = "1" ]; then
      [ -n "$DETECTED_STUDIO_CLI" ] || die "InferYard Studio CLI not found; install InferYard Studio or pass --studio-cli <path>"
      mkdir -p -- "$INSTALL_DIR"
      if [ -d "$TARGET_BIN" ]; then die "Install destination is an existing directory: $TARGET_BIN"; fi
      TARGET_DIR_PHYS=$(cd -- "$TARGET_DIR" 2>/dev/null && pwd -P) || TARGET_DIR_PHYS="$TARGET_DIR"
      TARGET_BIN_PHYS=$([ "$TARGET_DIR_PHYS" = "/" ] && printf '/inferyard' || printf '%s/inferyard' "$TARGET_DIR_PHYS")
      if [ "$DETECTED_STUDIO_CLI" = "$TARGET_BIN_PHYS" ] || { [ ! -L "$TARGET_BIN" ] && [ -f "$TARGET_BIN" ] && [ "$DETECTED_STUDIO_CLI" -ef "$TARGET_BIN" ] 2>/dev/null; }; then
        printf 'inferyard is already installed at %s (bundled with InferYard Studio)\n' "$TARGET_BIN"
        print_path_hint "$TARGET_DIR"; exit 0
      fi
      _mktemp_dir="$TARGET_DIR"; case "$_mktemp_dir" in -*) _mktemp_dir="./$_mktemp_dir" ;; esac
      TMP_LINK_DIR=$(mktemp -d -- "${_mktemp_dir}/.inferyard.link.XXXXXX")
      ln -s -- "$DETECTED_STUDIO_CLI" "${TMP_LINK_DIR}/inferyard"
      mv -f -- "${TMP_LINK_DIR}/inferyard" "$TARGET_BIN"
      rmdir -- "$TMP_LINK_DIR"; TMP_LINK_DIR=""
      printf 'Linked inferyard -> %s at %s\n' "$DETECTED_STUDIO_CLI" "$TARGET_BIN"
      print_path_hint "$TARGET_DIR"; exit 0
    fi
    if [ -n "$DETECTED_STUDIO_CLI" ]; then
      printf 'Error: InferYard Studio already includes the inferyard CLI at:\n  %s\n\n' "$DETECTED_STUDIO_CLI" >&2
      printf 'Refusing to install a duplicate standalone binary to avoid PATH conflicts.\nChoose one of:\n' >&2
      printf '  1. Enable CLI integration in InferYard Studio (Settings -> Desktop & Background -> Command-Line Tool)\n' >&2
      printf '  2. Re-run with --link-studio to symlink %s to Studio\n' "$TARGET_BIN" >&2
      printf '  3. Re-run with --force-standalone to install a separate standalone binary\n' >&2
      exit 1
    fi
  fi

  command -v curl >/dev/null 2>&1 || die "curl is required to install inferyard"
  command -v sha256sum >/dev/null 2>&1 || command -v shasum >/dev/null 2>&1 || die "Neither sha256sum nor shasum is available to verify SHA-256 checksums"
  check_install_dir_writable "$TARGET_DIR"
  if [ -d "$TARGET_BIN" ]; then die "Install destination is an existing directory: $TARGET_BIN"; fi
  TMP_DIR=$(mktemp -d)

  if [ -z "$VERSION" ]; then
    if [ "$REPO" = "$DEFAULT_REPO" ] && [ -z "$DOWNLOAD_BASE" ]; then
      resolve_latest_version_from_manifest "${UPDATE_BASE}/latest.json" || resolve_latest_version_from_github "$REPO"
    else
      resolve_latest_version_from_github "$REPO"
    fi
  fi

  ASSET="inferyard-v${VER}-${OS}-${ARCH}"
  FALLBACK_BASE=""
  if [ -n "$DOWNLOAD_BASE" ]; then
    PRIMARY_BASE="${DOWNLOAD_BASE%/}"
  elif [ "$REPO" = "$DEFAULT_REPO" ]; then
    PRIMARY_BASE="${UPDATE_BASE}/releases/v${VER}"
    FALLBACK_BASE="${GITHUB_BASE}/${REPO}/releases/download/v${VER}"
    if [ "$FALLBACK_BASE" = "$PRIMARY_BASE" ]; then FALLBACK_BASE=""; fi
  else
    PRIMARY_BASE="${GITHUB_BASE}/${REPO}/releases/download/v${VER}"
  fi

  SUMS_FILE="${TMP_DIR}/SHA256SUMS"; ASSET_FILE="${TMP_DIR}/${ASSET}"
  printf 'Downloading inferyard v%s (%s-%s)...\n' "$VER" "$OS" "$ARCH"
  if [ -n "$FALLBACK_BASE" ]; then
    if ! download_and_verify_from_base "$PRIMARY_BASE" "$ASSET" "$SUMS_FILE" "$ASSET_FILE" "1"; then
      if [ "$LAST_DL_KIND" = "checksum_mismatch" ]; then
        printf 'Warning: %s from primary download mirror; falling back to GitHub Releases...\n' "$LAST_DL_ERR" >&2
      else
        printf 'Primary download mirror unavailable; falling back to GitHub Releases...\n' >&2
      fi
      download_and_verify_from_base "$FALLBACK_BASE" "$ASSET" "$SUMS_FILE" "$ASSET_FILE" "0" || die "$LAST_DL_ERR"
    fi
  else
    download_and_verify_from_base "$PRIMARY_BASE" "$ASSET" "$SUMS_FILE" "$ASSET_FILE" "0" || die "$LAST_DL_ERR"
  fi

  mkdir -p -- "$INSTALL_DIR"
  if [ -d "$TARGET_BIN" ]; then die "Install destination is an existing directory: $TARGET_BIN"; fi
  _mktemp_dir="$TARGET_DIR"; case "$_mktemp_dir" in -*) _mktemp_dir="./$_mktemp_dir" ;; esac
  TMP_BIN=$(mktemp -- "${_mktemp_dir}/.inferyard.tmp.XXXXXX")
  cp -- "$ASSET_FILE" "$TMP_BIN"
  chmod -- 0755 "$TMP_BIN"
  mv -f -- "$TMP_BIN" "$TARGET_BIN"
  TMP_BIN=""
  cleanup
  printf 'Installed inferyard v%s to %s\n' "$VER" "$TARGET_BIN"
  print_path_hint "$TARGET_DIR"
}

main "$@"
