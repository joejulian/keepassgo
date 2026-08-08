#!/usr/bin/env bash
set -euo pipefail

if [[ "${GITEA_REF:-}" == refs/tags/* ]]; then
  if [[ -z "${GITEA_REF_NAME:-}" ]]; then
    echo "GITEA_REF_NAME is required for a tag build" >&2
    exit 1
  fi
  echo "${GITEA_REF_NAME}"
  exit 0
fi

latest_tag="$(git tag --list 'v[0-9]*.[0-9]*.[0-9]*' --sort=-v:refname | head -n1)"
if [[ -z "${latest_tag}" ]]; then
  latest_tag="v0.0.0"
  log_range=()
elif [[ "$(git rev-parse "${latest_tag}^{commit}")" == "$(git rev-parse HEAD)" ]]; then
  echo "${latest_tag}"
  exit 0
else
  log_range=("${latest_tag}..HEAD")
fi

subjects="$(git log --format=%s "${log_range[@]}")"
bodies="$(git log --format=%B "${log_range[@]}")"

if grep -Eq '(^[a-zA-Z]+(\([^)]+\))?!:|BREAKING[ -]CHANGE:)' <<<"${subjects}" || grep -Eq 'BREAKING[ -]CHANGE:' <<<"${bodies}"; then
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
