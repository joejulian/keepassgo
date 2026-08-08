#!/usr/bin/env bash
set -euo pipefail

latest_tag="$(git tag --list 'v[0-9]*.[0-9]*.[0-9]*' --sort=-v:refname | head -n1)"
if [[ -z "${latest_tag}" ]]; then
  latest_tag="v0.0.0"
  range=""
else
  range="${latest_tag}..HEAD"
fi

# range is deliberately unquoted: when there's no prior tag it's an empty
# string meant to expand to zero arguments (full history), not a literal
# empty revision argument.
# shellcheck disable=SC2086
subjects="$(git log --format=%s ${range})"
# shellcheck disable=SC2086
bodies="$(git log --format=%B ${range})"

if grep -Eq '(^[a-zA-Z]+(\([^)]+\))?!:|BREAKING CHANGE:)' <<<"${subjects}" || grep -Eq 'BREAKING CHANGE:' <<<"${bodies}"; then
  bump="major"
elif grep -Eq '^feat(\([^)]+\))?:' <<<"${subjects}"; then
  bump="minor"
elif grep -Eq '^(fix|perf)(\([^)]+\))?:' <<<"${subjects}"; then
  bump="patch"
else
  echo "skip"
  exit 0
fi

version="${latest_tag#v}"
IFS=. read -r major minor patch <<<"${version}"
case "${bump}" in
  major)
    major=$((major + 1))
    minor=0
    patch=0
    ;;
  minor)
    minor=$((minor + 1))
    patch=0
    ;;
  patch)
    patch=$((patch + 1))
    ;;
esac

echo "v${major}.${minor}.${patch}"
