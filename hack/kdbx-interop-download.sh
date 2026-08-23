#!/usr/bin/env bash

download_verified() {
  local url="$1"
  local expected_sha256="$2"
  local destination="$3"
  if ! curl \
    --fail \
    --location \
    --silent \
    --show-error \
    --http1.1 \
    --proto '=https' \
    --tlsv1.2 \
    --connect-timeout 20 \
    --max-time 120 \
    --retry 5 \
    --retry-all-errors \
    --retry-delay 2 \
    --retry-max-time 600 \
    --output "${destination}" \
    "${url}"; then
    if [[ -e "${destination}" ]]; then
      rm -- "${destination}"
    fi
    return 1
  fi

  local actual_sha256
  actual_sha256="$(sha256sum "${destination}" | cut -d ' ' -f 1)"
  if [[ "${actual_sha256}" != "${expected_sha256}" ]]; then
    printf 'SHA-256 mismatch for %s: got %s, want %s\n' \
      "${url}" "${actual_sha256}" "${expected_sha256}" >&2
    rm -- "${destination}"
    return 1
  fi
}
