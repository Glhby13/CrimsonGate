#!/bin/sh
# Runs inside the image build (as root). Moves catalog plugins resolved by
# scripts/resolve-plugins.py into Grafana's bundled plugin directory.
# Author / Agent: Claude Code (claude-opus-5-5)
#   $1 = TARGETARCH (amd64|arm64)
# A plugin the base image already bundles is kept unless it was pinned (id@version).
set -eu
arch="${1:?TARGETARCH required}"
src=/tmp/catalog-plugins
dst=/usr/share/grafana/data/plugins-bundled
manifest=/usr/share/grafana/BUNDLED_PLUGINS.txt
tab="$(printf '\t')"

printf '# id\tversion\tsource\n' >"$manifest"
if [ ! -s "$src/plugins.lock" ]; then
  echo "==> No catalog plugins requested"
else
  grep -v '^#' "$src/plugins.lock" | while IFS="$tab" read -r id ver pkg _sha _dep pinned; do
    [ -n "$id" ] || continue
    case "$pkg" in
      any|"linux-$arch") ;;
      *) continue ;;
    esac
    if [ -d "$dst/$id" ]; then
      base_ver="$(sed -n 's/.*"version"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$dst/$id/plugin.json" | head -n 1)"
      if [ "$pinned" != "yes" ]; then
        echo "==> skip $id@$ver: already bundled by the base image (${base_ver:-unknown})"
        printf '%s\t%s\t%s\n' "$id" "${base_ver:-unknown}" "base-image" >>"$manifest"
        continue
      fi
      echo "==> replace base-image $id (${base_ver:-unknown}) with pinned $ver"
      rm -rf "${dst:?}/$id"
    fi
    [ -f "$src/$pkg/$id/plugin.json" ] || { echo "ERROR: $id missing in $src/$pkg" >&2; exit 1; }
    mv "$src/$pkg/$id" "$dst/$id"
    echo "==> bundled $id@$ver ($pkg)"
    printf '%s\t%s\t%s\n' "$id" "$ver" "catalog:$pkg" >>"$manifest"
  done
fi
chown -R 472:0 "$dst" "$manifest"
