#!/usr/bin/env bash
set -euo pipefail

# Safely detach a macOS DMG mount point with exact-suffix matching, symlink
# canonicalization, 5x retry for transient Spotlight/Finder busy errors, and a
# final -force fallback, then remove the empty mount directory.
mount_point="${MOUNT_POINT:?MOUNT_POINT is required}"
real_mount_point="$mount_point"
if [ -d "$mount_point" ]; then
  real_mount_point="$(cd "$mount_point" && pwd -P)"
fi

is_mounted() {
  awk -v mp="$mount_point" -v rmp="$real_mount_point" '
    function matches(line, target,    pos, prev) {
      pos = length(line) - length(target)
      if (pos >= 1 && substr(line, pos + 1) == target) {
        prev = substr(line, pos, 1)
        return (prev == "\t" || prev == " ")
      }
      return 0
    }
    matches($0, mp) || matches($0, rmp) { found = 1; exit 0 }
    END { exit(found ? 0 : 1) }
  ' <<< "$1"
}

info="$(hdiutil info)"
if is_mounted "$info"; then
  detached=0
  for _ in 1 2 3 4 5; do
    if hdiutil detach "$mount_point"; then
      detached=1
      break
    fi
    sleep 1
    info="$(hdiutil info)"
    if ! is_mounted "$info"; then
      detached=1
      break
    fi
  done
  if [ "$detached" -ne 1 ]; then
    hdiutil detach -force "$mount_point"
  fi
fi

rmdir "$mount_point" 2>/dev/null || true
