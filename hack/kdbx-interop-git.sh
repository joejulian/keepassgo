#!/usr/bin/env bash

fetch_verified_git_checkout() {
  local repository="$1"
  local ref="$2"
  local expected_commit="$3"
  local expected_archive_sha256="$4"
  local destination="$5"

  mkdir -p "${destination}"
  git -C "${destination}" init --quiet
  git -C "${destination}" remote add origin "${repository}"

  local fetched=false
  local attempt
  for attempt in 1 2 3 4 5 6; do
    if GIT_TERMINAL_PROMPT=0 timeout 120 \
      git -C "${destination}" -c http.version=HTTP/1.1 \
        fetch --depth=1 origin "${ref}"; then
      fetched=true
      break
    fi
    if [[ "${attempt}" -lt 6 ]]; then
      printf 'Git fetch attempt %d failed; retrying pinned source.\n' "${attempt}" >&2
      sleep "$((attempt * 2))"
    fi
  done
  if [[ "${fetched}" != true ]]; then
    printf 'Unable to fetch pinned source %s from %s after 6 attempts.\n' \
      "${ref}" "${repository}" >&2
    return 1
  fi

  local actual_commit
  actual_commit="$(git -C "${destination}" rev-parse FETCH_HEAD)"
  if [[ "${actual_commit}" != "${expected_commit}" ]]; then
    printf 'Git commit mismatch for %s: got %s, want %s\n' \
      "${repository}" "${actual_commit}" "${expected_commit}" >&2
    return 1
  fi

  local actual_archive_sha256
  actual_archive_sha256="$(git -C "${destination}" archive --format=tar FETCH_HEAD | sha256sum | cut -d ' ' -f 1)"
  if [[ "${actual_archive_sha256}" != "${expected_archive_sha256}" ]]; then
    printf 'Git source SHA-256 mismatch for %s: got %s, want %s\n' \
      "${repository}" "${actual_archive_sha256}" "${expected_archive_sha256}" >&2
    return 1
  fi

  git -C "${destination}" checkout --detach --quiet FETCH_HEAD
}
