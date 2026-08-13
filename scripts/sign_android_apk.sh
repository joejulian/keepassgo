#!/usr/bin/env bash
set -euo pipefail

usage() {
  printf 'usage: %s APK KEYSTORE PASSWORD_FILE SIGNING_LINEAGE\n' "$0" >&2
}

if [[ "$#" -ne 4 ]]; then
  usage
  exit 2
fi

apk_path="$1"
keystore_path="$2"
password_file="$3"
lineage_path="$4"

for required_file in "${apk_path}" "${keystore_path}" "${password_file}" "${lineage_path}"; do
  if [[ ! -f "${required_file}" ]]; then
    printf 'required signing input does not exist: %s\n' "${required_file}" >&2
    exit 1
  fi
done

resolve_apksigner() {
  local sdk_tool

  if [[ -n "${APKSIGNER:-}" ]]; then
    printf '%s\n' "${APKSIGNER}"
    return
  fi

  if command -v apksigner >/dev/null 2>&1; then
    command -v apksigner
    return
  fi

  sdk_tool="$(find "${ANDROID_SDK_ROOT:-/opt/android-sdk}/build-tools" -mindepth 2 -maxdepth 2 -type f -name apksigner -print 2>/dev/null | sort -V | tail -n 1)"
  if [[ -z "${sdk_tool}" ]]; then
    printf 'apksigner was not found in PATH or the Android SDK build-tools\n' >&2
    exit 1
  fi
  printf '%s\n' "${sdk_tool}"
}

apksigner_bin="$(resolve_apksigner)"
apk_dir="$(cd "$(dirname "${apk_path}")" && pwd)"
staging_dir="$(mktemp -d "${apk_dir}/.keepassgo-signing.XXXXXX")"
signed_apk="${staging_dir}/$(basename "${apk_path}")"

cleanup() {
  if [[ -f "${signed_apk}" ]]; then
    rm -- "${signed_apk}"
  fi
  if [[ -d "${staging_dir}" ]]; then
    rmdir -- "${staging_dir}"
  fi
}
trap cleanup EXIT

"${apksigner_bin}" sign \
  --ks "${keystore_path}" \
  --ks-key-alias keepassgo-release \
  --ks-pass "file:${password_file}" \
  --lineage "${lineage_path}" \
  --min-sdk-version 28 \
  --rotation-min-sdk-version 28 \
  --v1-signing-enabled false \
  --v2-signing-enabled false \
  --v3-signing-enabled true \
  --v4-signing-enabled false \
  --out "${signed_apk}" \
  "${apk_path}"

"${apksigner_bin}" verify --min-sdk-version 28 "${signed_apk}"
mv -- "${signed_apk}" "${apk_path}"

printf 'Signed %s with the configured Android certificate lineage.\n' "${apk_path}"
