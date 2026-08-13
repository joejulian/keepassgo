#!/usr/bin/env bash
set -euo pipefail

usage() {
  printf 'usage: %s APK ORIGINAL_CERT_SHA256 SUCCESSOR_CERT_SHA256\n' "$0" >&2
}

if [[ "$#" -ne 3 ]]; then
  usage
  exit 2
fi

apk_path="$1"
original_digest="${2//:/}"
successor_digest="${3//:/}"
original_digest="${original_digest,,}"
successor_digest="${successor_digest,,}"

if [[ ! -f "${apk_path}" ]]; then
  printf 'APK does not exist: %s\n' "${apk_path}" >&2
  exit 1
fi
for digest in "${original_digest}" "${successor_digest}"; do
  if [[ ! "${digest}" =~ ^[0-9a-f]{64}$ ]]; then
    printf 'certificate digest must contain exactly 64 hexadecimal characters\n' >&2
    exit 1
  fi
done
if [[ "${original_digest}" == "${successor_digest}" ]]; then
  printf 'original and successor certificate digests must differ\n' >&2
  exit 1
fi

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
verify_output="$("${apksigner_bin}" verify --min-sdk-version 28 --verbose --print-certs "${apk_path}")"

for expected_line in \
  'Verified using v1 scheme (JAR signing): false' \
  'Verified using v2 scheme (APK Signature Scheme v2): false' \
  'Verified using v3 scheme (APK Signature Scheme v3): true' \
  'Number of signers: 1'
do
  if ! grep -Fqx "${expected_line}" <<<"${verify_output}"; then
    printf 'APK signature verification did not report: %s\n' "${expected_line}" >&2
    exit 1
  fi
done

mapfile -t current_digests < <(sed -n 's/^V3\.0 Signer: certificate SHA-256 digest: //p' <<<"${verify_output}")
if [[ "${#current_digests[@]}" -ne 1 || "${current_digests[0],,}" != "${successor_digest}" ]]; then
  printf 'APK is not signed solely by the expected successor certificate\n' >&2
  exit 1
fi

lineage_output="$("${apksigner_bin}" lineage --in "${apk_path}" --print-certs)"
mapfile -t lineage_digests < <(sed -n 's/^Signer #[0-9][0-9]* in lineage certificate SHA-256 digest: //p' <<<"${lineage_output}")
if [[ "${#lineage_digests[@]}" -ne 2 ]]; then
  printf 'APK signing lineage must contain exactly two certificates\n' >&2
  exit 1
fi
if [[ "${lineage_digests[0],,}" != "${original_digest}" || "${lineage_digests[1],,}" != "${successor_digest}" ]]; then
  printf 'APK signing lineage does not match the expected original-to-successor order\n' >&2
  exit 1
fi

old_signer_block="$(awk '
  /^Signer #1 in lineage / { in_old_signer = 1 }
  /^Signer #2 in lineage / { in_old_signer = 0 }
  in_old_signer { print }
' <<<"${lineage_output}")"
for expected_capability in \
  'Has installed data capability: true' \
  'Has shared UID capability    : false' \
  'Has permission capability    : false' \
  'Has rollback capability      : false' \
  'Has auth capability          : false'
do
  if ! grep -Fqx "${expected_capability}" <<<"${old_signer_block}"; then
    printf 'original certificate capability mismatch: %s\n' "${expected_capability}" >&2
    exit 1
  fi
done

printf 'Verified the expected Android original-to-successor signing lineage.\n'
