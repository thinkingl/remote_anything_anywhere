#!/bin/sh
# Builds raa and stamps the version into the binary.
#
# Version is branch_commit-time_short-hash, e.g. main_20261213-0104_eea0f683.
# Eight hash characters resolve in any git command and stay readable. A dirty
# tree gets a suffix, because a version that does not match the source is worse
# than no version at all.
#
# Usage: scripts/build.sh [output]      (default bin/raa)
#        GOOS=linux GOARCH=arm64 scripts/build.sh raa-linux-arm64
#        VERSION=... scripts/build.sh   (explicit override)
set -eu
cd "$(dirname "$0")/.."

out=${1:-bin/raa}

if [ -z "${VERSION:-}" ]; then
    branch=$(git rev-parse --abbrev-ref HEAD 2>/dev/null || echo dev)
    branch=$(printf '%s' "$branch" | tr '/' '-')
    stamp=$(git log -1 --format=%cd --date=format:%Y%m%d-%H%M 2>/dev/null || echo 00000000-0000)
    hash=$(git rev-parse --short=8 HEAD 2>/dev/null || echo 00000000)
    dirty=""
    if [ -n "$(git status --porcelain 2>/dev/null | head -c1)" ]; then
        dirty="-dirty"
    fi
    VERSION="${branch}_${stamp}_${hash}${dirty}"
fi

goos=${GOOS:-$(go env GOOS)}
goarch=${GOARCH:-$(go env GOARCH)}
goarm=${GOARM:-}

echo "building $out ($goos/$goarch) version $VERSION" >&2
CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" GOARM="$goarm" \
    go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o "$out" ./cmd/raa
