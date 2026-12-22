#!/usr/bin/env bash
set -euo pipefail

scripts=$(cd "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d)
trap 'rm -r "$tmp"' EXIT
cd "$tmp"
mkdir -p dist/preview

export GITHUB_REPOSITORY=example/mcpfather PR_NUMBER=41 CI_RUN=1234 CI_ATTEMPT=1
export HEAD_SHA=1111111111111111111111111111111111111111
export RELEASE_TREE=2222222222222222222222222222222222222222
export GITHUB_OUTPUT="$tmp/output"
chart=dist/preview/mcpfather-example-8.0.1-dirty.pr41.tgz
provenance=dist/preview/provenance.json
printf 'tested chart\n' > "$chart"
checksum=$(sha256sum "$chart" | cut -d ' ' -f1)
jq -n --arg repo "$GITHUB_REPOSITORY" --arg head "$HEAD_SHA" --arg tree "$RELEASE_TREE" \
  --arg sha "$checksum" '
    {repo:$repo, pr:41, head:$head, tree:$tree, image:"ghcr.io/example/mcpfather",
     dirty_tag:"dirty-pr41-11111111-1234.1", generator_digest:("sha256:" + ("a"*64)),
     server_digest:("sha256:" + ("b"*64)), chart_version:"8.0.1-dirty.pr41", chart_sha256:$sha}
  ' > "$provenance"

bash "$scripts/release-preview.sh" select
grep -Fx 'run_id=1234' "$GITHUB_OUTPUT"
grep -Fx 'attempt=1' "$GITHUB_OUTPUT"
bash "$scripts/release-preview.sh" verify
grep -Fx "chart=$chart" "$GITHUB_OUTPUT"

export RELEASE_TREE=3333333333333333333333333333333333333333
: > "$GITHUB_OUTPUT"
bash "$scripts/release-preview.sh" select
test ! -s "$GITHUB_OUTPUT"
if bash "$scripts/release-preview.sh" verify; then
  echo 'mismatched tree passed promotion verification' >&2
  exit 1
fi
if HEAD_SHA=4444444444444444444444444444444444444444 bash "$scripts/release-preview.sh" select; then
  echo 'invalid provenance triggered a rebuild' >&2
  exit 1
fi
printf 'corrupt chart\n' >> "$chart"
if bash "$scripts/release-preview.sh" select; then
  echo 'invalid chart checksum triggered a rebuild' >&2
  exit 1
fi

export HEAD_SHA=5555555555555555555555555555555555555555 CI_RUN=4321 CI_ATTEMPT=2
printf 'rebuilt and tested chart\n' > "$chart"
checksum=$(sha256sum "$chart" | cut -d ' ' -f1)
jq --arg head "$HEAD_SHA" --arg tree "$RELEASE_TREE" --arg sha "$checksum" \
  '.head = $head | .tree = $tree | .chart_sha256 = $sha | .dirty_tag = "dirty-pr41-55555555-4321.2"' \
  "$provenance" > dist/preview/rebuilt.json
mv dist/preview/rebuilt.json "$provenance"
bash "$scripts/release-preview.sh" verify
grep -Fx "chart=$chart" "$GITHUB_OUTPUT"
