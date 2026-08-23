#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
plan_script="${script_dir}/release-plan.sh"
test_root="$(mktemp -d)"
trap 'rm -r -- "${test_root}"' EXIT

new_repo() {
  local name="$1"
  local repo="${test_root}/${name}"

  git init -q --initial-branch=main "${repo}"
  git -C "${repo}" config user.email "dannyocean@example.invalid"
  git -C "${repo}" config user.name "Danny Ocean"
  git -C "${repo}" commit -q --allow-empty -m "chore: assemble the Bellagio crew"
  printf '%s\n' "${repo}"
}

assert_plan() {
  local name="$1"
  local want="$2"
  local repo="$3"
  local ref="$4"
  local ref_name="${5:-}"

  local got
  got="$(cd -- "${repo}" && GITEA_REF="${ref}" GITEA_REF_NAME="${ref_name}" "${plan_script}")"
  if [[ "${got}" != "${want}" ]]; then
    printf 'release-plan case %q = %q, want %q\n' "${name}" "${got}" "${want}" >&2
    return 1
  fi
}

pull_repo="$(new_repo pull-request)"
assert_plan pull-request test "${pull_repo}" refs/pull/51/head 51/merge

no_release_repo="$(new_repo no-release)"
git -C "${no_release_repo}" tag v1.2.3
git -C "${no_release_repo}" commit -q --allow-empty -m "ci: inventory the Bellagio vault"
assert_plan no-release test "${no_release_repo}" refs/heads/main main

release_repo="$(new_repo release)"
git -C "${release_repo}" tag v1.2.3
git -C "${release_repo}" commit -q --allow-empty -m "fix: repair the Bellagio drill"
assert_plan release release "${release_repo}" refs/heads/main main

manual_tag_repo="$(new_repo manual-tag)"
git -C "${manual_tag_repo}" tag -a v1.2.4 -m "Release the Bellagio plan"
assert_plan manual-tag release "${manual_tag_repo}" refs/tags/v1.2.4 v1.2.4

lightweight_tag_repo="$(new_repo lightweight-tag)"
git -C "${lightweight_tag_repo}" tag release-bellagio
assert_plan lightweight-tag release "${lightweight_tag_repo}" refs/tags/release-bellagio release-bellagio

generated_tag_repo="$(new_repo generated-tag)"
git -C "${generated_tag_repo}" \
  -c user.name="Gitea Actions" \
  -c user.email="keepassgo-ci@example.invalid" \
  tag -a v1.2.5 -m "Release v1.2.5"
assert_plan generated-tag skip-generated-tag "${generated_tag_repo}" refs/tags/v1.2.5 v1.2.5
