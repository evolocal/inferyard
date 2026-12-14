#!/bin/sh
set -eu

# InferYard pure-Go CLI installer for macOS and Linux.
# Downloads the release binary and SHA256SUMS, verifies SHA-256, and installs atomically.

DEFAULT_REPO="evolocal/inferyard"
TMP_DIR=""
TMP_BIN=""

usage() {
  cat <<'EOF'
Install the standalone pure-Go InferYard CLI (inferyard).

Usage:
  install.sh [options]
  curl -fsSL https://updates.evolocal.ai/install.sh | sh
  curl -fsSL https://updates.evolocal.ai/install.sh | sh -s -- --version 0.0.49

Options:
  --version <X.Y.Z>      Install a specific release version (leading 'v' optional).
                         Defaults to the latest GitHub Release.
  --dir <path>           Target binary directory (default: $HOME/.local/bin).
  --repo <owner/repo>    GitHub repository (default: evolocal/inferyard).
  --download-base <url>  Base URL hosting SHA256SUMS and release binaries
                         (for mirrors or local testing).
  -h, --help             Show this help message and exit.

Environment variables:
  INFERYARD_VERSION        Same as --version
  INFERYARD_INSTALL_DIR    Same as --dir
  INFERYARD_REPO           Same as --repo
  INFERYARD_DOWNLOAD_BASE  Same as --download-base
EOF
}

die() {
  printf 'Error: %s\n' "$*" >&2
  exit 1
}

cleanup() {
  if [ -n "${TMP_BIN:-}" ]; then
    rm -f "$TMP_BIN" 2>/dev/null || true
    TMP_BIN=""
  fi
  if [ -n "${TMP_DIR:-}" ]; then
    rm -rf "$TMP_DIR" 2>/dev/null || true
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
      exit !(u ~ /^https?:\/\/[^ \t\r\n\f\v]+$/ && u !~ /[\001-\037\177]/)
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

curl_download() {
  _url="$1"
  _dest="$2"
  case "$_url" in
    https://*)
      curl --fail --silent --show-error --location \
        --proto '=https' --proto-redir '=https' --tlsv1.2 \
        --output "$_dest" "$_url"
      ;;
    http://*)
      curl --fail --silent --show-error --location \
        --proto '=http,https' --proto-redir '=http,https' \
        --output "$_dest" "$_url"
      ;;
    *)
      die "Unsupported URL scheme: $_url"
      ;;
  esac
}

resolve_latest_version() {
  _repo="$1"
  _latest_endpoint="https://github.com/${_repo}/releases/latest"
  _effective_url=$(curl --fail --silent --show-error --location \
    --proto '=https' --proto-redir '=https' --tlsv1.2 \
    -o /dev/null -w '%{url_effective}' "$_latest_endpoint")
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

extract_expected_sha() {
  _asset="$1"
  _sums_file="$2"
  TARGET_ASSET="$_asset" awk '
    BEGIN { target = ENVIRON["TARGET_ASSET"] }
    {
      sub(/\r$/, "", $0)
      if (NF != 2) next
      hash = tolower($1)
      name = $2
      sub(/^\*/, "", name)
      sub(/^\.\//, "", name)
      if (name == target && length(hash) == 64 && hash ~ /^[0-9a-f]+$/) {
        print hash
        exit 0
      }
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
      --)
        shift
        [ "$#" -eq 0 ] || die "Unexpected positional argument: $1"
        ;;
      *)
        die "Unknown option: $1 (run with --help for usage)"
        ;;
    esac
  done

  if [ -z "$INSTALL_DIR" ]; then
    [ -n "${HOME:-}" ] || die "HOME is not set; pass --dir <path>"
    INSTALL_DIR="${HOME}/.local/bin"
  fi
  if ! validate_dir "$INSTALL_DIR"; then
    die "Invalid install directory: $INSTALL_DIR"
  fi
  if ! validate_repo "$REPO"; then
    die "Invalid repository name: $REPO (expected owner/repo)"
  fi
  if [ -n "$DOWNLOAD_BASE" ] && ! validate_url "$DOWNLOAD_BASE"; then
    die "Invalid download base URL: $DOWNLOAD_BASE"
  fi

  command -v curl >/dev/null 2>&1 || die "curl is required to install inferyard"

  detect_platform

  if [ -n "$VERSION" ]; then
    VER="${VERSION#v}"
    if ! validate_semver "$VER"; then
      die "Invalid version: $VERSION (expected strict X.Y.Z)"
    fi
  else
    resolve_latest_version "$REPO"
  fi

  ASSET="inferyard-v${VER}-${OS}-${ARCH}"
  if [ -n "$DOWNLOAD_BASE" ]; then
    BASE_URL="${DOWNLOAD_BASE%/}"
  else
    BASE_URL="https://github.com/${REPO}/releases/download/v${VER}"
  fi

  TMP_DIR=$(mktemp -d)
  SUMS_FILE="${TMP_DIR}/SHA256SUMS"
  ASSET_FILE="${TMP_DIR}/${ASSET}"

  printf 'Downloading inferyard v%s (%s-%s)...\n' "$VER" "$OS" "$ARCH"
  curl_download "${BASE_URL}/SHA256SUMS" "$SUMS_FILE"
  curl_download "${BASE_URL}/${ASSET}" "$ASSET_FILE"

  EXPECTED_SHA=$(extract_expected_sha "$ASSET" "$SUMS_FILE")
  if [ -z "$EXPECTED_SHA" ]; then
    die "Missing SHA-256 entry for ${ASSET} in SHA256SUMS"
  fi

  ACTUAL_SHA=$(compute_sha256 "$ASSET_FILE")
  if [ -z "$ACTUAL_SHA" ] || [ "$ACTUAL_SHA" != "$EXPECTED_SHA" ]; then
    die "SHA-256 checksum mismatch for ${ASSET} (expected ${EXPECTED_SHA}, got ${ACTUAL_SHA:-empty})"
  fi

  mkdir -p "$INSTALL_DIR"
  TARGET_DIR="${INSTALL_DIR%/}"
  [ -n "$TARGET_DIR" ] || TARGET_DIR="/"
  TARGET_BIN="${TARGET_DIR}/inferyard"
  if [ -d "$TARGET_BIN" ]; then
    die "Install destination is an existing directory: $TARGET_BIN"
  fi

  TMP_BIN=$(mktemp "${TARGET_DIR}/.inferyard.tmp.XXXXXX")
  cp "$ASSET_FILE" "$TMP_BIN"
  chmod 0755 "$TMP_BIN"
  mv -f "$TMP_BIN" "$TARGET_BIN"
  TMP_BIN=""

  cleanup

  printf 'Installed inferyard v%s to %s\n' "$VER" "$TARGET_BIN"

  case ":${PATH:-}:" in
    *":${TARGET_DIR}:"*|*":${TARGET_DIR}/:"*) ;;
    *)
      printf '\nAdd %s to your PATH to run inferyard directly:\n' "$TARGET_DIR"
      printf '  export PATH="%s:$PATH"\n' "$TARGET_DIR"
      ;;
  esac
}

main "$@"
