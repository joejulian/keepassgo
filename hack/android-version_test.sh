#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
version_script="${script_dir}/android-version.sh"
test_root="$(mktemp -d)"
trap 'rm -r -- "${test_root}"' EXIT

repo="${test_root}/bellagio-crew"
git init -q --initial-branch=main "${repo}"
git -C "${repo}" config user.email "dannyocean@example.invalid"
git -C "${repo}" config user.name "Danny Ocean"
git -C "${repo}" commit -q --allow-empty -m "chore: assemble the Bellagio crew"
git -C "${repo}" commit -q --allow-empty -m "fix: repair the Bellagio vault drill"

assert_version() {
  local app_version="$1"
  local want="$2"
  local got

  got="$("${version_script}" "${app_version}" "${repo}")"
  if [[ "${got}" != "${want}" ]]; then
    printf 'android-version %q = %q, want %q\n' "${app_version}" "${got}" "${want}" >&2
    return 1
  fi
}

assert_version v0.9.9 0.9.9.2
assert_version 0.9.9 0.9.9.2
assert_version v0.9.9-4-gdeadbeef 0.9.9.2
assert_version v0.9.9-dirty 0.9.9.2

git -C "${repo}" commit -q --allow-empty -m "feat: recruit Rusty Ryan"
assert_version v0.10.0 0.10.0.3

if "${version_script}" "The-Big-Store" "${repo}" >/dev/null 2>&1; then
  echo "android-version accepted a non-semantic release name" >&2
  exit 1
fi

if "${version_script}" v0.9.9 "${test_root}" >/dev/null 2>&1; then
  echo "android-version accepted a directory without Git history" >&2
  exit 1
fi

