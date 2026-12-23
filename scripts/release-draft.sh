#!/bin/bash
set -euo pipefail

# Upload only a fresh download matching the two files tested on devices.
if [[ $# != 5 || $1 != --devices-tested || ! $2 =~ ^[0-9]+$ ||
      ! $3 =~ ^[a-f0-9]{40}$ || ! $4 =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
    echo "Usage: bash scripts/release-draft.sh --devices-tested RUN_ID FULL_SHA VERSION TESTED_DIR" >&2
    exit 1
fi
repo=arixbit/xiaomu-mobile
run=$2
sha=$3
version=$4
tested=$(cd "$5" && pwd)
tag="v$version"
apk="xiaomu-$version.apk"
ipa="xiaomu-$version.ipa"

attempt=$(gh api "repos/$repo/actions/runs/$run" | jq -er --arg sha "$sha" '
    select(.path == ".github/workflows/build.yml" and .head_sha == $sha and
           .conclusion == "success" and (.event == "push" or .event == "workflow_dispatch"))
    | .run_attempt')
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cd "$work"
gh run download "$run" --repo "$repo" --name "xiaomu-release-$sha-$attempt"
shasum -a 256 "$apk" "$ipa" | cmp - SHA256SUMS
cmp SHA256SUMS "$tested/SHA256SUMS"
cmp "$apk" "$tested/$apk"
cmp "$ipa" "$tested/$ipa"

# Fail closed on API errors. Include unpublished drafts and tags without releases.
tags=$(gh api "repos/$repo/git/matching-refs/tags/v$version" --jq '.[].ref')
releases=$(gh api --paginate "repos/$repo/releases?per_page=100" --jq '.[].tag_name')
if grep -Fxq "refs/tags/$tag" <<< "$tags" || grep -Fxq "$tag" <<< "$releases"; then
    echo "$tag already exists. Check tags, releases and drafts." >&2
    exit 1
fi
gh release create "$tag" --repo "$repo" --target "$sha" --draft --title "$tag" \
    --notes "Build https://github.com/$repo/actions/runs/$run/attempts/$attempt ($sha)" \
    "$apk" "$ipa" SHA256SUMS
