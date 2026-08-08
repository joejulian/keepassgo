#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
version_script="${script_dir}/next-version.sh"
test_root="$(mktemp -d)"
trap 'rm -rf -- "${test_root}"' EXIT

new_repo() {
  local name="$1"
  local repo="${test_root}/${name}"

  git init -q --initial-branch=main "${repo}"
  git -C "${repo}" config user.email "dannyocean@example.invalid"
  git -C "${repo}" config user.name "Danny Ocean"
  git -C "${repo}" commit -q --allow-empty -m "chore: assemble the Bellagio crew"
  printf '%s\n' "${repo}"
}

commit_message() {
  local repo="$1"
  local message="$2"

  git -C "${repo}" commit -q --allow-empty -m "${message}"
}

assert_version() {
  local name="$1"
  local want="$2"
  shift 2

  local repo
  repo="$(new_repo "${name}")"
  git -C "${repo}" tag v1.2.3
  local message
  for message in "$@"; do
    commit_message "${repo}" "${message}"
  done

  local got
  got="$(cd -- "${repo}" && "${version_script}")"
  if [[ "${got}" != "${want}" ]]; then
    printf 'next-version case %q = %q, want %q\n' "${name}" "${got}" "${want}" >&2
    return 1
  fi
}

assert_version skip skip "docs: map the Bellagio vault"
assert_version patch v1.2.4 "fix(vault): repair the Bellagio drill"
assert_version minor v1.3.0 "fix: repair the Bellagio drill" "feat: recruit Linus Caldwell"
assert_version bang-major v2.0.0 "feat(vault)!: replace the Bellagio plan"
assert_version footer-major v2.0.0 $'refactor: revise the Bellagio plan\n\nBREAKING CHANGE: retire the old crew protocol'
assert_version hyphen-footer-major v2.0.0 $'refactor: revise the Bellagio plan\n\nBREAKING-CHANGE: retire the old crew protocol'

tagged_repo="$(new_repo tagged-head)"
git -C "${tagged_repo}" tag v1.2.3
got="$(cd -- "${tagged_repo}" && "${version_script}")"
if [[ "${got}" != "v1.2.3" ]]; then
  printf 'next-version tagged HEAD = %q, want %q\n' "${got}" "v1.2.3" >&2
  exit 1
fi

got="$(cd -- "${tagged_repo}" && GITEA_REF=refs/tags/release-bellagio GITEA_REF_NAME=release-bellagio "${version_script}")"
if [[ "${got}" != "release-bellagio" ]]; then
  printf 'next-version release tag = %q, want %q\n' "${got}" "release-bellagio" >&2
  exit 1
fi

got="$(cd -- "${tagged_repo}" && GITEA_REF=refs/tags/1.2.3 GITEA_REF_NAME=1.2.3 "${version_script}")"
if [[ "${got}" != "1.2.3" ]]; then
  printf 'next-version bare tag = %q, want %q\n' "${got}" "1.2.3" >&2
  exit 1
fi

untagged_repo="$(new_repo untagged)"
commit_message "${untagged_repo}" "feat: recruit Rusty Ryan"
got="$(cd -- "${untagged_repo}" && "${version_script}")"
if [[ "${got}" != "v0.1.0" ]]; then
  printf 'next-version untagged history = %q, want %q\n' "${got}" "v0.1.0" >&2
  exit 1
fi
