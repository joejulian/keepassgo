#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
guard_script="${repo_root}/scripts/validate_release_rebuild.sh"

audited_tags=(
  v0.8.3
  v0.9.0
  v0.9.1
  v0.9.2
  v0.9.3
  v0.9.4
  v0.9.5
  v0.9.6
  v0.9.7
)

expected_commit() {
  case "$1" in
    v0.8.3) printf '%s\n' 8bd3da6c5dd8786da01eff712b4422416e505e92 ;;
    v0.9.0) printf '%s\n' c3ff3ea5c0eb5a4b8b2d92009373f782f87ad97a ;;
    v0.9.1) printf '%s\n' 578855b8e92ae9503284b4529f08e3b85d04c137 ;;
    v0.9.2) printf '%s\n' a74dc52bcd0ffb840f10318a50a32f41402729cf ;;
    v0.9.3) printf '%s\n' 2db6cab63e6eb16cf0dd675f5ac2280c1583070e ;;
    v0.9.4) printf '%s\n' bfc193fba514fa45e7f64b301dbf49b243722f26 ;;
    v0.9.5) printf '%s\n' e93f4809e6da03931aa4913eefddad4a7faadb25 ;;
    v0.9.6) printf '%s\n' 8bbb0137e6a0dfe2d1dcd768671d5435ae5715eb ;;
    v0.9.7) printf '%s\n' d3759ab77eeab5aaea2ea54bcd5cdc1f27def8d0 ;;
    *) return 1 ;;
  esac
}

for release_tag in "${audited_tags[@]}"; do
  actual_commit="$("${guard_script}" "${release_tag}")"
  if [[ "${actual_commit}" != "$(expected_commit "${release_tag}")" ]]; then
    printf 'the Ocean crew guard returned the wrong commit for %s\n' "${release_tag}" >&2
    exit 1
  fi
done

if "${guard_script}" v66.6.6-bellagio >/dev/null 2>&1; then
  printf 'the Bellagio decoy tag unexpectedly passed the release rebuild guard\n' >&2
  exit 1
fi

if "${guard_script}" >/dev/null 2>&1; then
  printf 'the Ocean crew rebuild guard unexpectedly accepted a missing tag\n' >&2
  exit 1
fi
