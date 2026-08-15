#!/usr/bin/env bash
set -euo pipefail

usage() {
  printf 'usage: %s APK\n' "$0" >&2
}

if [[ "$#" -ne 1 ]]; then
  usage
  exit 2
fi

apk_path="$1"
idsig_path="${apk_path}.idsig"

if [[ ! -f "${apk_path}" || -L "${apk_path}" ]]; then
  printf 'APK is missing or unsafe: %s\n' "${apk_path}" >&2
  exit 1
fi

if [[ -L "${idsig_path}" ]]; then
  printf 'refusing to remove a symbolic-link APK v4 sidecar: %s\n' "${idsig_path}" >&2
  exit 1
fi
if [[ -e "${idsig_path}" ]]; then
  if [[ ! -f "${idsig_path}" ]]; then
    printf 'refusing to remove a non-regular APK v4 sidecar: %s\n' "${idsig_path}" >&2
    exit 1
  fi
  rm -- "${idsig_path}"
fi

if [[ -e "${idsig_path}" || -L "${idsig_path}" ]]; then
  printf 'APK v4 sidecar remains after cleanup: %s\n' "${idsig_path}" >&2
  exit 1
fi
