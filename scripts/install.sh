#!/bin/sh
set -eu

# InferYard pure-Go CLI installer for macOS and Linux.
# Downloads the release binary and SHA256SUMS, verifies SHA-256, and installs atomically.

DEFAULT_REPO="evolocal/inferyard"
DEFAULT_UPDATE_BASE="https://updates.evolocal.ai"
DEFAULT_GITHUB_BASE="https://github.com"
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
  curl -fsSL https://updates.evolocal.ai/install.sh | sh -s -- --version 0.0.49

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
EOF
}

die() {
  printf 'Error: %s\n' "$*" >&2
  exit 1
}

cleanup() {
  if [ -n "${TMP_BIN:-}" ]; then
    rm -f -- "$TMP_BIN" 2>/dev/null || true
    TMP_BIN=""
  fi
  if [ -n "${TMP_LINK_DIR:-}" ]; then
    rm -rf -- "$TMP_LINK_DIR" 2>/dev/null || true
    TMP_LINK_DIR=""
  fi
  if [ -n "${TMP_DIR:-}" ]; then
    rm -rf -- "$TMP_DIR" 2>/dev/null || true
    TMP_DIR=""
  fi
}

trap cleanup EXIT
trap 'cleanup; exit 129' HUP
trap 'cleanup; exit 130' INT
trap 'cleanup; exit 143' TERM

validate_semver() {
  case "$1" in
    ""|*[!0-9.]*|.*|*.|*..*) return 1 ;;
    *.*.*.*) return 1 ;;
    *.*.*) return 0 ;;
    *) return 1 ;;
  esac
}

validate_repo() {
  case "$1" in
    ""|*[!A-Za-z0-9_./-]*|/*|*/|*//*|*..*|./*|*/.) return 1 ;;
    */*/*) return 1 ;;
    */*) return 0 ;;
    *) return 1 ;;
  esac
}

