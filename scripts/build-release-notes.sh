#!/usr/bin/env bash
# 从 CHANGELOG.md 提取指定版本的真实更新日志，并与 .github/release-notes.md 合并生成 Release 说明。
# 用法: scripts/build-release-notes.sh <tag> [output-file]
set -euo pipefail

tag="${1:?usage: scripts/build-release-notes.sh <tag> [output-file]}"
out="${2:-}"

version="${tag#v}"
version="${version#V}"

prev_tag=""
if git rev-parse -q --verify "refs/tags/${tag}" >/dev/null 2>&1; then
  prev_tag="$(git describe --tags --abbrev=0 "${tag}^" 2>/dev/null || true)"
else
  prev_tag="$(git describe --tags --abbrev=0 2>/dev/null || true)"
fi

changelog_body=""
if [[ -f CHANGELOG.md ]]; then
  changelog_body="$(awk -v ver="$version" '
    BEGIN { in_sec = 0; header = "## [" ver "]" }
    {
      if (index($0, header) == 1) {
        in_sec = 1
        next
      }
      if (in_sec && $0 ~ /^## \[/) {
        exit
      }
      if (in_sec) {
        print
      }
    }
  ' CHANGELOG.md | awk '
    { lines[NR] = $0 }
    END {
      start = 1
      while (start <= NR && lines[start] ~ /^[[:space:]]*$/) start++
      end = NR
      while (end >= start && lines[end] ~ /^[[:space:]]*$/) end--
      for (i = start; i <= end; i++) print lines[i]
    }
  ')"
fi

if [[ -z "$changelog_body" && -n "$prev_tag" && "$prev_tag" != "$tag" ]]; then
  commits="$(git log --no-merges --pretty=format:'- %s (%h)' "${prev_tag}..${tag}" 2>/dev/null || true)"
  if [[ -n "$commits" ]]; then
    changelog_body="### Changes

${commits}"
  fi
fi

downloads_body=""
if [[ -f .github/release-notes.md ]]; then
  raw_downloads="$(cat .github/release-notes.md)"
  downloads_body="${raw_downloads//<version>/$version}"
fi

emit() {
  local need_sep=0
  if [[ -n "$changelog_body" ]]; then
    printf '%s\n' "$changelog_body"
    need_sep=1
  fi
  if [[ -n "$downloads_body" ]]; then
    if [[ "$need_sep" -eq 1 ]]; then
      printf '\n---\n\n'
    fi
    printf '%s\n' "$downloads_body"
    need_sep=1
  fi
  if [[ -n "$prev_tag" && "$prev_tag" != "$tag" ]]; then
    if [[ "$need_sep" -eq 1 ]]; then
      printf '\n'
    fi
    printf '**Full Changelog**: https://github.com/jhzhang09/serval/compare/%s...%s\n' "$prev_tag" "$tag"
  fi
}

if [[ -n "$out" ]]; then
  emit >"$out"
else
  emit
fi
