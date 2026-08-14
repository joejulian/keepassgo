#!/usr/bin/env bash
set -euo pipefail

usage() {
  printf 'usage: %s APK GOGIO_VERSION\n' "$0" >&2
}

if [[ "$#" -ne 2 ]]; then
  usage
  exit 2
fi

apk="$1"
expected_version="$2"

if [[ ! -f "${apk}" || -L "${apk}" ]]; then
  printf 'APK is not a regular file: %s\n' "${apk}" >&2
  exit 1
fi
if [[ ! "${expected_version}" =~ ^([0-9]+)\.([0-9]+)\.([0-9]+)\.([1-9][0-9]*)$ ]]; then
  printf 'expected gogio version is invalid: %s\n' "${expected_version}" >&2
  exit 1
fi
expected_name="${expected_version}"
expected_code="${BASH_REMATCH[4]}"

aapt="${AAPT:-}"
if [[ -z "${aapt}" ]]; then
  android_sdk_root="${ANDROID_SDK_ROOT:-/opt/android-sdk}"
  mapfile -t aapt_candidates < <(
    find "${android_sdk_root}/build-tools" -mindepth 2 -maxdepth 2 -type f -name aapt -print | sort -V
  )
  if [[ "${#aapt_candidates[@]}" -eq 0 ]]; then
    printf 'aapt was not found under %s/build-tools\n' "${android_sdk_root}" >&2
    exit 1
  fi
  aapt="${aapt_candidates[-1]}"
fi
if [[ ! -x "${aapt}" ]]; then
  printf 'aapt is not executable: %s\n' "${aapt}" >&2
  exit 1
fi

badging="$("${aapt}" dump badging "${apk}")"
if [[ ! "${badging}" =~ versionCode=\'([0-9]+)\' ]]; then
  echo "APK badging has no versionCode" >&2
  exit 1
fi
actual_code="${BASH_REMATCH[1]}"
if [[ ! "${badging}" =~ versionName=\'([^\']+)\' ]]; then
  echo "APK badging has no versionName" >&2
  exit 1
fi
actual_name="${BASH_REMATCH[1]}"

if [[ "${actual_name}" != "${expected_name}" ]]; then
  printf 'APK versionName = %s, want %s\n' "${actual_name}" "${expected_name}" >&2
  exit 1
fi
if [[ "${actual_code}" != "${expected_code}" ]]; then
  printf 'APK versionCode = %s, want %s\n' "${actual_code}" "${expected_code}" >&2
  exit 1
fi

printf 'Verified APK versionName=%s versionCode=%s.\n' "${actual_name}" "${actual_code}"
