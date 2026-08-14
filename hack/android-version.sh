#!/usr/bin/env bash
set -euo pipefail

usage() {
  printf 'usage: %s APP_VERSION SOURCE_DIR\n' "$0" >&2
}

if [[ "$#" -ne 2 ]]; then
  usage
  exit 2
fi

app_version="$1"
source_dir="$2"

if [[ ! "${app_version}" =~ ^v?([0-9]+)\.([0-9]+)\.([0-9]+)([-+][0-9A-Za-z.-]+)?$ ]]; then
  printf 'Android app version is not semantic: %s\n' "${app_version}" >&2
  exit 1
fi
major="${BASH_REMATCH[1]}"
minor="${BASH_REMATCH[2]}"
patch="${BASH_REMATCH[3]}"

if ! version_code="$(git -C "${source_dir}" rev-list --count HEAD 2>/dev/null)"; then
  printf 'Android version source has no readable Git history: %s\n' "${source_dir}" >&2
  exit 1
fi
if [[ ! "${version_code}" =~ ^[1-9][0-9]*$ ]] || ((version_code > 2100000000)); then
  printf 'Android versionCode is outside the supported range: %s\n' "${version_code}" >&2
  exit 1
fi

printf '%s.%s.%s.%s\n' \
  "${major}" \
  "${minor}" \
  "${patch}" \
  "${version_code}"
