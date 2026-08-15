#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cleanup_script="${repo_root}/scripts/remove_android_v4_idsig.sh"
test_dir="$(mktemp -d)"

cleanup() {
  if [[ -d "${test_dir}/bellagio.apk.idsig" ]]; then
    rmdir -- "${test_dir}/bellagio.apk.idsig"
  fi
  for test_path in \
    "${test_dir}/bellagio.apk.idsig" \
    "${test_dir}/bellagio.apk" \
    "${test_dir}/vault-lineage"; do
    if [[ -e "${test_path}" || -L "${test_path}" ]]; then
      rm -- "${test_path}"
    fi
  done
  rmdir -- "${test_dir}"
}
trap cleanup EXIT

apk_path="${test_dir}/bellagio.apk"
idsig_path="${apk_path}.idsig"
printf 'Ocean crew APK\n' > "${apk_path}"

"${cleanup_script}" "${apk_path}"
[[ -f "${apk_path}" && ! -e "${idsig_path}" ]]

printf 'Bellagio incremental signature\n' > "${idsig_path}"
"${cleanup_script}" "${apk_path}"
[[ -f "${apk_path}" && ! -e "${idsig_path}" ]]

printf 'Vault lineage target\n' > "${test_dir}/vault-lineage"
ln -s "${test_dir}/vault-lineage" "${idsig_path}"
if "${cleanup_script}" "${apk_path}" >/dev/null 2>&1; then
  printf 'the Ocean crew cleanup followed a sidecar symlink\n' >&2
  exit 1
fi
[[ -L "${idsig_path}" && -f "${test_dir}/vault-lineage" ]]
rm -- "${idsig_path}"

mkdir -- "${idsig_path}"
if "${cleanup_script}" "${apk_path}" >/dev/null 2>&1; then
  printf 'the Ocean crew cleanup removed a sidecar directory\n' >&2
  exit 1
fi
[[ -d "${idsig_path}" ]]
rmdir -- "${idsig_path}"

rm -- "${apk_path}"
if "${cleanup_script}" "${apk_path}" >/dev/null 2>&1; then
  printf 'the Ocean crew cleanup accepted a missing APK\n' >&2
  exit 1
fi
