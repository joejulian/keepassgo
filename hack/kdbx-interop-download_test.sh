#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
work_dir="$(mktemp -d "${TMPDIR:-/tmp}/keepassgo-kdbx-download-test.XXXXXX")"

cleanup() {
  local resolved
  resolved="$(realpath -e "${work_dir}")" || return
  if [[ "${resolved}" != "${work_dir}" || "$(basename "${resolved}")" != keepassgo-kdbx-download-test.* ]]; then
    printf 'Refusing to remove unexpected KDBX download test directory: %s\n' "${resolved}" >&2
    return 1
  fi
  rm -r -- "${resolved}"
}
trap cleanup EXIT

source "${repo_root}/hack/kdbx-interop-download.sh"

payload="${work_dir}/bellagio-source-archive"
destination="${work_dir}/downloaded-source-archive"
printf 'Ocean Eleven source fixture\n' > "${payload}"
expected_sha256="$(sha256sum "${payload}" | cut -d ' ' -f 1)"

curl() {
  local output=''
  local retry=''
  local retry_all_errors=false
  local connect_timeout=''
  local max_time=''
  while (($# > 0)); do
    case "$1" in
      --output)
        output="$2"
        shift 2
        ;;
      --retry)
        retry="$2"
        shift 2
        ;;
      --retry-all-errors)
        retry_all_errors=true
        shift
        ;;
      --connect-timeout)
        connect_timeout="$2"
        shift 2
        ;;
      --max-time)
        max_time="$2"
        shift 2
        ;;
      *)
        shift
        ;;
    esac
  done
  [[ "${retry}" == '5' ]]
  [[ "${retry_all_errors}" == true ]]
  [[ -n "${connect_timeout}" ]]
  [[ -n "${max_time}" ]]
  cp "${payload}" "${output}"
}

download_verified 'https://example.invalid/keepass-source' "${expected_sha256}" "${destination}"
cmp -s "${payload}" "${destination}"

checksum_error="${work_dir}/checksum-error"
if download_verified 'https://example.invalid/keepass-source' 'incorrect-sha256' "${destination}" 2> "${checksum_error}"; then
  printf 'download_verified accepted a mismatched checksum\n' >&2
  exit 1
fi
grep -q 'SHA-256 mismatch' "${checksum_error}"
[[ ! -e "${destination}" ]]

printf 'kdbx_interop_download tests passed\n'
