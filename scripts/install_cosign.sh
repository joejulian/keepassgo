#!/usr/bin/env bash
set -euo pipefail

cosign_version='v2.6.6'
cosign_linux_amd64_sha256='5fa3aa8eb78b8bdb29f129ee080a7581b411fa2240e270174f8b0ce18ef78905'
cosign_linux_arm64_sha256='542d347f063b024a68bdf6f84927f5093b9684c843021a04b0ecdf2fef9e39d7'

download_cosign() {
  local url="$1"
  local expected_sha256="$2"
  local destination="$3"
  local destination_dir
  destination_dir="$(dirname "${destination}")"
  mkdir -p "${destination_dir}"

  local download
  download="$(mktemp "${destination}.download.XXXXXX")"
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
    --output "${download}" \
    "${url}"; then
    rm -- "${download}"
    return 1
  fi

  local actual_sha256
  actual_sha256="$(sha256sum "${download}" | cut -d ' ' -f 1)"
  if [[ "${actual_sha256}" != "${expected_sha256}" ]]; then
    printf 'Cosign checksum mismatch: got %s, want %s\n' \
      "${actual_sha256}" "${expected_sha256}" >&2
    rm -- "${download}"
    return 1
  fi

  chmod 0755 "${download}"
  mv -- "${download}" "${destination}"
}

install_cosign() {
  local destination="${1:-/usr/local/bin/cosign}"
  local architecture
  architecture="$(uname -m)"

  local filename
  local expected_sha256
  case "${architecture}" in
    x86_64|amd64)
      filename='cosign-linux-amd64'
      expected_sha256="${cosign_linux_amd64_sha256}"
      ;;
    aarch64|arm64)
      filename='cosign-linux-arm64'
      expected_sha256="${cosign_linux_arm64_sha256}"
      ;;
    *)
      printf 'Unsupported architecture for Cosign: %s\n' "${architecture}" >&2
      return 1
      ;;
  esac

  download_cosign \
    "https://github.com/sigstore/cosign/releases/download/${cosign_version}/${filename}" \
    "${expected_sha256}" \
    "${destination}"
  "${destination}" version
}

if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
  install_cosign "$@"
fi
