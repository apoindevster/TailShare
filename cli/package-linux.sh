#!/usr/bin/env bash
# Package static builds and the licenses of modules linked on each platform.
set -euo pipefail
cd "$(dirname "$0")"
export GOOS=linux CGO_ENABLED=0
mkdir -p .build
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
for arch in amd64 arm64; do
  export GOARCH="$arch"
  name="tailshare-linux-$arch"
  mkdir -p "$tmp/$name"
  go build -trimpath -buildvcs=false -ldflags="-s -w" -o ".build/$name" ./cmd/tailshare
  cp ".build/$name" "$tmp/$name/tailshare"
  cp README.md "$tmp/$name/"
  go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}}@{{.Version}}{{"\t"}}{{.Dir}}{{end}}{{end}}' ./cmd/tailshare | LC_ALL=C sort -u > "$tmp/modules"
  {
    printf 'Go runtime\n\n'
    cat "$(go env GOROOT)/LICENSE"
    while IFS=$'\t' read -r module dir; do
      [[ -n "$module" ]] || continue
      printf '\n\n%s\n\n' "$module"
      found=false
      for file in "$dir"/{LICENSE*,LICENCE*,NOTICE*,COPYING*}; do
        if [[ -f "$file" ]]; then
          cat "$file"
          found=true
        fi
      done
      if [[ "$found" == false ]]; then
        echo "Missing license for $module" >&2
        exit 1
      fi
    done < "$tmp/modules"
  } > "$tmp/$name/THIRD_PARTY_LICENSES.txt"
  tar --sort=name --owner=0 --group=0 --numeric-owner --mtime=@0 -C "$tmp" -czf ".build/$name.tar.gz" "$name"
done
(cd .build && sha256sum tailshare-linux-{amd64,arm64}.tar.gz > SHA256SUMS)
