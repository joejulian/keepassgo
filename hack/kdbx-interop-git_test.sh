#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
work_dir="$(mktemp -d "${TMPDIR:-/tmp}/keepassgo-kdbx-git-test.XXXXXX")"

cleanup() {
  local resolved
  resolved="$(realpath -e "${work_dir}")" || return
  if [[ "${resolved}" != "${work_dir}" || "$(basename "${resolved}")" != keepassgo-kdbx-git-test.* ]]; then
    printf 'Refusing to remove unexpected KDBX git test directory: %s\n' "${resolved}" >&2
    return 1
  fi
  rm -r -- "${resolved}"
}
trap cleanup EXIT

source "${repo_root}/hack/kdbx-interop-git.sh"

source_repo="${work_dir}/bellagio-source"
checkout="${work_dir}/crew-checkout"
mkdir -p "${source_repo}"
git -C "${source_repo}" init --quiet
printf 'Ocean Eleven source fixture\n' > "${source_repo}/vault-plan.txt"
git -C "${source_repo}" add vault-plan.txt
git -C "${source_repo}" \
  -c user.name='Danny Ocean' \
  -c user.email='danny.ocean@example.invalid' \
  commit --quiet -m 'test: add Bellagio vault plan'
expected_commit="$(git -C "${source_repo}" rev-parse HEAD)"
expected_archive_sha256="$(git -C "${source_repo}" archive --format=tar HEAD | sha256sum | cut -d ' ' -f 1)"

attempt_count=0
timeout() {
  attempt_count=$((attempt_count + 1))
  if [[ "${attempt_count}" -eq 1 ]]; then
    return 124
  fi
  /usr/bin/timeout "$@"
}
sleep() {
  return 0
}

fetch_verified_git_checkout \
  "file://${source_repo}" \
  "${expected_commit}" \
  "${expected_commit}" \
  "${expected_archive_sha256}" \
  "${checkout}"
[[ "${attempt_count}" -eq 2 ]]
cmp -s "${source_repo}/vault-plan.txt" "${checkout}/vault-plan.txt"

mismatch_error="${work_dir}/mismatch-error"
if fetch_verified_git_checkout \
  "file://${source_repo}" \
  "${expected_commit}" \
  '0000000000000000000000000000000000000000' \
  "${expected_archive_sha256}" \
  "${work_dir}/wrong-crew" \
  2> "${mismatch_error}"; then
  printf 'fetch_verified_git_checkout accepted a mismatched commit\n' >&2
  exit 1
fi
grep -q 'Git commit mismatch' "${mismatch_error}"

printf 'kdbx_interop_git tests passed\n'
