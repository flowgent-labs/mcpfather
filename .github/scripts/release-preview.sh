#!/usr/bin/env bash
set -euo pipefail

case ${1:-} in
  select|verify) mode=$1 ;;
  *) echo "usage: $0 select|verify" >&2; exit 2 ;;
esac

scripts=$(dirname -- "${BASH_SOURCE[0]}")
provenance=dist/preview/provenance.json
image="ghcr.io/${GITHUB_REPOSITORY,,}"
jq -e --arg repo "$GITHUB_REPOSITORY" --argjson pr "$PR_NUMBER" --arg head "$HEAD_SHA" \
  --arg image "$image" --arg run "$CI_RUN.$CI_ATTEMPT" \
  -f "$scripts/release-provenance.jq" "$provenance" >/dev/null || {
  echo '::error::Preview provenance does not match the expected source or CI run.'
  exit 1
}
chart="dist/preview/mcpfather-example-$(jq -r .chart_version "$provenance").tgz"
checksum=$(sha256sum "$chart")
if [[ ${checksum%% *} != "$(jq -r .chart_sha256 "$provenance")" ]]; then
  echo '::error::Preview chart checksum does not match its metadata.'
  exit 1
fi

if [[ "$(jq -r .tree "$provenance")" != "$RELEASE_TREE" ]]; then
  if [[ $mode == select ]]; then
    echo '::notice::PR CI tested a different tree. Rebuilding and testing the merged commit.'
    exit 0
  fi
  echo '::error::Preview metadata does not match the merged tree.'
  exit 1
fi

if [[ $mode == select ]]; then
  printf 'run_id=%s\nattempt=%s\n' "$CI_RUN" "$CI_ATTEMPT" >> "$GITHUB_OUTPUT"
else
  printf 'chart=%s\n' "$chart" >> "$GITHUB_OUTPUT"
fi
