#!/usr/bin/env bash
#
# Checks that a release tag matches the versions in the repository, and prints
# the outputs for the release workflow.
#
# Usage: ./scripts/release-version.sh v1.0.0

set -euo pipefail
cd "$(dirname "$0")/.."

fail() { echo "error: $1" >&2; exit 1; }

tag="${1:?usage: release-version.sh TAG}"
version="${tag#v}"
[[ "$tag" =~ ^v([0-9]+)\.([0-9]+)\.([0-9]+)(-[0-9A-Za-z.-]+)?$ ]] || fail "$tag is not a version like v1.2.3 or v1.2.3-rc.1"
major="${BASH_REMATCH[1]}" minor="${BASH_REMATCH[2]}" pre="${BASH_REMATCH[4]}"

[ "$(cat VERSION)" = "$version" ] || fail "VERSION has $(cat VERSION), not $version"
chart=charts/the-redirector/Chart.yaml
grep -qx "version: $version" "$chart" || fail "version in $chart is not $version"
grep -qx "appVersion: \"$version\"" "$chart" || fail "appVersion in $chart is not $version"
grep -qF "## [$version]" CHANGELOG.md || fail "CHANGELOG.md has no section for $version"
grep -qE "^## \[${version//./\\.}\] - [0-9]{4}-[0-9]{2}-[0-9]{2}\$" CHANGELOG.md || fail "the section for $version in CHANGELOG.md has no release date"

# The newest stable tag that matches a pattern
newest() { { git tag --list "$1"; echo "$tag"; } | grep -v -e - | sort -V | tail -1; }

repository="${GITHUB_REPOSITORY:-PlatformNerds/the-redirector}"
image="ghcr.io/$(echo "$repository" | tr '[:upper:]' '[:lower:]')"
tags="$image:$version" latest=false
# Pre-releases and fixes of old versions must not move the general tags.
if [ -z "$pre" ]; then
    if [ "$(newest "v$major.$minor.*")" = "$tag" ]; then tags+=",$image:$major.$minor"; fi
    if [ "$(newest "v$major.*")" = "$tag" ]; then tags+=",$image:$major"; fi
    if [ "$(newest "v*")" = "$tag" ]; then tags+=",$image:latest" latest=true; fi
fi

echo "version=$version"
echo "prerelease=$([ -n "$pre" ] && echo true || echo false)"
echo "image=$image"
echo "image_tags=$tags"
echo "latest=$latest"
