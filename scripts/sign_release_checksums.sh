#!/usr/bin/env bash
set -euo pipefail

if [[ "$#" -ne 3 ]]; then
  printf 'Usage: %s DIST_DIR PUBLIC_KEY VERIFIED_MANIFEST\n' "$0" >&2
  exit 2
fi

: "${COSIGN_KEY_B64:?Cosign key is required}"
: "${COSIGN_PASSWORD:?Cosign password is required}"
# Pass signing material to the signer alone.
export -n COSIGN_KEY_B64 COSIGN_PASSWORD

dist_dir="$(cd -- "$1" && pwd)"
umask 077
work_dir="$(mktemp -d "${dist_dir}/.checksums-signing.XXXXXX")"
manifest="${work_dir}/checksums.txt"
public_key="${work_dir}/cosign.pub"
config="${work_dir}/signing-config.json"
bundle="${work_dir}/checksums.txt.sigstore.json"
signature="${work_dir}/checksums.txt.sig"
evidence="${work_dir}/evidence.sha256"
verified_manifest="${work_dir}/verified-release.sha256"
cleanup() {
  local file
  for file in "${manifest}" "${public_key}" "${config}" "${bundle}" \
    "${signature}" "${evidence}" "${verified_manifest}"; do
    if [[ -f "${file}" ]]; then
      rm -- "${file}"
    fi
  done
  rmdir -- "${work_dir}"
}
trap cleanup EXIT

cp -- "${dist_dir}/checksums.txt" "${manifest}"
cp -- "$2" "${public_key}"
(cd "${work_dir}" && sha256sum checksums.txt cosign.pub > evidence.sha256)

# Cosign 2 detached verification looks up the signature in Rekor v1.
cosign signing-config create \
  --rekor 'url=https://rekor.sigstore.dev,api-version=1,start-time=2024-01-01T00:00:00Z,operator=sigstore.dev' \
  --rekor-config EXACT:1 \
  --out "${config}" >&2

signing_key="$(printf '%s' "${COSIGN_KEY_B64}" | base64 -d)"
COSIGN_RELEASE_KEY="${signing_key}" COSIGN_PASSWORD="${COSIGN_PASSWORD}" \
  cosign sign-blob --yes --key env://COSIGN_RELEASE_KEY \
    --signing-config "${config}" --bundle "${bundle}" "${manifest}" >&2
unset signing_key COSIGN_KEY_B64 COSIGN_PASSWORD

(cd "${work_dir}" && sha256sum checksums.txt.sigstore.json >> evidence.sha256)
(cd "${dist_dir}" && sha256sum --check --strict "${manifest}") >&2
cosign verify-blob --key "${public_key}" --bundle "${bundle}" "${manifest}" >&2
python3 - "${bundle}" > "${signature}" <<'PY'
import json
import sys

with open(sys.argv[1], encoding="utf-8") as bundle:
    signature = json.load(bundle).get("messageSignature", {}).get("signature")
if not isinstance(signature, str) or not signature:
    sys.exit("Cosign bundle has no message signature")
print(signature)
PY

# Keep payload digests from the signed manifest and seal the verified evidence.
(
  cd "${work_dir}"
  sha256sum --check --strict evidence.sha256 >&2
  sha256sum checksums.txt.sig >> evidence.sha256
  cat checksums.txt evidence.sha256 > verified-release.sha256
)
verified_digest="$(sha256sum < "${verified_manifest}")"
mv -- "${signature}" "${dist_dir}/checksums.txt.sig"
mv -- "${bundle}" "${dist_dir}/checksums.txt.sigstore.json"
mv -- "${verified_manifest}" "$3"
printf '%s\n' "${verified_digest%% *}"
