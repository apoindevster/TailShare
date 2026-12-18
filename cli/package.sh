#!/usr/bin/env bash
# Package static builds and the licenses of modules linked on each platform.
set -euo pipefail
cd "$(dirname "$0")"
export CGO_ENABLED=0
mkdir -p .build
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
archives=()
for os in linux darwin windows; do
  export GOOS="$os"
  for arch in amd64 arm64; do
    export GOARCH="$arch"
    name="tailshare-$os-$arch"
    binary=tailshare
    if [[ "$os" == windows ]]; then binary=tailshare.exe; fi
    mkdir -p "$tmp/$name"
    go build -mod=readonly -trimpath -buildvcs=false -ldflags="-s -w" -o ".build/$name${binary#tailshare}" ./cmd/tailshare
    cp ".build/$name${binary#tailshare}" "$tmp/$name/$binary"
    cp README.md "$tmp/$name/"
    go list -mod=readonly -deps -f '{{with .Module}}{{if not .Main}}{{.Path}}@{{.Version}}{{"\t"}}{{.Dir}}{{end}}{{end}}' ./cmd/tailshare | LC_ALL=C sort -u > "$tmp/modules"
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
    if [[ "$os" == windows ]]; then
      archive="$name.zip"
      (cd "$tmp" && TZ=UTC touch -t 198001010000 "$name"/* && TZ=UTC zip -Xq "$archive" "$name"/*)
      mv "$tmp/$archive" ".build/$archive"
    else
      archive="$name.tar.gz"
      tar --sort=name --owner=0 --group=0 --numeric-owner --mtime=@0 -C "$tmp" -czf ".build/$archive" "$name"
    fi
    archives+=("$archive")
  done
done
(cd .build && sha256sum "${archives[@]}" > SHA256SUMS)
