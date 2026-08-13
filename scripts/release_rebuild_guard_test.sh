#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
guard_script="${repo_root}/scripts/validate_release_rebuild.sh"

for release_tag in v0.9.3 v0.9.4 v0.9.5 v0.9.6 v0.9.7; do
  "${guard_script}" "${release_tag}" >/dev/null
done

if "${guard_script}" v66.6.6-bellagio >/dev/null 2>&1; then
  printf 'the Bellagio decoy tag unexpectedly passed the release rebuild guard\n' >&2
  exit 1
fi

if "${guard_script}" >/dev/null 2>&1; then
  printf 'the Ocean crew rebuild guard unexpectedly accepted a missing tag\n' >&2
  exit 1
fi