validate_url() {
  URL_TO_CHECK="$1" awk '
    BEGIN {
      u = ENVIRON["URL_TO_CHECK"]
      if (u ~ /[ \t\r\n\f\v\001-\037\177]/) exit 1
      if (u ~ /^https:\/\/[^\/?#]+/) exit 0
      if (u ~ /^http:\/\/(127\.0\.0\.1|localhost|\[::1\])(:[0-9]+)?(\/.*)?$/) exit 0
      exit 1
    }
  '
}

validate_dir() {
  DIR_TO_CHECK="$1" awk '
    BEGIN {
      d = ENVIRON["DIR_TO_CHECK"]
      exit (d == "" || d ~ /[\001-\037\177]/)
    }
  '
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
  _p="$1"
  _hops=0
  while [ -L "$_p" ] && [ "$_hops" -lt 16 ]; do
    _dir=$(cd "$(dirname "$_p")" 2>/dev/null && pwd -P) || return 1
    _target=$(readlink "$_p") || return 1
    case "$_target" in
      /*) _p="$_target" ;;
      *) _p="${_dir}/${_target}" ;;
    esac
    _hops=$((_hops + 1))
  done
  [ ! -L "$_p" ] && [ -f "$_p" ] || return 1
  _dir=$(cd "$(dirname "$_p")" 2>/dev/null && pwd -P) || return 1
  if [ "$_dir" = "/" ]; then
    printf '/%s\n' "$(basename "$_p")"
  else
    printf '%s/%s\n' "$_dir" "$(basename "$_p")"
  fi
}

is_studio_cli_path() {
  _cand="$1"
  [ -f "$_cand" ] && [ -x "$_cand" ] || return 1
  case "$_cand" in
    *"/InferYard Studio.app/Contents/MacOS/"*|*"/InferYard Studio.app/Contents/Resources/bin/"*)
      return 0
      ;;
  esac
  _dir=$(dirname "$_cand")
  [ -f "${_dir}/inferyard-studio" ] && [ -x "${_dir}/inferyard-studio" ]
}

detect_studio_cli() {
  _target_bin="$1"
  _override="$2"
  _override_from_flag="$3"

  DETECTED_STUDIO_CLI=""
  if [ -n "$_override" ]; then
    if [ -f "$_override" ] && [ -x "$_override" ]; then
      _resolved=$(resolve_link_target "$_override" 2>/dev/null || true)
      if [ -n "$_resolved" ] && [ -f "$_resolved" ] && [ -x "$_resolved" ]; then
        DETECTED_STUDIO_CLI="$_resolved"
        return 0
      fi
    fi
    if [ "$_override_from_flag" = "1" ]; then
      die "Specified Studio CLI is missing or not executable: $_override"
    fi
  fi

  if [ "$OS" = "darwin" ] && [ "${INFERYARD_IGNORE_SYSTEM_STUDIO:-0}" != "1" ]; then
    for _cand in \
      "/Applications/InferYard Studio.app/Contents/MacOS/inferyard" \
      "/Applications/InferYard Studio.app/Contents/Resources/bin/inferyard"
    do
      if [ -f "$_cand" ] && [ -x "$_cand" ]; then
        DETECTED_STUDIO_CLI=$(resolve_link_target "$_cand" 2>/dev/null || printf '%s\n' "$_cand")
        return 0
      fi
    done
    if [ -n "${HOME:-}" ]; then
      for _cand in \
        "${HOME}/Applications/InferYard Studio.app/Contents/MacOS/inferyard" \
        "${HOME}/Applications/InferYard Studio.app/Contents/Resources/bin/inferyard"
      do
        if [ -f "$_cand" ] && [ -x "$_cand" ]; then
          DETECTED_STUDIO_CLI=$(resolve_link_target "$_cand" 2>/dev/null || printf '%s\n' "$_cand")
          return 0
        fi
      done
    fi
  fi

  # Detect existing live symlink into Studio or co-located regular file beside inferyard-studio.
  if [ -f "$_target_bin" ]; then
    _resolved=$(resolve_link_target "$_target_bin" 2>/dev/null || true)
    if [ -n "$_resolved" ] && is_studio_cli_path "$_resolved"; then
      DETECTED_STUDIO_CLI="$_resolved"
      return 0
    fi
  fi
}

print_path_hint() {
  _dir="$1"
  case ":${PATH:-}:" in
    *":${_dir}:"*|*":${_dir}/:"*) ;;
    *)
      printf '\nAdd %s to your PATH to run inferyard directly:\n' "$_dir"
      printf '  export PATH="%s:$PATH"\n' "$_dir"
      ;;
  esac
}

curl_download() {
  _url="$1"
  _dest="$2"
  _quiet="${3:-0}"
  case "$_url" in
    https://*)
      if [ "$_quiet" = "1" ]; then
        curl --fail --silent --location \
          --proto '=https' --proto-redir '=https' --tlsv1.2 \
          --output "$_dest" "$_url" 2>/dev/null
      else
        curl --fail --silent --show-error --location \
          --proto '=https' --proto-redir '=https' --tlsv1.2 \
          --output "$_dest" "$_url"
      fi
      ;;
    http://*)
      if [ "$_quiet" = "1" ]; then
        curl --fail --silent --location \
          --proto '=http,https' --proto-redir '=http,https' \
          --output "$_dest" "$_url" 2>/dev/null
      else
        curl --fail --silent --show-error --location \
          --proto '=http,https' --proto-redir '=http,https' \
          --output "$_dest" "$_url"
      fi
      ;;
    *)
      if [ "$_quiet" = "1" ]; then
        return 1
      fi
      die "Unsupported URL scheme: $_url"
      ;;
  esac
}

curl_effective_url() {
  _url="$1"
  case "$_url" in
    https://*)
      curl --fail --silent --show-error --location \
        --proto '=https' --proto-redir '=https' --tlsv1.2 \
        -o /dev/null -w '%{url_effective}' "$_url"
      ;;
    http://*)
      curl --fail --silent --show-error --location \
        --proto '=http,https' --proto-redir '=http,https' \
        -o /dev/null -w '%{url_effective}' "$_url"
      ;;
    *)
      return 1
      ;;
  esac
}

extract_manifest_tag_name() {
  _manifest_file="$1"
  awk '
    { s = s $0 "\n" }
    END {
      n = length(s)
      depth = 0
      arr = 0
      in_str = 0
      esc = 0
      started = 0
      expect = ""
      cur_key = ""
      str_buf = ""
      str_role = ""
      tag = ""
      is_draft = 0
      is_pre = 0

      for (i = 1; i <= n; i++) {
        c = substr(s, i, 1)
        if (in_str) {
          if (esc) {
            if (str_role != "") str_buf = str_buf "\\" c
            esc = 0
          } else if (c == "\\") {
            esc = 1
          } else if (c == "\"") {
            in_str = 0
            if (str_role == "key") {
              cur_key = str_buf
              expect = "colon"
            } else if (str_role == "val") {
              if (cur_key == "tag_name") tag = str_buf
              expect = "comma"
            }
            str_role = ""
            str_buf = ""
          } else {
            if (str_role != "") str_buf = str_buf c
          }
          continue
        }

        if (c == " " || c == "\t" || c == "\r" || c == "\n") {
          continue
        }

        if (!started) {
          if (c != "{") exit 1
          started = 1
          depth = 1
          expect = "key"
          continue
        }

        if (depth == 0) {
          exit 1
        }

        if (c == "\"") {
          in_str = 1
          str_buf = ""
          str_role = ""
          if (depth == 1 && arr == 0) {
            if (expect == "key") {
              str_role = "key"
            } else if (expect == "val") {
              str_role = "val"
            }
          }
          continue
        }

        if (c == "{") {
          if (depth == 1 && arr == 0 && expect == "val") {
            expect = "comma"
          }
          depth++
          continue
        }
        if (c == "}") {
          depth--
          if (depth < 0) exit 1
          continue
        }
        if (c == "[") {
          if (depth == 1 && arr == 0 && expect == "val") {
            expect = "comma"
          }
          arr++
          continue
        }
        if (c == "]") {
          arr--
          if (arr < 0) exit 1
          continue
        }

        if (depth == 1 && arr == 0) {
          if (c == ":" && expect == "colon") {
            expect = "val"
          } else if (c == "," && expect == "comma") {
            expect = "key"
            cur_key = ""
          } else if (expect == "val") {
            if (c !~ /[A-Za-z0-9_.+-]/) exit 1
            lit = c
            while (i < n && substr(s, i + 1, 1) ~ /[A-Za-z0-9_.+-]/) {
              i++
              lit = lit substr(s, i, 1)
            }
            if (cur_key == "draft" && lit == "true") is_draft = 1
            if (cur_key == "prerelease" && lit == "true") is_pre = 1
            expect = "comma"
          }
        }
      }

      if (!started || in_str || depth != 0 || arr != 0) exit 1
      if (is_draft || is_pre || tag == "") exit 1
      print tag
    }
  ' "$_manifest_file"
}

resolve_latest_version_from_manifest() {
  _manifest_url="$1"
  _manifest_file="${TMP_DIR}/latest.json"
  rm -f "$_manifest_file" 2>/dev/null || true
  if ! curl_download "$_manifest_url" "$_manifest_file" "1"; then
    return 1
  fi
  _tag=$(extract_manifest_tag_name "$_manifest_file") || return 1
  case "$_tag" in
    v*) _resolved="${_tag#v}" ;;
    *) return 1 ;;
  esac
  if ! validate_semver "$_resolved"; then
    return 1
  fi
  VER="$_resolved"
  return 0
}

resolve_latest_version_from_github() {
  _repo="$1"
  _latest_endpoint="${GITHUB_BASE}/${_repo}/releases/latest"
  _effective_url=$(curl_effective_url "$_latest_endpoint") || die "Failed to resolve latest InferYard release from $_latest_endpoint"
  case "$_effective_url" in
    */tag/v*) _resolved=${_effective_url##*/tag/v} ;;
    *) die "Failed to resolve latest InferYard release tag from $_effective_url" ;;
  esac
  _resolved=${_resolved%%[/?#]*}
  if ! validate_semver "$_resolved"; then
    die "Invalid resolved InferYard release version: $_resolved"
  fi
  VER="$_resolved"
}

download_and_verify_from_base() {
  _base_url="$1"
  _asset="$2"
  _sums_file="$3"
  _asset_file="$4"
  _quiet="$5"

  rm -f -- "$_sums_file" "$_asset_file" 2>/dev/null || true
  LAST_DL_KIND="unavailable"

  if ! curl_download "${_base_url}/SHA256SUMS" "$_sums_file" "$_quiet"; then
    LAST_DL_ERR="Failed to download SHA256SUMS from ${_base_url}"
    return 1
  fi

  _sha_rc=0
  EXPECTED_SHA=$(extract_expected_sha "$_asset" "$_sums_file") || _sha_rc=$?
  if [ "$_sha_rc" -eq 2 ]; then
    LAST_DL_KIND="checksum_mismatch"
    LAST_DL_ERR="Conflicting SHA-256 entries for ${_asset} in SHA256SUMS"
    return 1
  fi
  if [ "$_sha_rc" -ne 0 ] || [ -z "$EXPECTED_SHA" ]; then
    LAST_DL_ERR="Missing SHA-256 entry for ${_asset} in SHA256SUMS"
    return 1
  fi

  if ! curl_download "${_base_url}/${_asset}" "$_asset_file" "$_quiet"; then
    LAST_DL_ERR="Failed to download ${_asset} from ${_base_url}"
    return 1
  fi

  ACTUAL_SHA=$(compute_sha256 "$_asset_file") || {
    LAST_DL_ERR="Failed to compute SHA-256 checksum for ${_asset}"
    return 1
  }
  if [ -z "$ACTUAL_SHA" ] || [ "$ACTUAL_SHA" != "$EXPECTED_SHA" ]; then
    LAST_DL_KIND="checksum_mismatch"
    LAST_DL_ERR="SHA-256 checksum mismatch for ${_asset} (expected ${EXPECTED_SHA}, got ${ACTUAL_SHA:-empty})"
    return 1
  fi
  return 0
}

extract_expected_sha() {
  _asset="$1"
  _sums_file="$2"
  TARGET_ASSET="$_asset" awk '
    BEGIN { target = ENVIRON["TARGET_ASSET"]; found = ""; conflict = 0 }
    {
      sub(/\r$/, "", $0)
      if (NF != 2) next
      hash = tolower($1)
      name = $2
      sub(/^\*/, "", name)
      sub(/^\.\//, "", name)
      if (name == target && length(hash) == 64 && hash ~ /^[0-9a-f]+$/) {
        if (found == "") {
          found = hash
        } else if (found != hash) {
          conflict = 1
          exit 2
        }
      }
    }
    END {
      if (conflict) exit 2
      if (found == "") exit 1
      print found
    }
  ' "$_sums_file"
}

compute_sha256() {
  _file="$1"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$_file" | awk '{print tolower($1)}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$_file" | awk '{print tolower($1)}'
  else
    die "Neither sha256sum nor shasum is available to verify SHA-256 checksums"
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
  STUDIO_CLI_FLAG_SET=0
  LINK_STUDIO=0
  FORCE_STANDALONE=0

  while [ "$#" -gt 0 ]; do
    case "$1" in
      -h|--help)
        usage
        exit 0
        ;;
      --version)
        [ "$#" -ge 2 ] || die "--version requires a value"
        VERSION="$2"
        shift 2
        ;;
      --version=*)
        VERSION="${1#--version=}"
        shift
        ;;
      --dir)
        [ "$#" -ge 2 ] || die "--dir requires a value"
        INSTALL_DIR="$2"
        shift 2
        ;;
      --dir=*)
        INSTALL_DIR="${1#--dir=}"
        shift
        ;;
      --repo)
        [ "$#" -ge 2 ] || die "--repo requires a value"
        REPO="$2"
        shift 2
        ;;
      --repo=*)
        REPO="${1#--repo=}"
        shift
        ;;
      --download-base)
        [ "$#" -ge 2 ] || die "--download-base requires a value"
        DOWNLOAD_BASE="$2"
        shift 2
        ;;
      --download-base=*)
        DOWNLOAD_BASE="${1#--download-base=}"
        shift
        ;;
      --studio-cli)
        [ "$#" -ge 2 ] || die "--studio-cli requires a value"
        STUDIO_CLI_OVERRIDE="$2"
        STUDIO_CLI_FLAG_SET=1
        shift 2
        ;;
      --studio-cli=*)
        STUDIO_CLI_OVERRIDE="${1#--studio-cli=}"
        STUDIO_CLI_FLAG_SET=1
        shift
        ;;
      --link-studio)
        LINK_STUDIO=1
        shift
        ;;
      --force-standalone)
        FORCE_STANDALONE=1
        shift
        ;;
      --)
        shift
        [ "$#" -eq 0 ] || die "Unexpected positional argument: $1"
        ;;
      *)
        die "Unknown option: $1 (run with --help for usage)"
        ;;
    esac
  done

  if [ "$LINK_STUDIO" = "1" ] && [ "$FORCE_STANDALONE" = "1" ]; then
    die "--link-studio and --force-standalone are mutually exclusive"
  fi
  if [ -z "$INSTALL_DIR" ]; then
    [ -n "${HOME:-}" ] || die "HOME is not set; pass --dir <path>"
    INSTALL_DIR="${HOME}/.local/bin"
  fi
  if ! validate_dir "$INSTALL_DIR"; then
    die "Invalid install directory: $INSTALL_DIR"
  fi
  if [ -n "$STUDIO_CLI_OVERRIDE" ] && ! validate_dir "$STUDIO_CLI_OVERRIDE"; then
    die "Invalid Studio CLI path: $STUDIO_CLI_OVERRIDE"
  fi
  if ! validate_repo "$REPO"; then
    die "Invalid repository name: $REPO (expected owner/repo)"
  fi
  if [ -n "$DOWNLOAD_BASE" ] && ! validate_url "$DOWNLOAD_BASE"; then
    die "Invalid download base URL: $DOWNLOAD_BASE"
  fi
  if ! validate_url "$UPDATE_BASE"; then
    die "Invalid update base URL: $UPDATE_BASE"
  fi
  if ! validate_url "$GITHUB_BASE"; then
    die "Invalid GitHub base URL: $GITHUB_BASE"
  fi
  UPDATE_BASE="${UPDATE_BASE%/}"
  GITHUB_BASE="${GITHUB_BASE%/}"
  if [ -n "$VERSION" ]; then
    VER="${VERSION#v}"
    if ! validate_semver "$VER"; then
      die "Invalid version: $VERSION (expected strict X.Y.Z)"
    fi
  fi

  detect_platform

  TARGET_DIR="${INSTALL_DIR%/}"
  [ -n "$TARGET_DIR" ] || TARGET_DIR="/"
  TARGET_BIN="${TARGET_DIR}/inferyard"

  if [ "$FORCE_STANDALONE" != "1" ]; then
    detect_studio_cli "$TARGET_BIN" "$STUDIO_CLI_OVERRIDE" "$STUDIO_CLI_FLAG_SET"
    if [ "$LINK_STUDIO" = "1" ]; then
      if [ -z "$DETECTED_STUDIO_CLI" ]; then
        die "InferYard Studio CLI not found; install InferYard Studio or pass --studio-cli <path>"
      fi
      mkdir -p -- "$INSTALL_DIR"
      if [ -d "$TARGET_BIN" ]; then
        die "Install destination is an existing directory: $TARGET_BIN"
      fi
      TARGET_DIR_PHYS=$(cd -- "$TARGET_DIR" 2>/dev/null && pwd -P) || TARGET_DIR_PHYS="$TARGET_DIR"
      if [ "$TARGET_DIR_PHYS" = "/" ]; then
        TARGET_BIN_PHYS="/inferyard"
      else
        TARGET_BIN_PHYS="${TARGET_DIR_PHYS}/inferyard"
      fi
      if [ "$DETECTED_STUDIO_CLI" = "$TARGET_BIN_PHYS" ] || {
        [ ! -L "$TARGET_BIN" ] && [ -f "$TARGET_BIN" ] && [ "$DETECTED_STUDIO_CLI" -ef "$TARGET_BIN" ] 2>/dev/null
      }; then
        printf 'inferyard is already installed at %s (bundled with InferYard Studio)\n' "$TARGET_BIN"
        print_path_hint "$TARGET_DIR"
        exit 0
      fi
      _mktemp_dir="$TARGET_DIR"
      case "$_mktemp_dir" in -*) _mktemp_dir="./$_mktemp_dir" ;; esac
      TMP_LINK_DIR=$(mktemp -d -- "${_mktemp_dir}/.inferyard.link.XXXXXX")
      ln -s -- "$DETECTED_STUDIO_CLI" "${TMP_LINK_DIR}/inferyard"
      mv -f -- "${TMP_LINK_DIR}/inferyard" "$TARGET_BIN"
      rmdir -- "$TMP_LINK_DIR"
      TMP_LINK_DIR=""
      printf 'Linked inferyard -> %s at %s\n' "$DETECTED_STUDIO_CLI" "$TARGET_BIN"
      print_path_hint "$TARGET_DIR"
      exit 0
    fi
    if [ -n "$DETECTED_STUDIO_CLI" ]; then
      printf 'Error: InferYard Studio already includes the inferyard CLI at:\n' >&2
      printf '  %s\n\n' "$DETECTED_STUDIO_CLI" >&2
      printf 'Refusing to install a duplicate standalone binary to avoid PATH conflicts.\n' >&2
      printf 'Choose one of:\n' >&2
      printf '  1. Enable CLI integration in InferYard Studio (Settings -> CLI)\n' >&2
      printf '  2. Re-run with --link-studio to symlink %s to Studio\n' "$TARGET_BIN" >&2
      printf '  3. Re-run with --force-standalone to install a separate standalone binary\n' >&2
      exit 1
    fi
  fi

  command -v curl >/dev/null 2>&1 || die "curl is required to install inferyard"
  if ! command -v sha256sum >/dev/null 2>&1 && ! command -v shasum >/dev/null 2>&1; then
    die "Neither sha256sum nor shasum is available to verify SHA-256 checksums"
  fi

  TMP_DIR=$(mktemp -d)

  if [ -z "$VERSION" ]; then
    if [ "$REPO" = "$DEFAULT_REPO" ] && [ -z "$DOWNLOAD_BASE" ]; then
      if ! resolve_latest_version_from_manifest "${UPDATE_BASE}/latest.json"; then
        resolve_latest_version_from_github "$REPO"
      fi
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
    if [ "$FALLBACK_BASE" = "$PRIMARY_BASE" ]; then
      FALLBACK_BASE=""
    fi
  else
    PRIMARY_BASE="${GITHUB_BASE}/${REPO}/releases/download/v${VER}"
  fi

  SUMS_FILE="${TMP_DIR}/SHA256SUMS"
  ASSET_FILE="${TMP_DIR}/${ASSET}"

  printf 'Downloading inferyard v%s (%s-%s)...\n' "$VER" "$OS" "$ARCH"
  if [ -n "$FALLBACK_BASE" ]; then
    if ! download_and_verify_from_base "$PRIMARY_BASE" "$ASSET" "$SUMS_FILE" "$ASSET_FILE" "1"; then
      if [ "$LAST_DL_KIND" = "checksum_mismatch" ]; then
        printf 'Warning: %s from primary download mirror; falling back to GitHub Releases...\n' "$LAST_DL_ERR" >&2
      else
        printf 'Primary download mirror unavailable; falling back to GitHub Releases...\n' >&2
      fi
      if ! download_and_verify_from_base "$FALLBACK_BASE" "$ASSET" "$SUMS_FILE" "$ASSET_FILE" "0"; then
        die "$LAST_DL_ERR"
      fi
    fi
  else
    if ! download_and_verify_from_base "$PRIMARY_BASE" "$ASSET" "$SUMS_FILE" "$ASSET_FILE" "0"; then
      die "$LAST_DL_ERR"
    fi
  fi

  mkdir -p -- "$INSTALL_DIR"
  if [ -d "$TARGET_BIN" ]; then
    die "Install destination is an existing directory: $TARGET_BIN"
  fi

  _mktemp_dir="$TARGET_DIR"
  case "$_mktemp_dir" in -*) _mktemp_dir="./$_mktemp_dir" ;; esac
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
