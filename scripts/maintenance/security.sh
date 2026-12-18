#!/usr/bin/env bash
set -euo pipefail
out=$(realpath -m "$REPORT_DIR/security")
mkdir -p "$out"
tools="$PWD/.maintenance/tools"
scan="$tools/govulncheck"
# packages.Load must find a Go executable that understands the project's language level.
export PATH="$(cd transport && go env GOROOT)/bin:$PATH"
export CGO_ENABLED=0
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
python3 -B scripts/maintenance/propose.py snapshot "$tmp/source"
rm -f -- "$out/scanned.sha256"
native=(cli/.build/tailshare-{linux,darwin}-{amd64,arm64} cli/.build/tailshare-windows-{amd64,arm64}.exe)
sha256sum "${native[@]}" transport/.build/tailcat.wasm package-lock.json > "$tmp/scanned.sha256"
find dist -type f -print0 | LC_ALL=C sort -z | xargs -0 sha256sum >> "$tmp/scanned.sha256"
python3 -B scripts/maintenance/artifacts.py extract > "$out/wasm-modules.jsonl"
"$scan" -version | tee "$out/version.txt"

status=0
check() {
    local label=$1
    shift
    if "$@" >"$out/$label.txt" 2>&1; then
        printf 'PASS  %s\n' "$label"
    else
        printf 'FAIL  %s\n' "$label" >&2
        cat "$out/$label.txt" >&2
        status=1
    fi
}

leaks=(--redact --no-banner --ignore-gitleaks-allow --max-decode-depth 2 --config "$PWD/.gitleaks.toml")
wasm_strings() {
    strings transport/.build/tailcat.wasm | "$tools/gitleaks" stdin "${leaks[@]}"
}
check source-secrets "$tools/gitleaks" dir "${leaks[@]}" "$tmp/source"
check site-secrets "$tools/gitleaks" dir "${leaks[@]}" --max-archive-depth 2 dist
check wasm-secrets wasm_strings
check npm npm audit --include=dev --audit-level=low
check source-cli "$scan" -C cli -show verbose ./...
check source-wasm env GOOS=js GOARCH=wasm "$scan" -C transport -show verbose \
    -tags="$(cat transport/build-tags.txt)" ./...
check binary-wasm "$scan" -mode=binary -scan=module -show verbose "$out/wasm-modules.jsonl"
for file in "${native[@]}"; do
    check "binary-${file##*/}" "$scan" -mode=binary -show verbose "$file"
done
if (( status == 0 )); then
    sha256sum --quiet --check --strict "$tmp/scanned.sha256"
    mv "$tmp/scanned.sha256" "$out/scanned.sha256"
fi
echo "Security reports in $out"
exit "$status"
