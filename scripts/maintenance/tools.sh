#!/usr/bin/env bash
set -euo pipefail
source scripts/maintenance/tools.env
export GOBIN="$PWD/.maintenance/tools"
mkdir -p "$GOBIN"
# Build scanners with the project's compiler even when go on PATH is a bootstrap Go.
GOTOOLCHAIN=$(cd transport && go env GOVERSION)
export GOTOOLCHAIN
ensure_tool() {
    local package=$1 module=$2 version=$3 target="$GOBIN/${1##*/}"
    if [[ -x $target ]] && go version -m "$target" | awk -v go="$GOTOOLCHAIN" -v m="$module" -v v="$version" '
        NR==1 {ok=($NF==go)}
        $1=="mod" && $2==m && $3==v {found=1}
        END {exit !(ok && found)}'; then
        return
    fi
    go install -trimpath "$package@$version"
}
ensure_tool golang.org/x/vuln/cmd/govulncheck golang.org/x/vuln "$GOVULNCHECK_VERSION"
ensure_tool github.com/CycloneDX/cyclonedx-gomod/cmd/cyclonedx-gomod github.com/CycloneDX/cyclonedx-gomod "$CYCLONEDX_VERSION"
ensure_tool github.com/zricethezav/gitleaks/v8 github.com/zricethezav/gitleaks/v8 "$GITLEAKS_VERSION"
