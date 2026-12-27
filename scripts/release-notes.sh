#!/usr/bin/env bash
#
# Prints the section of a version in CHANGELOG.md, with links that also work
# outside of the repository.
#
# Usage: ./scripts/release-notes.sh v1.0.0

set -euo pipefail
cd "$(dirname "$0")/.."

tag="${1:?usage: release-notes.sh TAG}"
base="https://github.com/${GITHUB_REPOSITORY:-PlatformNerds/the-redirector}/blob/$tag"

notes="$(awk -v heading="## [${tag#v}]" 'index($0, "## [") == 1 { on = index($0, heading) == 1; next } on' CHANGELOG.md)"
[ -n "$notes" ] || { echo "error: CHANGELOG.md has no notes for $tag" >&2; exit 1; }
sed -E -e "s|\]\((#[^)]*)\)|]($base/CHANGELOG.md\1)|g" -e "s|\]\(([^):]+)\)|]($base/\1)|g" <<< "$notes"
