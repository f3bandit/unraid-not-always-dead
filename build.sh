#!/bin/bash
# Build the Not Always Dead plugin package (notalwaysdead-<version>.txz):
# the Go program, a static fio, and the Unraid page.
# Usage: build.sh [output-dir]      (version is read from notalwaysdead.plg)
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
out=${1:-"$here/dist"}
ver=$(sed -n 's/^<!ENTITY version *"\([^"]*\)">/\1/p' "$here/notalwaysdead.plg")
[ -n "$ver" ] || { echo "no version in notalwaysdead.plg" >&2; exit 1; }
fio_ver=3.39
cache=${CACHE:-"$HOME/.cache/notalwaysdead"}

# fio is not part of Unraid: build it once, statically, from the upstream source
fio_dir="$cache/fio-fio-$fio_ver"
if [ ! -x "$fio_dir/fio" ]; then
  mkdir -p "$cache"
  curl -fsSL -o "$cache/fio-$fio_ver.tar.gz" "https://github.com/axboe/fio/archive/refs/tags/fio-$fio_ver.tar.gz"
  rm -rf "$fio_dir"; tar -C "$cache" -xzf "$cache/fio-$fio_ver.tar.gz"
  (cd "$fio_dir" && ./configure --build-static --disable-native >/dev/null && make -j"$(nproc)" >/dev/null && strip fio)
fi

tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
dst="$tmp/usr/local/emhttp/plugins/notalwaysdead"
mkdir -p "$dst/bin" "$out"
cp -r "$here/plugin/." "$dst/"
(cd "$here" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w -X main.version=$ver" -o "$dst/bin/notalwaysdead" .)
cp "$fio_dir/fio" "$dst/bin/fio"
mkdir -p "$dst/licenses"
cp "$fio_dir/COPYING" "$dst/licenses/fio-COPYING"
echo "fio $fio_ver, unmodified, built from https://github.com/axboe/fio/archive/refs/tags/fio-$fio_ver.tar.gz" > "$dst/licenses/fio-SOURCE"
cp "$here/LICENSE" "$dst/licenses/notalwaysdead-LICENSE"
find "$tmp" -type d -exec chmod 755 {} +
find "$tmp" -type f -exec chmod 644 {} +
chmod 755 "$dst/bin/notalwaysdead" "$dst/bin/fio"
tar --owner=0 --group=0 --numeric-owner --sort=name --mtime="@0" -C "$tmp" -cJf "$out/notalwaysdead-$ver.txz" usr
( cd "$out" && sha256sum "notalwaysdead-$ver.txz" | tee "notalwaysdead-$ver.txz.sha256" )
